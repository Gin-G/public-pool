// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package templates is the hub's template catalog (ADR-0019): what may run in
// this pool, and each site's selection from it.
//
//   - Pool operators manage the catalog: a template is a kind a site's agent
//     knows how to run (opaque here, e.g. "jupyterlab") plus a pinned image,
//     a title and a description.
//   - A site's admins (and operators) turn catalog templates off at their
//     site and choose which of the site's sizes each may use. They can't add
//     templates.
//   - What a site can launch is the catalog's enabled templates, minus what
//     the site turned off, limited to the kinds its agent offers and the
//     image registries its own config allows. The agent checks kind and
//     registry again before running anything (the site's last word).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // icons: CheckIcon decodes PNG and JPEG
	_ "image/png"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool-src/engine/api"
	engineconfig "github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/imageref"
)

var (
	ErrNotFound = errors.New("not found")
	nameRE      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	kindRE      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,62}$`)
)

// ValidationError is a refusal safe to show to the person who asked.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

// Template is one entry of the catalog.
type Template struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Image       string `json:"image"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
	// Official: ships with this hub release (Official below); operators
	// only turn it on or off.
	Official bool `json:"official"`
	// Icon is the URL of the template's icon on the hub: an uploaded one
	// (versioned by its content), else an official template's own, else "".
	Icon      string    `json:"icon,omitempty"`
	UpdatedAt time.Time `json:"-"`
	UpdatedBy string    `json:"-"`
}

// Official are the templates every hub of this release offers, each with
// its icon (engine/hub/console/static/icons). The hub writes them on every
// start (SyncOfficial), so upgrading the hub upgrades them; operators turn
// them on or off. Images are pinned by digest (the multi-arch index's; keep
// the tag for people to read): bump tag and digest together, on purpose.
var Official = []Template{
	{Name: "jupyterlab", Kind: "jupyterlab", Title: "JupyterLab", Image: "quay.io/jupyter/minimal-notebook:lab-4.6.6@sha256:b97cc9adde649c3b7b8209f4aa17996b7ec0df8b5424f22aae50ce1329d900c8", Description: "Notebooks in Python", Icon: "/static/icons/jupyter.svg"},
	{Name: "code-server", Kind: "codeServer", Title: "VS Code", Image: "docker.io/codercom/code-server:4.145.2@sha256:09565f9e07f5624554e295e8bab0e2fec4a7c533eb3cff459ed6596a4d3d7c1c", Description: "VS Code in the browser (code-server)", Icon: "/static/icons/vscode.png"},
	{Name: "terminal", Kind: "terminal", Title: "Terminal", Image: "docker.io/tsl0922/ttyd:1.7.8@sha256:07b31849387b0824f3e6fbf7932ea9923a64fb10335a1451e205d42433666d07", Description: "A bash shell in the browser", Icon: "/static/icons/terminal.png"},
	// The official RStudio Server image,
	// tag 2026-11-17.23.43: R 4.6 on rocker/rstudio, run as the person.
	{Name: "rstudio", Kind: "rstudio", Title: "RStudio", Image: "ghcr.io/gin-g/rstudio-server@sha256:ed478d4a84d430fee9f2e644dba157fddb2eea07cb6c61bd6aed5a7e96495f64", Description: "RStudio Server with R 4.6", Icon: "/static/icons/rstudio.png"},
}

func officialIcon(name string) string {
	for _, t := range Official {
		if t.Name == name {
			return t.Icon
		}
	}
	return ""
}

// MaxIconBytes caps an uploaded icon.
const MaxIconBytes = 256 << 10

func (t *Template) check() error {
	t.Name, t.Kind, t.Image = strings.TrimSpace(t.Name), strings.TrimSpace(t.Kind), strings.TrimSpace(t.Image)
	t.Title, t.Description = strings.TrimSpace(t.Title), strings.TrimSpace(t.Description)
	switch {
	case !nameRE.MatchString(t.Name):
		return ValidationError{"The name must be lowercase letters, digits and '-' (like pytorch-notebook)."}
	case !kindRE.MatchString(t.Kind):
		return ValidationError{"Pick the kind of session this template runs."}
	case t.Title == "" || len(t.Title) > 80:
		return ValidationError{"Give it a title (up to 80 characters)."}
	case len(t.Description) > 500:
		return ValidationError{"Keep the description under 500 characters."}
	}
	if err := imageref.Check(t.Image); err != nil {
		return ValidationError{err.Error()}
	}
	// The operator decides exactly what runs (ADR-0028 §1): a tag can be
	// moved to other code at the registry; a digest can't.
	if !imageref.Pinned(t.Image) {
		return ValidationError{"Pin the image by digest (registry/repository:tag@sha256:…), so sites run exactly the image you chose. `docker buildx imagetools inspect <image>` shows the digest."}
	}
	return nil
}

