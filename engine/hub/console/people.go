// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/limits"
	"github.com/Gin-G/public-pool/engine/hub/mail"
	"github.com/Gin-G/public-pool/engine/hub/maintenance"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// People and site access (ADR-0017):
//
//   - Operators: the People tab of the operator console (add people, make or
//     unmake operators, suspend, restore, remove access) and every site page.
//   - Site admins: their sites' pages (who may use the site, access requests).
//   - Everyone: ask for access to a site from My sites.
//
// Every change needs a recent sign-in, like the other operator actions.
func (c *Console) registerPeople(mux *http.ServeMux) {
	mux.HandleFunc("POST /people", c.fresh(c.operatorForm, c.addPerson))
	mux.HandleFunc("POST /people/operator", c.fresh(c.operatorForm, c.setOperator))
	mux.HandleFunc("POST /people/suspend", c.fresh(c.operatorForm, c.suspend))
	mux.HandleFunc("POST /people/restore", c.fresh(c.operatorForm, c.restore))
	mux.HandleFunc("POST /people/remove", c.fresh(c.operatorForm, c.removePerson))
	mux.HandleFunc("POST /access/pending/{id}/cancel", c.fresh(c.form, c.cancelPending))
	c.registerPersonAccess(mux)

	mux.HandleFunc("GET /sites/{name}", c.signedIn(c.sitePage))
	mux.HandleFunc("POST /sites/{name}/access", c.fresh(c.form, c.grantSite))
	mux.HandleFunc("POST /sites/{name}/access/remove", c.fresh(c.form, c.revokeSite))
	mux.HandleFunc("POST /sites/{name}/approvals", c.fresh(c.form, c.setApprovals))
	mux.HandleFunc("POST /access-requests/{id}/approve", c.fresh(c.form, c.decideAccess(true)))
	mux.HandleFunc("POST /access-requests/{id}/decline", c.fresh(c.form, c.decideAccess(false)))

	mux.HandleFunc("POST /my/access-requests", c.form(c.requestAccess))
}

// peopleData is the operator console's People tab.
type peopleData struct {
	People   []access.Person
	Sites    []enrollment.Site // active sites, for the Add form
	Pending  []access.Pending
	Requests []access.Request // pending access requests, every site
}

func (c *Console) loadPeople(ctx context.Context) (peopleData, error) {
	var d peopleData
	var err error
	if d.People, err = c.access.ListPeople(ctx); err != nil {
		return d, err
	}
	if d.Pending, err = c.access.ListPending(ctx, ""); err != nil {
		return d, err
	}
	sites, err := c.svc.ListSites(ctx, "")
	if err != nil {
		return d, err
	}
	for _, site := range sites {
		if site.State == "active" {
			d.Sites = append(d.Sites, site)
		}
	}
	d.Requests, err = c.access.ListRequests(ctx, access.RequestFilter{Pending: true})
	return d, err
}

// back is where a form returns to: its "return" field, else fallback.
func back(r *http.Request, fallback string) string {
	if r.FormValue("return") == "" {
		return fallback
	}
	return safeReturn(r.FormValue("return"))
}

func withError(path, msg string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "error=" + url.QueryEscape(msg)
}

// accessError handles a refusal from the access service. True if it answered.
func (c *Console) accessError(w http.ResponseWriter, r *http.Request, where string, err error, to string) bool {
	var ve access.ValidationError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ve):
		http.Redirect(w, r, withError(to, ve.Msg), http.StatusSeeOther)
	case errors.Is(err, access.ErrNotFound):
		c.messageLink(w, http.StatusNotFound, "Not found", "That person, site or request doesn't exist, or you can't manage it.", to, "Back")
	default:
		c.internal(w, where, err)
	}
	return true
}

// --- operators: people ----------------------------------------------------------

const peopleTab = "/?tab=people"

