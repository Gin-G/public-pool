// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	engineconfig "github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
)

// The template catalog (ADR-0019):
//
//   - Operators: the Templates tab of the operator console (add, edit,
//     enable or disable, delete).
//   - Operators and a site's admins: the Templates section of the site's page
//     (turn catalog templates off at the site, choose sizes per template).
func (c *Console) registerTemplates(mux *http.ServeMux) {
	mux.HandleFunc("POST /templates", c.fresh(c.operatorUpload, c.saveTemplate(true)))
	mux.HandleFunc("POST /templates/{name}", c.fresh(c.operatorUpload, c.saveTemplate(false)))
	mux.HandleFunc("POST /templates/{name}/delete", c.fresh(c.operatorForm, c.deleteTemplate))
	mux.HandleFunc("POST /templates/{name}/enabled", c.fresh(c.operatorForm, c.enableTemplate))
	mux.HandleFunc("POST /templates/{name}/icon/delete", c.fresh(c.operatorForm, c.deleteIcon))
	mux.HandleFunc("GET /template-icons/{name}", c.signedIn(c.templateIcon))
	mux.HandleFunc("POST /sites/{name}/templates/{template}", c.fresh(c.form, c.siteTemplate))
	mux.HandleFunc("POST /sites/{name}/sizes", c.fresh(c.form, c.saveSize))
	mux.HandleFunc("POST /sites/{name}/sizes/{size}/delete", c.fresh(c.form, c.deleteSize))
	mux.HandleFunc("POST /sites/{name}/networks", c.fresh(c.form, c.saveNetwork))
	mux.HandleFunc("POST /sites/{name}/networks/{network}/delete", c.fresh(c.form, c.deleteNetwork))
	// ADR-0028 §1: a site's admins suggest catalog changes; operators decide.
	mux.HandleFunc("POST /sites/{name}/template-suggestions", c.fresh(c.form, c.suggestTemplate))
	mux.HandleFunc("POST /template-suggestions/{id}/merge", c.fresh(c.operatorForm, c.decideSuggestion(true)))
	mux.HandleFunc("POST /template-suggestions/{id}/decline", c.fresh(c.operatorForm, c.decideSuggestion(false)))
}

// suggestTemplate records a site admin's suggested change to the catalog: a
// new template, or a change to one of the pool's own. Nothing changes until
// an operator merges it.
func (c *Console) suggestTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := "/sites/" + url.PathEscape(site) + "?tab=apps"
	if !s.Roles.MayManageSite(site) {
		c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
		return
	}
	name := r.FormValue("template")
	if name == "" {
		name = r.FormValue("name")
	}
	t := templates.Template{Name: name, Kind: r.FormValue("kind"), Image: r.FormValue("image"),
		Title: r.FormValue("title"), Description: r.FormValue("description")}
	_, err := c.cfg.Templates.Suggest(r.Context(), s.Sub, site, t, r.FormValue("note"))
	if c.templateError(w, r, "suggestTemplate", err, to) {
		return
	}
	http.Redirect(w, r, to+"&flash="+url.QueryEscape("Suggestion sent. A pool operator will merge or decline it; nothing changes until then."), http.StatusSeeOther)
}

func (c *Console) decideSuggestion(merge bool) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		err := c.cfg.Templates.Decide(r.Context(), s.Sub, r.PathValue("id"), merge, r.FormValue("note"))
		if c.templateError(w, r, "decideSuggestion", err, templatesTab) {
			return
		}
		msg := "Suggestion declined."
		if merge {
			msg = "Merged into the catalog. A new template starts off: turn it on when it's ready."
		}
		http.Redirect(w, r, templatesTab+"&flash="+url.QueryEscape(msg), http.StatusSeeOther)
	}
}

const templatesTab = "/?tab=templates"

// templatesData is the operator console's Templates tab.
type templatesData struct {
	Templates []templates.Template
	Kinds     []string // kinds sites can run, plus kinds already in the catalog
	// UsedAt: which sites can launch each template now.
	UsedAt map[string][]string
	// OtherVersions: per template, the sites that run their own pinned
	// version instead of its image (ADR-0032).
	OtherVersions map[string][]siteVersion
	// Suggestions: site admins' suggested changes waiting for a decision.
	Suggestions []templates.Suggestion
}

// siteCaps reads what one site's latest offer says it can run.
func (c *Console) siteCaps(ctx context.Context, site string) (templates.Caps, error) {
	var raw []byte
	err := c.store.Pool.QueryRow(ctx, "SELECT coalesce(offer::text, '')::bytea FROM engine.sites WHERE name = $1", site).Scan(&raw)
	return templates.ParseCaps(raw), err
}

