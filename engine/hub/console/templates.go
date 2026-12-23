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
	"strconv"
	"strings"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/limits"
	"github.com/Gin-G/public-pool/engine/hub/templates"
)

// What sites host (ADR-0034):
//
//   - A site's admins (and operators acting for it): the Apps tab of the
//     site's page. Turn any of the site's templates off and pick its sizes,
//     upload icons, and add, edit or delete console templates within what
//     the site's chart allows.
//   - Operators: the Templates tab of the operator console lists every
//     site's templates and the ban list; a ban hides a site's template, or
//     an image repository, from the pool.
func (c *Console) registerTemplates(mux *http.ServeMux) {
	mux.HandleFunc("POST /template-bans", c.fresh(c.operatorForm, c.addBan))
	mux.HandleFunc("POST /template-bans/{id}/lift", c.fresh(c.operatorForm, c.liftBan))
	mux.HandleFunc("GET /template-icons/{site}/{name}", c.signedIn(c.templateIcon))
	mux.HandleFunc("POST /sites/{name}/templates", c.fresh(c.upload, c.saveConsoleTemplate(true)))
	mux.HandleFunc("POST /sites/{name}/templates/{template}", c.fresh(c.form, c.siteTemplate))
	mux.HandleFunc("POST /sites/{name}/templates/{template}/edit", c.fresh(c.upload, c.saveConsoleTemplate(false)))
	mux.HandleFunc("POST /sites/{name}/templates/{template}/delete", c.fresh(c.form, c.deleteConsoleTemplate))
	mux.HandleFunc("POST /sites/{name}/templates/{template}/icon/delete", c.fresh(c.form, c.deleteIcon))
	mux.HandleFunc("POST /sites/{name}/sizes", c.fresh(c.form, c.saveSize))
	mux.HandleFunc("POST /sites/{name}/sizes/{size}/delete", c.fresh(c.form, c.deleteSize))
	mux.HandleFunc("POST /sites/{name}/networks", c.fresh(c.form, c.saveNetwork))
	mux.HandleFunc("POST /sites/{name}/networks/{network}/delete", c.fresh(c.form, c.deleteNetwork))
}

const templatesTab = "/?tab=templates"

// templatesData is the operator console's Templates tab.
type templatesData struct {
	// Sites: every active site's templates, by site.
	Sites []siteTemplates
	Bans  templates.Bans
}

type siteTemplates struct {
	Site      string
	Templates []templates.SiteTemplate
}

// siteCaps reads what one site's latest offer says it can run.
func (c *Console) siteCaps(ctx context.Context, site string) (templates.Caps, error) {
	var raw []byte
	err := c.store.Pool.QueryRow(ctx, "SELECT coalesce(offer::text, '')::bytea FROM engine.sites WHERE name = $1", site).Scan(&raw)
	return templates.ParseCaps(raw), err
}

// activeCaps reads what every active site's latest offer says it can run.
func (c *Console) activeCaps(ctx context.Context) ([]string, map[string]templates.Caps, error) {
	rows, err := c.store.Pool.Query(ctx, "SELECT name, coalesce(offer::text, '')::bytea FROM engine.sites WHERE state = 'active' ORDER BY name")
	if err != nil {
		return nil, nil, err
	}
	caps := map[string]templates.Caps{}
	var names []string
	for rows.Next() {
		var name string
		var raw []byte
		if err := rows.Scan(&name, &raw); err != nil {
			rows.Close()
			return nil, nil, err
		}
		caps[name] = templates.ParseCaps(raw)
		names = append(names, name)
	}
	rows.Close()
	return names, caps, rows.Err()
}

func (c *Console) loadTemplates(ctx context.Context) (templatesData, error) {
	var d templatesData
	names, caps, err := c.activeCaps(ctx)
	if err != nil {
		return d, err
	}
	for _, site := range names {
		ts, err := c.cfg.Templates.ForSite(ctx, site, caps[site])
		if err != nil {
			return d, err
		}
		d.Sites = append(d.Sites, siteTemplates{Site: site, Templates: ts})
	}
	d.Bans, err = c.cfg.Templates.Bans(ctx)
	return d, err
}

// templateError handles a refusal from the templates service. True if it answered.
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

// siteFor checks the person may manage the site in the path and reads its
// caps; it answers and returns false if not.
func (c *Console) siteFor(w http.ResponseWriter, r *http.Request, s *Session, where string) (site, to string, caps templates.Caps, ok bool) {
	site = r.PathValue("name")
	to = back(r, "/sites/"+url.PathEscape(site)+"?tab=apps")
	if !s.Roles.MayManageSite(site) {
		c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
		return "", "", caps, false
	}
	caps, err := c.siteCaps(r.Context(), site)
	if err != nil {
		c.internal(w, where, err)
		return "", "", caps, false
	}
	return site, to, caps, true
}

