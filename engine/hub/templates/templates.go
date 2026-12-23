// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package templates is what each site hosts, as the hub sees it (ADR-0034).
//
//   - A site owns its templates. Those in its chart values come in its offer
//     and run as the site wrote them. Its admins may add more in the hub
//     console (console templates), if the site allows that; its agent runs
//     them only within the site's own limits (kinds, registries, digests).
//   - A site's admins turn any of its templates off at the site and choose
//     which of its sizes each may use.
//   - Pool operators can't add or change templates. They can ban one: a
//     site's template, or an image repository at every site. A banned
//     template isn't listed and the hub won't launch it.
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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/imageref"
)

var (
	ErrNotFound = errors.New("not found")
	nameRE      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
)

// Where a template comes from.
const (
	SourceSite    = "site"    // the site's chart values (its offer)
	SourceConsole = "console" // added by the site's admins in the hub console
)

// ValidationError is a refusal safe to show to the person who asked.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

// Template is one thing a site hosts.
type Template struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Image       string `json:"image"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Port and StripPrefix: kind "web" only (the port the image serves
	// HTTP on; whether the hub strips /s/<route>/, default true).
	Port        int32 `json:"port,omitempty"`
	StripPrefix *bool `json:"stripPrefix,omitempty"`
	// Size: the one size of a template whose resources its site fixes (kind
	// "machine", ADR-0041), instead of the site's sizes. Site templates only.
	Size *engineconfig.Flavor `json:"size,omitempty"`
	// Icon is the URL of the template's icon on the hub: one its site's
	// admins uploaded (versioned by its content), else its kind's, else "".
	Icon   string `json:"icon,omitempty"`
	Source string `json:"source"`
}

// KindIcons are the built-in icons by kind (engine/hub/console/static/icons).
var KindIcons = map[string]string{
	"codeServer": "/static/icons/code.svg",
	"terminal":   "/static/icons/terminal.svg",
	"jupyterlab": "/static/icons/jupyter.svg",
	"desktop":    "/static/icons/desktop.svg",
	KindMachine:  "/static/icons/machine.svg",
}

// KindMachine is a workload the site's chart defines whole, which its agent
// only switches on and off (ADR-0041): never a console template.
const KindMachine = "machine"

// MaxIconBytes caps an uploaded icon.
const MaxIconBytes = 256 << 10

// MinWebPort and MaxWebPort bound a "web" template's port: sessions run as
// a non-root uid with no capabilities, so they can't listen below 1024.
const MinWebPort, MaxWebPort = 1024, 65535

// checkConsole validates a console template against what the site allows
// (the agent checks the same again before running it).
func (t *Template) checkConsole(caps Caps) error {
	t.Name, t.Kind, t.Image = strings.TrimSpace(t.Name), strings.TrimSpace(t.Kind), strings.TrimSpace(t.Image)
	t.Title, t.Description = strings.TrimSpace(t.Title), strings.TrimSpace(t.Description)
	kinds := caps.ConsoleKinds()
	switch {
	case kinds == nil:
		return ValidationError{"This site doesn't take templates from the console: its admins list them in its chart values (publicPool.sessions.templates)."}
	case !nameRE.MatchString(t.Name):
		return ValidationError{"The name must be lowercase letters, digits and '-' (like steam-desktop)."}
	case !slices.Contains(kinds, t.Kind):
		return ValidationError{"Pick a kind this site runs for console templates: " + strings.Join(kinds, ", ") + "."}
	case t.Title == "" || len(t.Title) > 80:
		return ValidationError{"Give it a title (up to 80 characters)."}
	case len(t.Description) > 500:
		return ValidationError{"Keep the description under 500 characters."}
	}
	for _, own := range caps.Templates {
		if own.Name == t.Name {
			return ValidationError{"This site's chart already has a template named " + t.Name + ": pick another name."}
		}
	}
	if err := imageref.Check(t.Image); err != nil {
		return ValidationError{err.Error()}
	}
	if !imageref.RegistryAllowed(t.Image, caps.AllowedRegistries) {
		return ValidationError{"This site doesn't allow images from " + imageref.Repository(t.Image) + " for console templates (publicPool.sessions.allowedRegistries)."}
	}
	if caps.RequireDigest && !imageref.Pinned(t.Image) {
		return ValidationError{"This site runs console templates only with images pinned by digest (registry/repository:tag@sha256:…). `docker buildx imagetools inspect <image>` shows the digest."}
	}
	if t.Kind == "web" {
		if t.Port < MinWebPort || t.Port > MaxWebPort {
			return ValidationError{fmt.Sprintf("A web template needs the port its image serves HTTP on, %d-%d.", MinWebPort, MaxWebPort)}
		}
	} else {
		t.Port, t.StripPrefix = 0, nil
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

// SiteTemplate is one of a site's templates, with the site's settings for
// it and whether it can be launched.
type SiteTemplate struct {
	Template
	Site        string   `json:"-"`
	SiteEnabled bool     `json:"-"` // the site's own switch (default on)
	Sizes       []string `json:"sizes"`
	// Chosen: the site limited the sizes (else every site size).
	Chosen []string `json:"-"`
	// Blocked: why the site can't run it now ("" when it can).
	Blocked string `json:"-"`
	// Banned: the operators' reason, if it's banned.
	Banned string `json:"-"`
	// Shadowed: a console template the site's chart now defines too (the
	// chart's runs).
	Shadowed bool `json:"-"`
	// SiteImage: the version the site runs instead of Image, when it pins
	// another (ADR-0032); "" when they're the same.
	SiteImage string    `json:"-"`
	UpdatedAt time.Time `json:"-"`
	UpdatedBy string    `json:"-"`
}

// Launchable: on at the site, runnable there, not banned.
func (t SiteTemplate) Launchable() bool {
	return t.SiteEnabled && t.Blocked == "" && t.Banned == "" && !t.Shadowed && len(t.Sizes) > 0
}

// RunsImage is the image the site actually runs for it.
func (t SiteTemplate) RunsImage() string {
	if t.SiteImage != "" {
		return t.SiteImage
	}
	return t.Image
}

type siteRow struct {
	spec      *Template
	enabled   bool
	sizes     []string
	iconHash  string
	updatedAt time.Time
	updatedBy string
}

func (s *Service) siteRows(ctx context.Context, site string) (map[string]siteRow, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT name, spec, enabled, sizes,
		coalesce(encode(substring(sha256(icon) from 1 for 6), 'hex'), ''), updated_at,
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = updated_by), updated_by)
		FROM engine.site_templates WHERE site_name = $1`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]siteRow{}
	for rows.Next() {
		var name string
		var spec []byte
		var r siteRow
		if err := rows.Scan(&name, &spec, &r.enabled, &r.sizes, &r.iconHash, &r.updatedAt, &r.updatedBy); err != nil {
			return nil, err
		}
		if spec != nil {
			var t Template
			if err := json.Unmarshal(spec, &t); err != nil {
				return nil, err
			}
			t.Name, t.Source = name, SourceConsole
			r.spec = &t
		}
		out[name] = r
	}
	return out, rows.Err()
}