// HasCustom: the pool has templates of its own (not official ones).
func (d templatesData) HasCustom() bool {
	for _, t := range d.Templates {
		if !t.Official {
			return true
		}
	}
	return false
}

// siteVersion is the image version one site runs for a template.
type siteVersion struct{ Site, Image string }

func (c *Console) loadTemplates(ctx context.Context) (templatesData, error) {
	d := templatesData{UsedAt: map[string][]string{}, OtherVersions: map[string][]siteVersion{}}
	var err error
	if d.Templates, err = c.cfg.Templates.List(ctx); err != nil {
		return d, err
	}
	rows, err := c.store.Pool.Query(ctx, "SELECT name, coalesce(offer::text, '')::bytea FROM engine.sites WHERE state = 'active' ORDER BY name")
	if err != nil {
		return d, err
	}
	caps := map[string]templates.Caps{}
	var names []string
	for rows.Next() {
		var name string
		var raw []byte
		if err := rows.Scan(&name, &raw); err != nil {
			rows.Close()
			return d, err
		}
		caps[name] = templates.ParseCaps(raw)
		names = append(names, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}
	kinds := map[string]bool{}
	for _, t := range d.Templates {
		kinds[t.Kind] = true
	}
	for _, site := range names {
		for _, k := range caps[site].Kinds {
			kinds[k] = true
		}
		ts, err := c.cfg.Templates.Launchable(ctx, site, caps[site])
		if err != nil {
			return d, err
		}
		for _, t := range ts {
			d.UsedAt[t.Name] = append(d.UsedAt[t.Name], site)
			if t.SiteImage != "" {
				d.OtherVersions[t.Name] = append(d.OtherVersions[t.Name], siteVersion{site, t.SiteImage})
			}
		}
	}
	for k := range kinds {
		d.Kinds = append(d.Kinds, k)
	}
	sort.Strings(d.Kinds)
	d.Suggestions, err = c.cfg.Templates.PendingSuggestions(ctx)
	return d, err
}

// templateError handles a refusal from the catalog. True if it answered.
func (c *Console) templateError(w http.ResponseWriter, r *http.Request, where string, err error, to string) bool {
	var ve templates.ValidationError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ve):
		http.Redirect(w, r, withError(to, ve.Msg), http.StatusSeeOther)
	case errors.Is(err, templates.ErrNotFound):
		c.messageLink(w, http.StatusNotFound, "No such template", "", to, "Back")
	default:
		c.internal(w, where, err)
	}
	return true
}

func (c *Console) saveTemplate(create bool) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		t := templates.Template{
			Name: r.FormValue("name"), Kind: r.FormValue("kind"), Image: r.FormValue("image"),
			Title: r.FormValue("title"), Description: r.FormValue("description"),
			Enabled: r.FormValue("enabled") == "1",
		}
		if !create {
			t.Name = r.PathValue("name")
		}
		err := c.cfg.Templates.Save(r.Context(), s.Sub, t, create)
		if c.templateError(w, r, "saveTemplate", err, templatesTab) {
			return
		}
		// An icon may come with the form (optional; only replaced when given).
		icon, err := uploadedIcon(r)
		if err == nil && len(icon) > 0 {
			err = c.cfg.Templates.SetIcon(r.Context(), s.Sub, t.Name, icon)
		}
		if c.templateError(w, r, "saveTemplate", err, templatesTab) {
			return
		}
		msg := "Saved " + t.Title + "."
		if create {
			msg = "Added " + t.Title + ". Sites that run " + t.Kind + " offer it now, unless their admins turn it off."
		}
		http.Redirect(w, r, withFlash(templatesTab, msg), http.StatusSeeOther)
	}
}

func (c *Console) deleteTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	err := c.cfg.Templates.Delete(r.Context(), s.Sub, r.PathValue("name"))
	if c.templateError(w, r, "deleteTemplate", err, templatesTab) {
		return
	}
	http.Redirect(w, r, withFlash(templatesTab, "Deleted. Sessions already running from it keep running."), http.StatusSeeOther)
}

// siteTemplate turns one catalog template on or off at a site and picks its sizes.
func (c *Console) siteTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site))
	if !s.Roles.MayManageSite(site) {
		c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
		return
	}
	caps, err := c.siteCaps(r.Context(), site)
	if err != nil {
		c.internal(w, "siteTemplate", err)
		return
	}
	var sizes []string
	for _, size := range r.Form["size"] {
		if slices.Contains(caps.Sizes, size) {
			sizes = append(sizes, size)
		}
	}
	// Every size ticked is the same as no limit: new sizes the site adds later apply too.
	if len(sizes) == len(caps.Sizes) {
		sizes = nil
	}
	enabled := r.FormValue("enabled") == "1"
	if enabled && len(r.Form["size"]) == 0 && len(caps.Sizes) > 0 {
		http.Redirect(w, r, withError(to, "Pick at least one size, or turn the template off."), http.StatusSeeOther)
		return
	}
	err = c.cfg.Templates.SetSite(r.Context(), s.Sub, site, r.PathValue("template"), enabled, sizes)
	if c.templateError(w, r, "siteTemplate", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Saved."), http.StatusSeeOther)
}