type Service struct {
	Store *store.Store
	Now   func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Seed fills the catalog from configuration once, the first time the hub
// starts with this migration (never again, even if the catalog is emptied).
func (s *Service) Seed(ctx context.Context, seed []Template) (int, error) {
	n := 0
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "INSERT INTO engine.hub_markers (key, at) VALUES ('templates.seeded', $1) ON CONFLICT DO NOTHING", s.now())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		for _, t := range seed {
			t.Enabled = true
			if err := t.check(); err != nil {
				return fmt.Errorf("engine.hub.templates %q: %w", t.Name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO engine.templates (name, kind, image, title, description, enabled, updated_at, updated_by)
				VALUES ($1, $2, $3, $4, $5, true, $6, 'seed') ON CONFLICT DO NOTHING`, t.Name, t.Kind, t.Image, t.Title, t.Description, s.now()); err != nil {
				return err
			}
			n++
		}
		return store.Audit(ctx, tx, "seed", "templates.seed", "", false, map[string]any{"count": n})
	})
	return n, err
}

const cols = `name, kind, image, title, description, enabled, updated_at,
	coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = updated_by), updated_by),
	official, coalesce(encode(substring(sha256(icon) from 1 for 6), 'hex'), '')`

func scan(r pgx.Row) (Template, error) {
	var t Template
	var iconHash string
	err := r.Scan(&t.Name, &t.Kind, &t.Image, &t.Title, &t.Description, &t.Enabled, &t.UpdatedAt, &t.UpdatedBy, &t.Official, &iconHash)
	switch {
	case iconHash != "":
		t.Icon = "/template-icons/" + t.Name + "?v=" + iconHash
	case t.Official:
		t.Icon = officialIcon(t.Name)
	}
	return t, err
}

// List returns the catalog, by title.
func (s *Service) List(ctx context.Context) ([]Template, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+cols+" FROM engine.templates ORDER BY lower(title), name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Template, error) { return scan(r) })
}

func (s *Service) Get(ctx context.Context, name string) (Template, error) {
	t, err := scan(s.Store.Pool.QueryRow(ctx, "SELECT "+cols+" FROM engine.templates WHERE name = $1", name))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// Save creates or updates a template (operators).
func (s *Service) Save(ctx context.Context, actor string, t Template, create bool) error {
	if err := t.check(); err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var q string
		if create {
			q = `INSERT INTO engine.templates (name, kind, image, title, description, enabled, updated_at, updated_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`
		} else {
			var official bool
			if err := tx.QueryRow(ctx, "SELECT official FROM engine.templates WHERE name = $1", t.Name).Scan(&official); err == nil && official {
				return ValidationError{t.Title + " is an official template: it comes with the hub, so it can only be turned on or off."}
			}
			q = `UPDATE engine.templates SET kind = $2, image = $3, title = $4, description = $5, enabled = $6, updated_at = $7, updated_by = $8
				WHERE name = $1 AND NOT official`
		}
		tag, err := tx.Exec(ctx, q, t.Name, t.Kind, t.Image, t.Title, t.Description, t.Enabled, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if create {
				return ValidationError{"A template named " + t.Name + " already exists."}
			}
			return ErrNotFound
		}
		action := "templates.update"
		if create {
			action = "templates.create"
		}
		return store.Audit(ctx, tx, actor, action, "", false, map[string]any{"template": t.Name, "kind": t.Kind, "image": t.Image, "enabled": t.Enabled})
	})
}

// Delete removes a template (operators). Running sessions keep running.
func (s *Service) Delete(ctx context.Context, actor, name string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var official bool
		if err := tx.QueryRow(ctx, "SELECT official FROM engine.templates WHERE name = $1", name).Scan(&official); err == nil && official {
			return ValidationError{"Official templates come with the hub: turn it off instead."}
		}
		tag, err := tx.Exec(ctx, "DELETE FROM engine.templates WHERE name = $1", name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "templates.delete", "", false, map[string]any{"template": name})
	})
}

// SyncOfficial writes this release's official templates (on every hub
// start): new ones are added turned on; existing ones get this release's
// kind, image, title and description and keep their on/off. A template of
// the same name an operator made becomes the official one. Templates that
// were official in an older release become ordinary (custom) ones.
func (s *Service) SyncOfficial(ctx context.Context, official []Template) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		names := []string{}
		for _, t := range official {
			t.Enabled = true
			if err := t.check(); err != nil {
				return fmt.Errorf("official template %q: %w", t.Name, err)
			}
			names = append(names, t.Name)
			if _, err := tx.Exec(ctx, `INSERT INTO engine.templates (name, kind, image, title, description, enabled, official, updated_at, updated_by)
				VALUES ($1, $2, $3, $4, $5, true, true, $6, 'release')
				ON CONFLICT (name) DO UPDATE SET kind = $2, image = $3, title = $4, description = $5, official = true,
					updated_at = CASE WHEN (engine.templates.kind, engine.templates.image, engine.templates.title, engine.templates.description, engine.templates.official)
						IS DISTINCT FROM ($2, $3, $4, $5, true) THEN $6 ELSE engine.templates.updated_at END,
					updated_by = CASE WHEN (engine.templates.kind, engine.templates.image, engine.templates.title, engine.templates.description, engine.templates.official)
						IS DISTINCT FROM ($2, $3, $4, $5, true) THEN 'release' ELSE engine.templates.updated_by END`,
				t.Name, t.Kind, t.Image, t.Title, t.Description, s.now()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "UPDATE engine.templates SET official = false WHERE official AND NOT (name = ANY($1))", names)
		return err
	})
}

// SetEnabled turns a template on or off pool-wide (operators).
func (s *Service) SetEnabled(ctx context.Context, actor, name string, on bool) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE engine.templates SET enabled = $2, updated_at = $3, updated_by = $4 WHERE name = $1", name, on, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "templates.enable", "", false, map[string]any{"template": name, "enabled": on})
	})
}

// SetIcon stores a template's icon: PNG or JPEG, at most MaxIconBytes and
// 1024 pixels a side (operators). Empty data removes it.
func (s *Service) SetIcon(ctx context.Context, actor, name string, data []byte) error {
	ctype := ""
	if len(data) > 0 {
		var err error
		if ctype, err = CheckIcon(data); err != nil {
			return err
		}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var icon any
		if len(data) > 0 {
			icon = data
		}
		tag, err := tx.Exec(ctx, "UPDATE engine.templates SET icon = $2, icon_type = $3, updated_at = $4, updated_by = $5 WHERE name = $1", name, icon, ctype, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "templates.icon", "", false, map[string]any{"template": name, "bytes": len(data)})
	})
}

// CheckIcon accepts a PNG or JPEG image of sensible size and returns its
// content type. Nothing else is served back (no SVG: it can carry script).
func CheckIcon(data []byte) (string, error) {
	if len(data) > MaxIconBytes {
		return "", ValidationError{fmt.Sprintf("The icon is too big: at most %d KB.", MaxIconBytes>>10)}
	}
	ctype := http.DetectContentType(data)
	if ctype != "image/png" && ctype != "image/jpeg" {
		return "", ValidationError{"The icon must be a PNG or JPEG image."}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", ValidationError{"The icon isn't a readable PNG or JPEG image."}
	}
	if cfg.Width > 1024 || cfg.Height > 1024 || cfg.Width < 16 || cfg.Height < 16 {
		return "", ValidationError{"The icon must be between 16 and 1024 pixels on each side (a square around 128-256 px looks best)."}
	}
	return ctype, nil
}

// Icon returns a template's uploaded icon and its content type.
func (s *Service) Icon(ctx context.Context, name string) ([]byte, string, error) {
	var data []byte
	var ctype string
	err := s.Store.Pool.QueryRow(ctx, "SELECT icon, icon_type FROM engine.templates WHERE name = $1 AND icon IS NOT NULL", name).Scan(&data, &ctype)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return data, ctype, err
}

// --- sites ---------------------------------------------------------------------

// Caps is what a site's offer says about what it can run.
type Caps struct {
	Kinds   []string
	Sizes   []string                // the site's flavor names (from its chart)
	Flavors []engineconfig.Flavor   // the same, in full
	Limits  engineconfig.SizeLimits // caps on any size (ADR-0021)
	// MaxSessionsPerUser is the site's own per-person cap (0: unknown).
	MaxSessionsPerUser int
	// Capacity: what the site's nodes can hold, if it reports it (ADR-0022).
	Capacity *NodeCapacity
	// AllowedRegistries: nil when the site didn't say (an agent from before
	// ADR-0019): the agent decides. Otherwise only these; empty allows none.
	AllowedRegistries []string
	RequireDigest     bool // the site runs only images pinned by digest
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
// "interfaces"), "flavors"[].name, and "allowedRegistries".
func ParseCaps(offer json.RawMessage) Caps {
	var o struct {
		Kinds      []string `json:"kinds"`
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

// SiteTemplate is one catalog template as one site sees it.
type SiteTemplate struct {
	Template
	SiteEnabled bool     `json:"-"` // the site's own switch (default on)
	Sizes       []string `json:"sizes"`
	// Chosen: the site limited the sizes (else every site size).
	Chosen []string `json:"-"`
	// Why it can't run here, if it can't ("" when it can).
	Blocked string `json:"-"`
	// SiteImage: the version this site runs instead of the template's image,
	// when it pins another (ADR-0032); "" when they're the same.
	SiteImage string `json:"-"`
}

// Launchable: on in the catalog and at the site, and runnable here.
func (t SiteTemplate) Launchable() bool {
	return t.Enabled && t.SiteEnabled && t.Blocked == "" && len(t.Sizes) > 0
}

// ForSite returns the whole catalog as site sees it, with its settings.
func (s *Service) ForSite(ctx context.Context, site string, caps Caps) ([]SiteTemplate, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	sizes, _, err := s.SiteSizes(ctx, site, caps)
	if err != nil {
		return nil, err
	}
	caps.Sizes = caps.Sizes[:0:0]
	for _, f := range sizes {
		caps.Sizes = append(caps.Sizes, f.Name)
	}
	rows, err := s.Store.Pool.Query(ctx, "SELECT template, enabled, sizes FROM engine.site_templates WHERE site_name = $1", site)
	if err != nil {
		return nil, err
	}
	type setting struct {
		enabled bool
		sizes   []string
	}
	set := map[string]setting{}
	for rows.Next() {
		var name string
		var st setting
		if err := rows.Scan(&name, &st.enabled, &st.sizes); err != nil {
			rows.Close()
			return nil, err
		}
		set[name] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]SiteTemplate, 0, len(all))
	for _, t := range all {
		st := SiteTemplate{Template: t, SiteEnabled: true}
		if x, ok := set[t.Name]; ok {
			st.SiteEnabled, st.Chosen = x.enabled, x.sizes
		}
		switch {
		case !slices.Contains(caps.Kinds, t.Kind):
			st.Blocked = "this site's agent doesn't run " + t.Kind
		case caps.AllowedRegistries != nil && !imageref.RegistryAllowed(t.Image, caps.AllowedRegistries):
			st.Blocked = "this site's config doesn't allow the image " + t.Image + " (publicPool.sessions.allowedRegistries)"
		case caps.RequireDigest && !imageref.Pinned(t.Image):
			st.Blocked = "this site runs only images pinned by digest (publicPool.sessions.requireDigest)"
		}
		if pin, ok := caps.ImagePins.For(t.Image); ok {
			if pin != imageref.Canonical(t.Image) {
				st.SiteImage = pin
			}
		} else if caps.PinnedOnly && st.Blocked == "" {
			st.Blocked = "this site runs only the image versions it pins (publicPool.sessions.pinnedOnly), and pins none for " + imageref.Repository(t.Image)
		}
		for _, size := range caps.Sizes {
			if len(st.Chosen) == 0 || slices.Contains(st.Chosen, size) {
				st.Sizes = append(st.Sizes, size)
			}
		}
		if st.Sizes == nil {
			st.Sizes = []string{}
		}
		out = append(out, st)
	}
	return out, nil
}

// Launchable returns only what can be launched at site.
func (s *Service) Launchable(ctx context.Context, site string, caps Caps) ([]SiteTemplate, error) {
	all, err := s.ForSite(ctx, site, caps)
	if err != nil {
		return nil, err
	}
	out := []SiteTemplate{}
	for _, t := range all {
		if t.Launchable() {
			out = append(out, t)
		}
	}
	return out, nil
}

// SetSite records a site's choice for one template: on or off, and which of
// the site's sizes it may use (empty: all). The caller checks that actor may
// manage the site.
func (s *Service) SetSite(ctx context.Context, actor, site, name string, enabled bool, sizes []string) error {
	if sizes == nil {
		sizes = []string{}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.templates WHERE name = $1)", name).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_templates (site_name, template, enabled, sizes, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (site_name, template) DO UPDATE SET enabled = $3, sizes = $4, updated_at = $5, updated_by = $6`,
			site, name, enabled, sizes, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.site", site, false, map[string]any{"template": name, "enabled": enabled, "sizes": strings.Join(sizes, ",")})
	})
}