// saveConsoleTemplate adds (create) or edits one of a site's console
// templates; an icon may come with the form. For one of the site's chart
// templates, the edit form only sets its icon.
func (c *Console) saveConsoleTemplate(create bool) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		site, to, caps, ok := c.siteFor(w, r, s, "saveConsoleTemplate")
		if !ok {
			return
		}
		name := r.FormValue("template")
		if !create {
			name = r.PathValue("template")
		}
		chart := !create && slices.ContainsFunc(caps.Templates, func(t templates.Template) bool { return t.Name == name })
		var t templates.Template
		if !chart {
			port, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
			t = templates.Template{Name: name, Kind: r.FormValue("kind"), Image: r.FormValue("image"),
				Title: r.FormValue("title"), Description: r.FormValue("description"), Port: int32(port)}
			if t.Kind == "web" {
				strip := r.FormValue("strip_prefix") != "0"
				t.StripPrefix = &strip
			}
			if c.templateError(w, r, "saveConsoleTemplate", c.cfg.Templates.SaveConsole(r.Context(), s.Sub, site, t, caps, create), to) {
				return
			}
		}
		icon, err := uploadedIcon(r)
		if err == nil && len(icon) > 0 {
			err = c.cfg.Templates.SetIcon(r.Context(), s.Sub, site, name, caps, icon)
		}
		if c.templateError(w, r, "saveConsoleTemplate", err, to) {
			return
		}
		msg := "Saved."
		if create {
			msg = "Added " + t.Title + ". People who may launch at " + site + " see it now."
		}
		http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
	}
}

func (c *Console) deleteConsoleTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, _, ok := c.siteFor(w, r, s, "deleteConsoleTemplate")
	if !ok {
		return
	}
	err := c.cfg.Templates.DeleteConsole(r.Context(), s.Sub, site, r.PathValue("template"))
	if c.templateError(w, r, "deleteConsoleTemplate", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Deleted. Sessions already running from it keep running."), http.StatusSeeOther)
}

// siteTemplate turns one of a site's templates on or off there and picks its sizes.
func (c *Console) siteTemplate(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, caps, ok := c.siteFor(w, r, s, "siteTemplate")
	if !ok {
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
	// A machine has its own one size, and no boxes to tick (ADR-0041).
	fixed := slices.ContainsFunc(caps.Templates, func(t templates.Template) bool { return t.Name == r.PathValue("template") && t.Size != nil })
	if enabled && !fixed && len(r.Form["size"]) == 0 && len(caps.Sizes) > 0 {
		http.Redirect(w, r, withError(to, "Pick at least one size, or turn the template off."), http.StatusSeeOther)
		return
	}
	err := c.cfg.Templates.SetSite(r.Context(), s.Sub, site, r.PathValue("template"), caps, enabled, sizes)
	if c.templateError(w, r, "siteTemplate", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Saved."), http.StatusSeeOther)
}

func (c *Console) deleteIcon(w http.ResponseWriter, r *http.Request, s *Session) {
	site, to, caps, ok := c.siteFor(w, r, s, "deleteIcon")
	if !ok {
		return
	}
	err := c.cfg.Templates.SetIcon(r.Context(), s.Sub, site, r.PathValue("template"), caps, nil)
	if c.templateError(w, r, "deleteIcon", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Icon removed."), http.StatusSeeOther)
}

// addBan hides a site's template, or an image repository, from the pool.
func (c *Console) addBan(w http.ResponseWriter, r *http.Request, s *Session) {
	to := safeReturn(r.FormValue("return"))
	if to == "/" {
		to = templatesTab
	}
	b := templates.Ban{Site: r.FormValue("site"), Template: r.FormValue("template"), Repository: r.FormValue("repository"), Reason: r.FormValue("reason")}
	err := c.cfg.Templates.AddBan(r.Context(), s.Sub, b)
	if c.templateError(w, r, "addBan", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Banned: it's hidden from the pool and can't be launched. Sessions already running keep running; stop them from the site's page if needed."), http.StatusSeeOther)
}

func (c *Console) liftBan(w http.ResponseWriter, r *http.Request, s *Session) {
	err := c.cfg.Templates.LiftBan(r.Context(), s.Sub, r.PathValue("id"))
	if c.templateError(w, r, "liftBan", err, templatesTab) {
		return
	}
	http.Redirect(w, r, withFlash(templatesTab, "Ban lifted."), http.StatusSeeOther)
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

// upload is form for forms that may carry a file (an icon).
func (c *Console) upload(h handler) http.HandlerFunc {
	return c.signedIn(func(w http.ResponseWriter, r *http.Request, s *Session) {
		r.Body = http.MaxBytesReader(w, r.Body, templates.MaxIconBytes+64<<10)
		if !c.csrfOK(r, s) {
			c.message(w, http.StatusForbidden, "Request refused", "The form was stale, came from another site, or its file was too big. Reload the page and try again.", nil)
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

// templateIcon serves an uploaded icon to anyone signed in (the launch
// pages show it). Only PNG or JPEG is ever stored (templates.CheckIcon).
func (c *Console) templateIcon(w http.ResponseWriter, r *http.Request, _ *Session) {
	data, ctype, err := c.cfg.Templates.Icon(r.Context(), r.PathValue("site"), r.PathValue("name"))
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
