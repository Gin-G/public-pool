// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package config reads the product's part of the chart values (publicPool.*).
// Same files, same overlay rules as engine/config. Defaults mirror
// charts/public-pool/values.yaml; values_test.go fails if they drift.
package config

import (
	"fmt"
	"os"

	"sigs.k8s.io/yaml"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
)

type Values struct {
	PublicPool PublicPool `json:"publicPool"`
}

type PublicPool struct {
	IdentityMapping IdentityMapping `json:"identityMapping"`
	Sessions        Sessions        `json:"sessions"`
	// Machines this site offers (ADR-0041).
	Machines []Machine `json:"machines"`
	// MachinesNamespace is where the chart puts them (set by the chart).
	MachinesNamespace string `json:"machinesNamespace"`
}

// Machine is a workload the site's chart defines whole, privileges included,
// and the agent only switches on and off (ADR-0041). The agent reads what it
// offers to the hub; the rest of the entry is for the chart.
type Machine struct {
	Name        string           `json:"name"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Image       string           `json:"image"`
	Resources   MachineResources `json:"resources"`
	GPU         engineconfig.GPU `json:"gpu"`
}

// MachineResources: what a machine reserves (requests = limits).
type MachineResources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Sessions: the kinds of session this site's agent runs (ADR-0016) and
// what it hosts (ADR-0034). The site owns its templates: those in its values
// run as written; those its admins add in the hub console run only within
// Console, AllowedRegistries, RequireDigest and the pins.
type Sessions struct {
	Interfaces []string `json:"interfaces"`
	// Templates: this site's own templates, trusted as written.
	Templates []Template `json:"templates"`
	// Console: templates this site's admins add in the hub console.
	Console ConsoleTemplates `json:"console"`
	// AllowedRegistries: registries, path prefixes or repositories console
	// templates' images may come from; "*" allows any. Empty allows none.
	AllowedRegistries []string `json:"allowedRegistries"`
	// RequireDigest: console templates' images must be pinned by digest.
	RequireDigest bool `json:"requireDigest"`
	// ImagePins: the versions this site runs, one per repository, each pinned
	// by digest (ADR-0032). A template image from a pinned repository runs
	// as the pin.
	ImagePins []string `json:"imagePins"`
	// PinnedOnly: run only images from repositories in ImagePins.
	PinnedOnly bool `json:"pinnedOnly"`
	// IdleTimeout and MaxLifetime: this site's caps on how long a session
	// may sit idle and run in all (ADR-0033), as durations ("2h", "7d"). The
	// agent applies the stricter of these and what the hub's order says.
	// Empty: no cap here.
	IdleTimeout string `json:"idleTimeout"`
	MaxLifetime string `json:"maxLifetime"`
	// PodSecurityLevel is always "restricted" (ADR-0026); kept so values
	// files that set it still load. The agent ignores anything else.
	PodSecurityLevel string `json:"podSecurityLevel"`
}

// Template is one thing a site hosts (ADR-0034): a kind its agent runs and
// the image to run it with.
type Template struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Image       string `json:"image"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Port and StripPrefix: kind "web" only. The port the image serves HTTP
	// on, and whether the hub strips the session's /s/<route>/ prefix
	// (default true).
	Port        int32 `json:"port,omitempty"`
	StripPrefix *bool `json:"stripPrefix,omitempty"`
}

// ConsoleTemplates: whether this site's admins may add templates in the hub
// console, and of which kinds (empty: any kind in Interfaces).
type ConsoleTemplates struct {
	Enabled bool     `json:"enabled"`
	Kinds   []string `json:"kinds"`
}

// Image is a pinned image: repository plus tag or digest.
type Image struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// Ref returns repository@digest, else repository:tag.
func (i Image) Ref() string {
	if i.Digest != "" {
		return i.Repository + "@" + i.Digest
	}
	return i.Repository + ":" + i.Tag
}

type IdentityMapping struct {
	Provider       string   `json:"provider"`
	UIDFloor       int64    `json:"uidFloor"`
	AllowSharedUID bool     `json:"allowSharedUID"`
	Static         Static   `json:"static"`
	Allocate       Allocate `json:"allocate"`
}

// DefaultAllocationsConfigMap is used when allocate.configMap is empty (CLI
// mode); the chart always sets it, from the release name.
const DefaultAllocationsConfigMap = "public-pool-identity-allocations"

// Allocate is provider "allocate": a uid per pool subject from a range,
// stored at the site (product/identity/allocate).
type Allocate struct {
	UIDStart int64 `json:"uidStart"`
	UIDEnd   int64 `json:"uidEnd"`
	// ConfigMap holds the allocations; the chart derives it from the release.
	ConfigMap string `json:"configMap"`
}

type Static struct {
	Ref Ref `json:"ref"`
}

// Ref points at a key in a ConfigMap or Secret in the system namespace.
type Ref struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Key  string `json:"key"`
}

// DefaultTemplates are what a site hosts unless its values say otherwise
// (ADR-0034); the desktop's empty image is the chart's images.desktop.
func DefaultTemplates() []Template {
	return []Template{
		{Name: "code-server", Kind: "codeServer", Title: "VS Code", Description: "VS Code in the browser (code-server)",
			Image: "docker.io/codercom/code-server:4.145.2@sha256:09565f9e07f5624554e295e8bab0e2fec4a7c533eb3cff459ed6596a4d3d7c1c"},
		{Name: "terminal", Kind: "terminal", Title: "Terminal", Description: "A bash shell in the browser",
			Image: "docker.io/tsl0922/ttyd:1.7.8@sha256:07b31849387b0824f3e6fbf7932ea9923a64fb10335a1451e205d42433666d07"},
		{Name: "desktop", Kind: "desktop", Title: "Desktop", Description: "A Linux desktop (XFCE, Firefox) in the browser"},
	}
}

func Defaults() Values {
	return Values{PublicPool: PublicPool{
		IdentityMapping: IdentityMapping{
			Provider: "static",
			UIDFloor: 1000,
			Static:   Static{Ref: Ref{Kind: "ConfigMap", Key: "map.yaml"}},
			Allocate: Allocate{UIDStart: 200000, UIDEnd: 299999},
		},
		Sessions: Sessions{
			Interfaces:        []string{"codeServer", "terminal", "desktop", "jupyterlab", "web"},
			Templates:         DefaultTemplates(),
			Console:           ConsoleTemplates{Enabled: true, Kinds: []string{}},
			AllowedRegistries: []string{"*"},
			ImagePins:         []string{},
			PodSecurityLevel:  "restricted",
		},
		Machines: []Machine{},
	}}
}

func Load(files ...string) (Values, error) {
	v := Defaults()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return Values{}, fmt.Errorf("read values %s: %w", f, err)
		}
		if err := yaml.Unmarshal(data, &v); err != nil {
			return Values{}, fmt.Errorf("parse values %s: %w", f, err)
		}
	}
	return v, nil
}
