// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package templates

import (
	"encoding/json"
	"time"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/imageref"
)

// --- sites ---------------------------------------------------------------------

// Caps is what a site's offer says about what it can run and hosts.
type Caps struct {
	Kinds []string
	// Templates: the site's own templates, from its chart (ADR-0034).
	Templates []Template
	// Console: whether the site's admins may add templates in the console,
	// and of which kinds (empty: any of Kinds). nil from an agent that
	// predates ADR-0034: none.
	Console *ConsoleCaps
	Sizes   []string                // the site's flavor names (from its chart)
	Flavors []engineconfig.Flavor   // the same, in full
	Limits  engineconfig.SizeLimits // caps on any size (ADR-0021)
	// MaxSessionsPerUser is the site's own per-person cap (0: unknown).
	MaxSessionsPerUser int
	// Capacity: what the site's nodes can hold, if it reports it (ADR-0022).
	Capacity *NodeCapacity
	// AllowedRegistries: where console templates' images may come from
	// ("*": anywhere); empty allows none. RequireDigest: they must be
	// pinned by digest.
	AllowedRegistries []string
	RequireDigest     bool
	// ImagePins: the versions the site runs, by repository (ADR-0032);
	// PinnedOnly: it runs nothing else.
	ImagePins  imageref.Pins
	PinnedOnly bool
	// TimeoutCaps: the longest the site's own chart lets a session sit idle
	// or run in all (ADR-0033); 0: no cap.
	IdleCap, MaxLifetimeCap time.Duration
	// HubAllowedWithin: ranges the site lets the hub open for its sessions
	// (ADR-0023). Empty: none.
	HubAllowedWithin []string
	// Phase: the site's latest preflight phase; Problems: its checks that
	// didn't pass (fail or skipped), as reason codes. Only a Ready site runs
	// sessions.
	Phase    string
	Problems []CheckProblem
	// HubKeys: the site's trust in the hub's signing keys (ADR-0031); nil
	// from an agent that doesn't report it.
	HubKeys *api.HubKeyTrust
}

// ConsoleCaps: what a site lets its admins add in the hub console.
type ConsoleCaps struct {
	Enabled bool     `json:"enabled"`
	Kinds   []string `json:"kinds"`
}

// ConsoleKinds are the kinds a console template may use at this site; nil
// if the site takes none.
func (c Caps) ConsoleKinds() []string {
	if c.Console == nil || !c.Console.Enabled {
		return nil
	}
	kinds := c.Console.Kinds
	if len(kinds) == 0 {
		kinds = c.Kinds
	}
	out := []string{}
	for _, k := range kinds {
		if k == KindMachine { // only the site's chart defines those
			continue
		}
		for _, have := range c.Kinds {
			if k == have {
				out = append(out, k)
			}
		}
	}
	return out
}

// CheckProblem is a preflight check that didn't pass at a site.
type CheckProblem struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason"`
}

// NodeCapacity is what a site's Ready, schedulable nodes can hold.
type NodeCapacity struct {
	Nodes  int            `json:"nodes"`
	CPU    string         `json:"cpu"`
	Memory string         `json:"memory"`
	GPUs   map[string]int `json:"gpus"`
}

// GPUCount is the total GPUs of every kind.
func (c NodeCapacity) GPUCount() (n int) {
	for _, v := range c.GPUs {
		n += v
	}
	return n
}

// ParseCaps reads Caps from a site's offer: "kinds" (else the names in
// "interfaces"), its own "templates", "console", "flavors" and limits.
func ParseCaps(offer json.RawMessage) Caps {
	var o struct {
		Kinds      []string     `json:"kinds"`
		Templates  []Template   `json:"templates"`
		Console    *ConsoleCaps `json:"console"`
		Interfaces []struct {
			Name string `json:"name"`
		} `json:"interfaces"`
		Flavors           []engineconfig.Flavor   `json:"flavors"`
		Limits            engineconfig.SizeLimits `json:"limits"`
		AllowedRegistries []string                `json:"allowedRegistries"`
		RequireDigest     bool                    `json:"requireDigest"`
		ImagePins         []string                `json:"imagePins"`
		PinnedOnly        bool                    `json:"pinnedOnly"`
		TimeoutCaps       struct {
			IdleSeconds        int64 `json:"idleSeconds"`
			MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds"`
		} `json:"timeoutCaps"`
		MaxSessionsPerUser int              `json:"maxSessionsPerUser"`
		Capacity           *NodeCapacity    `json:"capacity"`
		HubAllowedWithin   []string         `json:"hubAllowedWithin"`
		Phase              string           `json:"phase"`
		Problems           []CheckProblem   `json:"problems"`
		HubKeys            *api.HubKeyTrust `json:"hubKeys"`
	}
	var c Caps
	if len(offer) == 0 || json.Unmarshal(offer, &o) != nil {
		return c
	}
	c.Kinds = o.Kinds
	c.Console = o.Console
	for _, t := range o.Templates {
		t.Source = SourceSite
		if t.Size != nil && t.Size.Name == "" {
			t.Size = nil
		}
		if t.Name != "" && t.Kind != "" && imageref.Check(t.Image) == nil {
			c.Templates = append(c.Templates, t)
		}
	}
	if c.Kinds == nil {
		for _, i := range o.Interfaces {
			c.Kinds = append(c.Kinds, i.Name)
		}
	}
	for _, f := range o.Flavors {
		c.Sizes = append(c.Sizes, f.Name)
	}
	c.Flavors, c.Limits, c.MaxSessionsPerUser, c.Capacity = o.Flavors, o.Limits, o.MaxSessionsPerUser, o.Capacity
	c.AllowedRegistries, c.RequireDigest = o.AllowedRegistries, o.RequireDigest
	// The agent checked its pins; the hub only reads them, to say what runs.
	c.PinnedOnly = o.PinnedOnly
	c.IdleCap = time.Duration(max(o.TimeoutCaps.IdleSeconds, 0)) * time.Second
	c.MaxLifetimeCap = time.Duration(max(o.TimeoutCaps.MaxLifetimeSeconds, 0)) * time.Second
	for _, ref := range o.ImagePins {
		if imageref.Check(ref) == nil && imageref.Pinned(ref) {
			if c.ImagePins == nil {
				c.ImagePins = imageref.Pins{}
			}
			c.ImagePins[imageref.Repository(ref)] = imageref.Canonical(ref)
		}
	}
	c.HubAllowedWithin = o.HubAllowedWithin
	c.Phase, c.HubKeys = o.Phase, o.HubKeys
	for _, p := range o.Problems {
		if p.Result == "fail" || p.Result == "skipped" {
			c.Problems = append(c.Problems, p)
		}
	}
	return c
}