// --- sizes (ADR-0021) ------------------------------------------------------------

// sizeSite checks the person may manage the site and reads its caps.
func (c *Console) sizeSite(w http.ResponseWriter, r *http.Request, s *Session) (string, string, templates.Caps, bool) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site))
	if !s.Roles.MayManageSite(site) {
		c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
		return "", "", templates.Caps{}, false
	}
	caps, err := c.siteCaps(r.Context(), site)
	if err != nil {
		c.internal(w, "sizes", err)
		return "", "", templates.Caps{}, false
	}
	return site, to, caps, true
}

func (c *Console) saveSize(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, caps, ok := c.sizeSite(w, r, s)
	if !ok {
		return
	}
	gpus, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("gpus")))
	f := engineconfig.Flavor{
		Name: strings.TrimSpace(r.FormValue("size")), CPU: strings.TrimSpace(r.FormValue("cpu")),
		Memory: strings.TrimSpace(r.FormValue("memory")), EphemeralStorage: strings.TrimSpace(r.FormValue("disk")),
		GPU: engineconfig.GPU{Count: gpus, ResourceName: strings.TrimSpace(r.FormValue("gpuResource"))},
	}
	if k, v := strings.TrimSpace(r.FormValue("selectorKey")), strings.TrimSpace(r.FormValue("selectorValue")); k != "" || v != "" {
		f.NodeSelector = map[string]string{k: v}
	}
	err := c.cfg.Templates.SaveSize(r.Context(), s.Sub, site, f, caps)
	if c.templateError(w, r, "saveSize", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Saved size "+f.Name+". New sessions use it; running ones keep theirs."), http.StatusSeeOther)
}