// ForSite returns all of site's templates (its own and its console ones),
// with its settings, by title.
func (s *Service) ForSite(ctx context.Context, site string, caps Caps) ([]SiteTemplate, error) {
	sizes, _, err := s.SiteSizes(ctx, site, caps)
	if err != nil {
		return nil, err
	}
	var sizeNames []string
	for _, f := range sizes {
		sizeNames = append(sizeNames, f.Name)
	}
	rows, err := s.siteRows(ctx, site)
	if err != nil {
		return nil, err
	}
	bans, err := s.Bans(ctx)
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, t := range caps.Templates {
		own[t.Name] = true
	}
	out := []SiteTemplate{}
	add := func(t Template, r siteRow, hasRow bool) {
		st := SiteTemplate{Template: t, Site: site, SiteEnabled: true}
		if hasRow {
			st.SiteEnabled, st.Chosen, st.UpdatedAt, st.UpdatedBy = r.enabled, r.sizes, r.updatedAt, r.updatedBy
		}
		if r.iconHash != "" {
			st.Icon = "/template-icons/" + site + "/" + t.Name + "?v=" + r.iconHash
		} else {
			st.Icon = KindIcons[t.Kind]
		}
		console := t.Source == SourceConsole
		switch {
		case !slices.Contains(caps.Kinds, t.Kind):
			st.Blocked = "this site's agent doesn't run " + t.Kind
		case console && !slices.Contains(caps.ConsoleKinds(), t.Kind):
			st.Blocked = "this site no longer takes " + t.Kind + " templates from the console (publicPool.sessions.console)"
		case console && !imageref.RegistryAllowed(t.Image, caps.AllowedRegistries):
			st.Blocked = "this site doesn't allow the image " + t.Image + " for console templates (publicPool.sessions.allowedRegistries)"
		case console && caps.RequireDigest && !imageref.Pinned(t.Image):
			st.Blocked = "this site runs console templates only with images pinned by digest (publicPool.sessions.requireDigest)"
		}
		if pin, ok := caps.ImagePins.For(t.Image); ok {
			if pin != imageref.Canonical(t.Image) {
				st.SiteImage = pin
			}
		} else if caps.PinnedOnly && st.Blocked == "" {
			st.Blocked = "this site runs only the image versions it pins (publicPool.sessions.pinnedOnly), and pins none for " + imageref.Repository(t.Image)
		}
		st.Banned = bans.Reason(site, st)
		st.Shadowed = console && own[t.Name]
		if t.Size != nil {
			st.Sizes, st.Chosen = []string{t.Size.Name}, nil
		}
		for _, size := range sizeNames {
			if t.Size != nil {
				break
			}
			if len(st.Chosen) == 0 || slices.Contains(st.Chosen, size) {
				st.Sizes = append(st.Sizes, size)
			}
		}
		if st.Sizes == nil {
			st.Sizes = []string{}
		}
		out = append(out, st)
	}
	for _, t := range caps.Templates {
		r, ok := rows[t.Name]
		add(t, r, ok)
	}
	for name, r := range rows {
		if r.spec != nil {
			add(*rows[name].spec, r, true)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := strings.ToLower(out[i].Title), strings.ToLower(out[j].Title); a != b {
			return a < b
		}
		return out[i].Name < out[j].Name
	})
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

// own: name is one of the site's own (chart) templates.
func own(caps Caps, name string) bool {
	return slices.ContainsFunc(caps.Templates, func(t Template) bool { return t.Name == name })
}

// SetSite records a site's choice for one of its templates: on or off, and
// which of the site's sizes it may use (empty: all). The caller checks that
// actor may manage the site.
func (s *Service) SetSite(ctx context.Context, actor, site, name string, caps Caps, enabled bool, sizes []string) error {
	if sizes == nil {
		sizes = []string{}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		q := `UPDATE engine.site_templates SET enabled = $3, sizes = $4, updated_at = $5, updated_by = $6
			WHERE site_name = $1 AND name = $2 AND spec IS NOT NULL`
		if own(caps, name) {
			q = `INSERT INTO engine.site_templates (site_name, name, enabled, sizes, updated_at, updated_by)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (site_name, name) DO UPDATE SET enabled = $3, sizes = $4, updated_at = $5, updated_by = $6`
		}
		tag, err := tx.Exec(ctx, q, site, name, enabled, sizes, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "templates.site", site, false, map[string]any{"template": name, "enabled": enabled, "sizes": strings.Join(sizes, ",")})
	})
}