// --- sizes (ADR-0021) ------------------------------------------------------------

// SiteSizes are the sizes a site runs: the ones its admins defined in the
// hub (custom), else the ones from its chart (its offer). Sizes over the
// site's current limits are left out.
func (s *Service) SiteSizes(ctx context.Context, site string, caps Caps) ([]engineconfig.Flavor, bool, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT spec FROM engine.site_sizes WHERE site_name = $1 ORDER BY position, name", site)
	if err != nil {
		return nil, false, err
	}
	specs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (engineconfig.Flavor, error) {
		var raw []byte
		var f engineconfig.Flavor
		if err := r.Scan(&raw); err != nil {
			return f, err
		}
		return f, json.Unmarshal(raw, &f)
	})
	if err != nil {
		return nil, false, err
	}
	if len(specs) == 0 {
		return caps.Flavors, false, nil
	}
	out := []engineconfig.Flavor{}
	for _, f := range specs {
		if caps.Limits.Check(f) == nil {
			out = append(out, f)
		}
	}
	return out, true, nil
}

// SiteSizeRows are a site's sizes as defined in the hub, including any over
// the site's current limits (with why), for the site's page.
type SiteSize struct {
	engineconfig.Flavor
	Problem string // why the site won't run it now ("" if fine)
}

func (s *Service) SiteSizeRows(ctx context.Context, site string, caps Caps) ([]SiteSize, bool, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT spec FROM engine.site_sizes WHERE site_name = $1 ORDER BY position, name", site)
	if err != nil {
		return nil, false, err
	}
	var out []SiteSize
	for rows.Next() {
		var raw []byte
		var f engineconfig.Flavor
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, false, err
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			rows.Close()
			return nil, false, err
		}
		row := SiteSize{Flavor: f}
		if err := caps.Limits.Check(f); err != nil {
			row.Problem = err.Error()
		}
		out = append(out, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > 0 {
		return out, true, nil
	}
	for _, f := range caps.Flavors {
		out = append(out, SiteSize{Flavor: f})
	}
	return out, false, nil
}

// customize copies the site's chart sizes into the hub the first time its
// admins change sizes, so editing one size doesn't drop the others.
func (s *Service) customize(ctx context.Context, tx pgx.Tx, actor, site string, caps Caps) error {
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_sizes WHERE site_name = $1", site).Scan(&n); err != nil || n > 0 {
		return err
	}
	for i, f := range caps.Flavors {
		b, _ := json.Marshal(f)
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_sizes (site_name, name, spec, position, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, site, f.Name, b, i, s.now(), actor); err != nil {
			return err
		}
	}
	return nil
}