func (c *Console) deleteSize(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, caps, ok := c.sizeSite(w, r, s)
	if !ok {
		return
	}
	err := c.cfg.Templates.DeleteSize(r.Context(), s.Sub, site, r.PathValue("size"), caps)
	if c.templateError(w, r, "deleteSize", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Size removed."), http.StatusSeeOther)
}

// --- networks (ADR-0023) ---------------------------------------------------------

// saveNetwork adds or replaces a network the site's sessions may reach. It
// must be inside the site's hubAllowedWithin; the agent re-checks it.
func (c *Console) saveNetwork(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, caps, ok := c.sizeSite(w, r, s)
	if !ok {
		return
	}
	n := engineconfig.AllowedNetwork{Name: strings.TrimSpace(r.FormValue("network")), CIDR: strings.TrimSpace(r.FormValue("cidr"))}
	for _, f := range strings.FieldsFunc(r.FormValue("ports"), func(r rune) bool { return r == ',' || r == ' ' }) {
		port, err := parsePort(f, r.FormValue("protocol"))
		if err != nil {
			http.Redirect(w, r, withError(to, err.Error()), http.StatusSeeOther)
			return
		}
		n.Ports = append(n.Ports, port)
	}
	err := c.cfg.Templates.SaveNetwork(r.Context(), s.Sub, site, n, caps)
	if c.templateError(w, r, "saveNetwork", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Saved network "+n.Name+". New sessions can reach it."), http.StatusSeeOther)
}

func (c *Console) deleteNetwork(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, _, ok := c.sizeSite(w, r, s)
	if !ok {
		return
	}
	err := c.cfg.Templates.DeleteNetwork(r.Context(), s.Sub, site, r.PathValue("network"))
	if c.templateError(w, r, "deleteNetwork", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Network removed. New sessions can't reach it; running ones keep it until they stop."), http.StatusSeeOther)
}

// parsePort reads "22" or "6000-6010".
func parsePort(f, protocol string) (engineconfig.NetworkPort, error) {
	lo, hi, ranged := strings.Cut(strings.TrimSpace(f), "-")
	p, err := strconv.Atoi(lo)
	if err != nil {
		return engineconfig.NetworkPort{}, fmt.Errorf("%q is not a port or port range", f)
	}
	port := engineconfig.NetworkPort{Port: int32(p), Protocol: strings.ToUpper(strings.TrimSpace(protocol))}
	if ranged {
		e, err := strconv.Atoi(hi)
		if err != nil {
			return engineconfig.NetworkPort{}, fmt.Errorf("%q is not a port range", f)
		}
		port.EndPort = int32(e)
	}
	return port, nil
}

// --- limits (ADR-0022) -----------------------------------------------------------

// setLimits stores one row of limits: pool-wide (operators) or, for a site,
// per person or the site's totals (its admins and operators). Empty fields
// mean no limit; all empty removes the row.
func (c *Console) setLimits(scope string) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		site, to := "", "/?tab=limits"
		if scope != limits.ScopePool {
			site = r.PathValue("name")
			to = back(r, "/sites/"+url.PathEscape(site))
			if !s.Roles.MayManageSite(site) {
				c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
				return
			}
			scope = limits.ScopeSite
			if r.FormValue("scope") == limits.ScopeSiteTotal {
				scope = limits.ScopeSiteTotal
			}
		}
		sessions, err1 := limits.IntPtr(r.FormValue("sessions"))
		gpus, err2 := limits.IntPtr(r.FormValue("gpus"))
		l := limits.Limits{MaxSessions: sessions, MaxGPUs: gpus,
			MaxCPU: strings.TrimSpace(r.FormValue("cpu")), MaxMemory: strings.TrimSpace(r.FormValue("memory"))}
		err := errors.Join(err1, err2)
		if err == nil {
			err = c.cfg.Limits.Set(r.Context(), s.Sub, scope, site, r.FormValue("who"), l)
		}
		var ve limits.ValidationError
		switch {
		case errors.As(err, &ve):
			http.Redirect(w, r, withError(to, ve.Msg), http.StatusSeeOther)
		case err != nil:
			c.internal(w, "setLimits", err)
		case l.Empty():
			http.Redirect(w, r, withFlash(to, "Limits removed."), http.StatusSeeOther)
		default:
			http.Redirect(w, r, withFlash(to, "Limits saved. They apply to new launches."), http.StatusSeeOther)
		}
	}
}

// operatorUpload is operatorForm for forms that may carry a file (an icon).
func (c *Console) operatorUpload(h handler) http.HandlerFunc {
	return c.signedIn(func(w http.ResponseWriter, r *http.Request, s *Session) {
		r.Body = http.MaxBytesReader(w, r.Body, templates.MaxIconBytes+64<<10)
		if !c.csrfOK(r, s) {
			c.message(w, http.StatusForbidden, "Request refused", "The form was stale, came from another site, or its file was too big. Reload the page and try again.", nil)
			return
		}
		if !s.Operator {
			c.message(w, http.StatusForbidden, "Pool operators only", "Only the pool's operators can do this. Nothing was changed.", nil)
			return
		}
		h(w, r, s)
	})
}

// uploadedIcon is the "icon" file of a form, if one was chosen.
func uploadedIcon(r *http.Request) ([]byte, error) {
	f, _, err := r.FormFile("icon")
	if errors.Is(err, http.ErrMissingFile) || errors.Is(err, http.ErrNotMultipart) {
		return nil, nil
	}
	if err != nil {
		return nil, templates.ValidationError{Msg: "The icon couldn't be read."}
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, templates.MaxIconBytes+1))
}

func (c *Console) enableTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	on := r.FormValue("enabled") == "1"
	err := c.cfg.Templates.SetEnabled(r.Context(), s.Sub, r.PathValue("name"), on)
	if c.templateError(w, r, "enableTemplate", err, templatesTab) {
		return
	}
	msg := "Turned on: sites that run it offer it now, unless their admins turn it off."
	if !on {
		msg = "Turned off: no site offers it now. Sessions already running keep running."
	}
	http.Redirect(w, r, withFlash(templatesTab, msg), http.StatusSeeOther)
}

func (c *Console) deleteIcon(w http.ResponseWriter, r *http.Request, s *Session) {
	err := c.cfg.Templates.SetIcon(r.Context(), s.Sub, r.PathValue("name"), nil)
	if c.templateError(w, r, "deleteIcon", err, templatesTab) {
		return
	}
	http.Redirect(w, r, withFlash(templatesTab, "Icon removed."), http.StatusSeeOther)
}

// templateIcon serves an uploaded icon to anyone signed in (the launch
// pages show it). Only PNG or JPEG is ever stored (templates.CheckIcon).
func (c *Console) templateIcon(w http.ResponseWriter, r *http.Request, _ *Session) {
	data, ctype, err := c.cfg.Templates.Icon(r.Context(), r.PathValue("name"))
	if errors.Is(err, templates.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		c.internal(w, "templateIcon", err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Disposition", "inline")
	if r.URL.Query().Has("v") {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	_, _ = w.Write(data)
}