// SaveConsole adds or replaces one of a site's console templates (its admins
// and operators acting for it), within what the site allows.
func (s *Service) SaveConsole(ctx context.Context, actor, site string, t Template, caps Caps, create bool) error {
	if err := t.checkConsole(caps); err != nil {
		return err
	}
	spec, err := json.Marshal(Template{Kind: t.Kind, Image: t.Image, Title: t.Title, Description: t.Description, Port: t.Port, StripPrefix: t.StripPrefix})
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		q := `UPDATE engine.site_templates SET spec = $3, updated_at = $4, updated_by = $5
			WHERE site_name = $1 AND name = $2 AND spec IS NOT NULL`
		if create {
			q = `INSERT INTO engine.site_templates (site_name, name, spec, enabled, updated_at, updated_by)
				VALUES ($1, $2, $3, true, $4, $5) ON CONFLICT DO NOTHING`
		}
		tag, err := tx.Exec(ctx, q, site, t.Name, spec, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if create {
				return ValidationError{"This site already has a template named " + t.Name + "."}
			}
			return ErrNotFound
		}
		action := "templates.update"
		if create {
			action = "templates.create"
			// Approvals left from an earlier template of this name aren't for this one.
			if err := dropApprovals(ctx, tx, site, t.Name, s.now()); err != nil {
				return err
			}
		}
		return store.Audit(ctx, tx, actor, action, site, false, map[string]any{"template": t.Name, "kind": t.Kind, "image": t.Image})
	})
}