// SaveSize adds or replaces one size at a site. It must fit the site's limits.
func (s *Service) SaveSize(ctx context.Context, actor, site string, f engineconfig.Flavor, caps Caps) error {
	if err := caps.Limits.Check(f); err != nil {
		return ValidationError{strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."}
	}
	if f.GPU.Count == 0 {
		f.GPU.ResourceName = ""
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := s.customize(ctx, tx, actor, site, caps); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_sizes (site_name, name, spec, position, updated_at, updated_by)
			VALUES ($1, $2, $3, (SELECT coalesce(max(position), -1) + 1 FROM engine.site_sizes WHERE site_name = $1), $4, $5)
			ON CONFLICT (site_name, name) DO UPDATE SET spec = $3, updated_at = $4, updated_by = $5`, site, f.Name, b, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "sizes.save", site, false, map[string]any{"size": f.Name, "cpu": f.CPU, "memory": f.Memory, "gpus": f.GPU.Count})
	})
}

// DeleteSize removes one size at a site. A site keeps at least one size.
func (s *Service) DeleteSize(ctx context.Context, actor, site, name string, caps Caps) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := s.customize(ctx, tx, actor, site, caps); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_sizes WHERE site_name = $1", site).Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return ValidationError{"A site needs at least one size."}
		}
		tag, err := tx.Exec(ctx, "DELETE FROM engine.site_sizes WHERE site_name = $1 AND name = $2", site, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "sizes.delete", site, false, map[string]any{"size": name})
	})
}