// addPerson makes someone a member (they may sign in) and, for each site
// chosen, a site user there (they may launch). Someone who hasn't signed in
// yet gets it all at their first sign-in with that verified email.
func (c *Console) addPerson(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	who := r.FormValue("who")
	res, err := c.access.AddMember(r.Context(), s.Sub, who)
	if c.accessError(w, r, "addPerson", err, to) {
		return
	}
	if !res.Pending() {
		who = res.Sub
	}
	sites, refusal, err := c.grantSites(r, s, who, r.Form["site"])
	if err != nil {
		c.internal(w, "addPerson", err)
		return
	}
	launch := ""
	if len(sites) > 0 {
		launch = " and are a site user at " + strings.Join(sites, ", ")
	}
	var msg string
	switch {
	case res.Pending():
		msg = c.pendingNote(r.Context(), s, res.Email, "access to "+c.cfg.DisplayName+launch)
	case res.Already && launch == "":
		msg = "They were already a member."
	default:
		msg = "Added. They can sign in now" + launch + "."
	}
	if launch != "" {
		msg += " Each site's admins approve what they may launch there."
	}
	if refusal != "" {
		http.Redirect(w, r, withError(withFlash(to, msg), "Not added at "+refusal), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

// pendingNote emails someone access that waits for their first sign-in (when
// email is on) and says what happened.
func (c *Console) pendingNote(ctx context.Context, s *Session, email, what string) string {
	msg := "Added " + email + ". It applies when they first sign in with that (verified) email."
	if c.cfg.Mail == nil {
		return msg + " Email is off on this hub, so let them know: " + c.cfg.PublicURL + "/my"
	}
	subject := fmt.Sprintf("You've been given %s", what)
	body := fmt.Sprintf(`Hello,

%[1]s gave you %[2]s.

Sign in at %[3]s/my with %[4]s. From there you can launch
the apps a site's admins approved for you (%[3]s/app/), and ask for others.

This is good for %[5]d days. Nothing in this message is secret: signing in
is what proves who you are.

--
%[6]s, %[3]s
If you didn't expect this, you can ignore it.
`, s.Display(), what, c.cfg.PublicURL, email, int(access.PendingTTL.Hours()/24), c.cfg.DisplayName)
	err := c.cfg.Mail.Send(ctx, mail.Message{To: email, Subject: subject, Body: body})
	detail := map[string]any{"to": email, "what": what}
	if err != nil {
		detail["error"] = err.Error()
		_ = store.Audit(ctx, c.store.Pool, s.Sub, "access.email-failed", "", false, detail)
		return msg + " The email to them was not sent (" + err.Error() + "); let them know yourself."
	}
	_ = store.Audit(ctx, c.store.Pool, s.Sub, "access.email-sent", "", false, detail)
	return msg + " Emailed them."
}

func (c *Console) setOperator(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	on := r.FormValue("on") == "1"
	err := c.access.SetOperator(r.Context(), s.Sub, r.FormValue("sub"), on)
	if c.accessError(w, r, "setOperator", err, to) {
		return
	}
	msg := "They're a pool operator now."
	if !on {
		msg = "They're no longer a pool operator."
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

func (c *Console) suspend(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	err := c.access.Suspend(r.Context(), s.Sub, r.FormValue("sub"))
	if c.accessError(w, r, "suspend", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Suspended. They're signed out, can't sign in, and their sessions are being stopped."), http.StatusSeeOther)
}

func (c *Console) restore(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	err := c.access.Restore(r.Context(), s.Sub, r.FormValue("sub"))
	if c.accessError(w, r, "restore", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Restored, with the roles they had."), http.StatusSeeOther)
}

func (c *Console) removePerson(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	err := c.access.RemoveAccess(r.Context(), s.Sub, r.FormValue("sub"))
	if c.accessError(w, r, "removePerson", err, to) {
		return
	}
	msg := "Their access is removed and their sessions are being stopped."
	if c.cfg.SignIn == "open" {
		msg += " (This hub's sign-in is open, so they can still sign in; suspend them to keep them out.)"
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

func (c *Console) cancelPending(w http.ResponseWriter, r *http.Request, s *Session) {
	to := back(r, peopleTab)
	err := c.access.CancelPending(r.Context(), s.Sub, s.Roles, r.PathValue("id"))
	if c.accessError(w, r, "cancelPending", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Withdrawn."), http.StatusSeeOther)
}

// --- sites: who may use them -------------------------------------------------------

type siteData struct {
	Site    enrollment.Site
	Members []access.SiteMember
	Pending []access.Pending
	// Grids: the approvals table of each site user, by subject; NewGrid is
	// the empty one, for the Give access form (ADR-0037).
	Grids    map[string]approvalGrid
	NewGrid  approvalGrid
	Requests []access.Request // pending
	Past     []access.Request // decided, newest first
	Denials  []access.Denial
	IsAdmin  bool
	Return   string
	// Tab: overview, apps (templates and sizes), networks, limits, access.
	Tab string
	// Templates: what this site hosts (ADR-0034): its chart's and its
	// console templates. ConsoleKinds: the kinds its admins may add here
	// (nil: the site takes none from the console); Registries and
	// RequireDigest: where their images may come from.
	Templates     []templates.SiteTemplate
	ConsoleKinds  []string
	Registries    []string
	RequireDigest bool
	Sizes         []string // the site's size names
	// SizeRows: the site's sizes in full (ADR-0021); CustomSizes when its
	// admins defined them here (else they come from the site's chart).
	SizeRows    []templates.SiteSize
	CustomSizes bool
	Limits      engineconfig.SizeLimits
	// ADR-0023: networks set here for this site's sessions, and the ranges
	// the site lets the hub open.
	Networks         []templates.SiteNetwork
	HubAllowedWithin []string
	// ADR-0022: limits at this site (per person and totals), what applies
	// when nobody set one, and what's in use now.
	PersonLimits  []limits.Row
	TotalLimits   []limits.Row
	DefaultPerson limits.Limits
	// Session timeouts at this site (ADR-0033).
	Timeouts timeoutsView
	InUse    limits.Usage
	Capacity *templates.NodeCapacity // nil: the site doesn't report it
	People   []limits.PersonUsage    // who has live sessions here
	// The cluster at a glance: health, and what sessions use against what
	// its nodes hold (else its total limits).
	Health string
	Gauges []gauge
	// Problems: the site's failing preflight checks; while it isn't Ready it
	// takes no sessions.
	Problems []templates.CheckProblem
	// HubKeys: the site's trust in the hub's signing keys (ADR-0031).
	HubKeys hubKeyView
	// Maintenance tab (ADR-0024): the site's windows, open ones first, and
	// how many sessions there haven't ended (Remove needs none, or force).
	Windows []maintenance.Window
	Live    int
}

func (c *Console) sitePage(w http.ResponseWriter, r *http.Request, s *Session) {
	ctx := r.Context()
	name := r.PathValue("name")
	if !s.Roles.MayManageSite(name) {
		c.messageLink(w, http.StatusNotFound, "No such site", "Either there's no site by that name, or you aren't one of its admins.", "/my", "My sites")
		return
	}
	sites, err := c.svc.ListSites(ctx, "")
	if err != nil {
		c.internal(w, "sitePage", err)
		return
	}
	d := siteData{IsAdmin: s.Roles.IsAdmin(name), Return: "/sites/" + url.PathEscape(name), Tab: "overview"}
	switch t := r.URL.Query().Get("tab"); t {
	case "apps", "networks", "limits", "access", "maintenance":
		d.Tab = t
		d.Return += "?tab=" + t
	}
	found := false
	for _, x := range sites {
		if x.Name == name {
			d.Site, found = x, true
		}
	}
	if !found {
		c.message(w, http.StatusNotFound, "No such site", "", nil)
		return
	}
	if d.Members, err = c.access.SiteMembers(ctx, name); err == nil {
		if d.Pending, err = c.access.ListPending(ctx, name); err == nil {
			if d.Denials, err = c.access.SiteDenials(ctx, name); err == nil {
				var reqs []access.Request
				if reqs, err = c.access.ListRequests(ctx, access.RequestFilter{Site: name, Limit: 50}); err == nil {
					for _, q := range reqs {
						if q.State == "pending" {
							d.Requests = append(d.Requests, q)
						} else {
							d.Past = append(d.Past, q)
						}
					}
				}
			}
		}
	}
	if err == nil {
		var caps templates.Caps
		if caps, err = c.siteCaps(ctx, name); err == nil {
			d.Limits, d.Capacity, d.Problems = caps.Limits, caps.Capacity, caps.Problems
			d.HubKeys = c.hubKeys(ctx, caps)
			if d.SizeRows, d.CustomSizes, err = c.cfg.Templates.SiteSizeRows(ctx, name, caps); err == nil {
				for _, r := range d.SizeRows {
					if r.Problem == "" {
						d.Sizes = append(d.Sizes, r.Name)
					}
				}
				d.Templates, err = c.cfg.Templates.ForSite(ctx, name, caps)
				d.NewGrid = newApprovalGrid(nil, d.Templates, d.Sizes)
				d.Grids = map[string]approvalGrid{}
				for _, m := range d.Members {
					if m.Role == access.RoleUser {
						d.Grids[m.Sub] = newApprovalGrid(m.Approvals, d.Templates, d.Sizes)
					}
				}
			}
			d.ConsoleKinds, d.Registries, d.RequireDigest = caps.ConsoleKinds(), caps.AllowedRegistries, caps.RequireDigest
			if err == nil {
				d.HubAllowedWithin = caps.HubAllowedWithin
				d.Networks, err = c.cfg.Templates.SiteNetworks(ctx, name, caps)
			}
			if err == nil {
				d.PersonLimits, err = c.cfg.Limits.List(ctx, limits.ScopeSite, name)
			}
			if err == nil {
				d.TotalLimits, err = c.cfg.Limits.List(ctx, limits.ScopeSiteTotal, name)
			}
			if err == nil {
				var e limits.Effective
				// The default for someone with no limits of their own here.
				if e, err = c.cfg.Limits.For(ctx, "", name, caps.MaxSessionsPerUser); err == nil {
					d.DefaultPerson = e.Site
				}
			}
			if err == nil {
				tv := timeoutsView{Default: c.cfg.Limits.TimeoutDefaults, IdleCap: caps.IdleCap, MaxLifetimeCap: caps.MaxLifetimeCap}
				if tv.Set, err = c.cfg.Limits.GetTimeouts(ctx, name); err == nil {
					if tv.Pool, err = c.cfg.Limits.GetTimeouts(ctx, ""); err == nil {
						tv.Effective, err = c.cfg.Limits.EffectiveTimeouts(ctx, name, caps.IdleCap, caps.MaxLifetimeCap)
					}
				}
				d.Timeouts = tv
			}
			if err == nil {
				var cur limits.Current
				if cur, err = c.cfg.Limits.Current(ctx, "", name); err == nil {
					d.InUse = cur.SiteTotal
				}
			}
			if err == nil {
				d.People, err = c.cfg.Limits.ByPerson(ctx, name)
			}
			if err == nil {
				var total limits.Limits
				if len(d.TotalLimits) > 0 {
					total = d.TotalLimits[0].Limits
				}
				d.Gauges = siteGauges(d.InUse, caps.Capacity, total)
				var health map[string]string
				if health, err = c.healths(ctx); err == nil {
					d.Health = cmp.Or(health[name], workorders.HealthUnknown)
				}
			}
		}
	}
	if err == nil && d.Tab == "maintenance" {
		if d.Windows, err = c.cfg.Maintenance.List(ctx, name, 50); err == nil && c.cfg.Orders != nil {
			d.Live, err = c.cfg.Orders.LiveAt(ctx, name)
		}
	}
	if err != nil {
		c.internal(w, "sitePage", err)
		return
	}
	c.render(w, http.StatusOK, "site", page{Session: s, Title: "Site " + name, Flash: r.URL.Query().Get("flash"),
		Error: r.URL.Query().Get("error"), Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin, Data: d})
}

func (c *Console) grantSite(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site))
	role := r.FormValue("role")
	list := approvalsFrom(r)
	res, err := c.access.Grant(r.Context(), s.Sub, s.Roles, site, r.FormValue("who"), role, list...)
	if c.accessError(w, r, "grantSite", err, to) {
		return
	}
	what := "site user"
	if role == access.RoleAdmin {
		what = "site admin"
	}
	msg := "Added as " + what + "."
	if role == access.RoleUser {
		if len(list) > 0 {
			msg = "Saved. They're a site user, approved for what you ticked (and anything they had)."
		} else {
			msg += " They can't launch anything until a site admin approves an app for them."
		}
	}
	switch {
	case res.Already:
		msg = "They already had that."
	case res.Pending():
		msg = c.pendingNote(r.Context(), s, res.Email, fmt.Sprintf("access to site %s on %s (%s)", site, c.cfg.DisplayName, what))
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

func (c *Console) revokeSite(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site))
	role := r.FormValue("role")
	err := c.access.Revoke(r.Context(), s.Sub, s.Roles, site, r.FormValue("sub"), role)
	if c.accessError(w, r, "revokeSite", err, to) {
		return
	}
	msg := "Removed from the site; any sessions they had here are being stopped."
	if role == access.RoleAdmin {
		msg = "They're a site user now, no longer an admin, and may launch only what's approved for them below."
	}
	if r.FormValue("sub") == s.Sub && !s.Operator {
		http.Redirect(w, r, withFlash("/my", msg), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

func (c *Console) decideAccess(approve bool) handler {
	return func(w http.ResponseWriter, r *http.Request, s *Session) {
		to := back(r, "/my")
		q, err := c.access.DecideRequest(r.Context(), s.Sub, s.Roles, r.PathValue("id"), approve, r.FormValue("note"))
		if c.accessError(w, r, "decideAccess", err, to) {
			return
		}
		msg := q.Display() + " may use " + q.Site + " now."
		if q.Template != "" {
			msg = q.Display() + " may launch " + q.Template + " (" + q.Size + ") at " + q.Site + " now."
		}
		if !approve {
			msg = "Declined."
		}
		http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
	}
}