// dropApprovals forgets who was approved for a template, and who asked
// (ADR-0037), so that a later template of the same name starts with none.
func dropApprovals(ctx context.Context, tx pgx.Tx, site, name string, now time.Time) error {
	for _, q := range []string{
		"DELETE FROM engine.template_approvals WHERE site_name = $1 AND template = $2",
		`UPDATE engine.pending_access SET approvals = coalesce((SELECT jsonb_agg(a) FROM jsonb_array_elements(approvals) a
			WHERE a->>'template' <> $2), '[]') WHERE site_name = $1`,
	} {
		if _, err := tx.Exec(ctx, q, site, name); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE engine.access_requests SET state = 'declined', decided_at = $3, decided_by = 'system', decision_note = 'the app was removed'
		WHERE site_name = $1 AND template = $2 AND state = 'pending'`, site, name, now)
	return err
}

// DeleteConsole removes one of a site's console templates, and everyone's
// approvals for it. Running sessions keep running.
func (s *Service) DeleteConsole(ctx context.Context, actor, site, name string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM engine.site_templates WHERE site_name = $1 AND name = $2 AND spec IS NOT NULL", site, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := dropApprovals(ctx, tx, site, name, s.now()); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.delete", site, false, map[string]any{"template": name})
	})
}

// SetIcon stores the icon of one of a site's templates: PNG or JPEG, at most
// MaxIconBytes and 1024 pixels a side. Empty data removes it.
func (s *Service) SetIcon(ctx context.Context, actor, site, name string, caps Caps, data []byte) error {
	ctype := ""
	var icon any
	if len(data) > 0 {
		var err error
		if ctype, err = CheckIcon(data); err != nil {
			return err
		}
		icon = data
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if own(caps, name) {
			if _, err := tx.Exec(ctx, `INSERT INTO engine.site_templates (site_name, name, enabled, updated_at, updated_by)
				VALUES ($1, $2, true, $3, $4) ON CONFLICT DO NOTHING`, site, name, s.now(), actor); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE engine.site_templates SET icon = $3, icon_type = $4, updated_at = $5, updated_by = $6 WHERE site_name = $1 AND name = $2",
			site, name, icon, ctype, s.now(), actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "templates.icon", site, false, map[string]any{"template": name, "bytes": len(data)})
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

// Icon returns the uploaded icon of one of a site's templates.
func (s *Service) Icon(ctx context.Context, site, name string) ([]byte, string, error) {
	var data []byte
	var ctype string
	err := s.Store.Pool.QueryRow(ctx, "SELECT icon, icon_type FROM engine.site_templates WHERE site_name = $1 AND name = $2 AND icon IS NOT NULL",
		site, name).Scan(&data, &ctype)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	return data, ctype, err
}

// --- bans (operators) -----------------------------------------------------------

// Ban hides templates from the pool: one site's template (Site and
// Template), or every template whose image is from Repository, at one site
// (Site) or all (no Site). The site may still run it; the hub won't list or
// launch it.
type Ban struct {
	ID         int64
	Site       string
	Template   string
	Repository string
	Reason     string
	CreatedAt  time.Time
	CreatedBy  string
}

// Bans is the pool's ban list.
type Bans []Ban

// Reason is why t at site is banned, or "".
func (bs Bans) Reason(site string, t SiteTemplate) string {
	repos := []string{imageref.Repository(t.Image), imageref.Repository(t.RunsImage())}
	for _, b := range bs {
		if b.Site != "" && b.Site != site {
			continue
		}
		if (b.Template != "" && b.Template == t.Name) || (b.Repository != "" && slices.Contains(repos, b.Repository)) {
			return b.Reason
		}
	}
	return ""
}

// Bans lists the pool's bans, newest first.
func (s *Service) Bans(ctx context.Context) (Bans, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT id, coalesce(site_name, ''), coalesce(template, ''), coalesce(repository, ''), reason, created_at,
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = created_by), created_by)
		FROM engine.template_bans ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Ban, error) {
		var b Ban
		err := r.Scan(&b.ID, &b.Site, &b.Template, &b.Repository, &b.Reason, &b.CreatedAt, &b.CreatedBy)
		return b, err
	})
}

// AddBan records a ban (operators only; the caller checks).
func (s *Service) AddBan(ctx context.Context, actor string, b Ban) error {
	b.Site, b.Template, b.Reason = strings.TrimSpace(b.Site), strings.TrimSpace(b.Template), strings.TrimSpace(b.Reason)
	if r := strings.TrimSpace(b.Repository); r != "" {
		if imageref.Check(r) != nil && imageref.Check(r+":x") != nil {
			return ValidationError{"That isn't an image repository (like docker.io/someone/miner)."}
		}
		b.Repository = imageref.Repository(r)
	}
	switch {
	case b.Template == "" && b.Repository == "":
		return ValidationError{"Ban a site's template, or an image repository."}
	case b.Template != "" && b.Repository != "":
		return ValidationError{"Ban a template or a repository, not both at once."}
	case b.Template != "" && b.Site == "":
		return ValidationError{"A template ban is for one site: templates belong to their sites."}
	case b.Reason == "" || len(b.Reason) > 500:
		return ValidationError{"Say why (up to 500 characters): the site's admins see it."}
	}
	nullable := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if b.Site != "" {
			var ok bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.sites WHERE name = $1)", b.Site).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.template_bans (site_name, template, repository, reason, created_at, created_by)
			VALUES ($1, $2, $3, $4, $5, $6)`, nullable(b.Site), nullable(b.Template), nullable(b.Repository), b.Reason, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.ban", b.Site, true, map[string]any{"template": b.Template, "repository": b.Repository, "reason": b.Reason})
	})
}

// LiftBan removes a ban (operators only).
func (s *Service) LiftBan(ctx context.Context, actor, id string) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return ErrNotFound
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var b Ban
		err := tx.QueryRow(ctx, `DELETE FROM engine.template_bans WHERE id = $1
			RETURNING coalesce(site_name, ''), coalesce(template, ''), coalesce(repository, '')`, n).Scan(&b.Site, &b.Template, &b.Repository)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.unban", b.Site, false, map[string]any{"template": b.Template, "repository": b.Repository})
	})
}
