// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
)

// Manage access (operators): one person's hub role and their role at each
// site, on one page. Every change goes through the access service, so its
// rules hold here too: a site admin's removal is a veto operators can't
// lift, the last admin of a site stays unless an operator removes them, and
// nobody changes their own operator role or suspends themselves (ADR-0017).

const personPath = "/people/access"

func personURL(sub string) string { return personPath + "?sub=" + url.QueryEscape(sub) }

// personData is the Manage access page.
type personData struct {
	Person access.Person
	Self   bool
	Sites  []personSite
}

// personSite is one site on the Manage access page.
type personSite struct {
	Site   enrollment.Site
	Role   string // access.RoleAdmin, access.RoleUser, or ""
	Denied bool   // a site admin removed them: only a site admin can add them back
}

func (c *Console) registerPersonAccess(mux *http.ServeMux) {
	mux.HandleFunc("GET "+personPath, c.signedIn(c.personPage))
	mux.HandleFunc("POST /people/site-role", c.fresh(c.operatorForm, c.setSiteRole))
}

func (c *Console) personPage(w http.ResponseWriter, r *http.Request, s *Session) {
	if !s.Operator {
		http.Redirect(w, r, "/my", http.StatusFound)
		return
	}
	ctx := r.Context()
	p, err := c.access.GetPerson(ctx, r.URL.Query().Get("sub"))
	if c.accessError(w, r, "personPage", err, peopleTab) {
		return
	}
	d := personData{Person: p, Self: p.Sub == s.Sub}
	sites, err := c.svc.ListSites(ctx, "")
	var denied []string
	if err == nil {
		denied, err = c.access.DeniedSites(ctx, p.Sub)
	}
	if err != nil {
		c.internal(w, "personPage", err)
		return
	}
	for _, site := range sites {
		d.Sites = append(d.Sites, personSite{Site: site, Role: p.SiteRole(site.Name), Denied: slices.Contains(denied, site.Name)})
	}
	c.render(w, http.StatusOK, "person", page{Session: s, Title: "Access for " + p.Display(), Flash: r.URL.Query().Get("flash"),
		Error: r.URL.Query().Get("error"), Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin, Data: d})
}

// setSiteRole sets one person's role at one site: "" (no access), user
// (may launch what the site's admins approve), or admin (may launch
// anything there and manage the site's access).
func (c *Console) setSiteRole(w http.ResponseWriter, r *http.Request, s *Session) {
	ctx := r.Context()
	sub, site, role := r.FormValue("sub"), r.FormValue("site"), r.FormValue("role")
	to := personURL(sub)
	if role != "" && role != access.RoleUser && role != access.RoleAdmin {
		http.Redirect(w, r, withError(to, "Choose no access, site user or site admin."), http.StatusSeeOther)
		return
	}
	p, err := c.access.GetPerson(ctx, sub)
	if c.accessError(w, r, "setSiteRole", err, peopleTab) {
		return
	}
	cur := p.SiteRole(site)
	if role == cur {
		http.Redirect(w, r, withFlash(to, "No change at "+site+"."), http.StatusSeeOther)
		return
	}
	var msg string
	switch {
	case role == "":
		err = c.access.Revoke(ctx, s.Sub, s.Roles, site, sub, access.RoleUser)
		msg = "Removed from " + site + "; any sessions they had there are being stopped."
	case role == access.RoleUser && cur == access.RoleAdmin:
		err = c.access.Revoke(ctx, s.Sub, s.Roles, site, sub, access.RoleAdmin)
		msg = "They're a site user at " + site + " now, no longer an admin. They may launch only what its admins approve."
	default:
		_, err = c.access.Grant(ctx, s.Sub, s.Roles, site, sub, role)
		msg = "They're a site user at " + site + " now. Its admins approve what they may launch."
		if role == access.RoleAdmin {
			msg = "They're a site admin at " + site + " now."
		}
	}
	if c.accessError(w, r, "setSiteRole", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, msg), http.StatusSeeOther)
}

// grantSites makes who a site user at each of sites (the Add form's site
// choices). It returns the sites done and the first refusal, if any.
func (c *Console) grantSites(r *http.Request, s *Session, who string, sites []string) (done []string, refusal string, err error) {
	for _, site := range sites {
		site = strings.TrimSpace(site)
		if site == "" || slices.Contains(done, site) {
			continue
		}
		_, gerr := c.access.Grant(r.Context(), s.Sub, s.Roles, site, who, access.RoleUser)
		var ve access.ValidationError
		switch {
		case gerr == nil:
			done = append(done, site)
		case errors.As(gerr, &ve):
			return done, site + ": " + ve.Msg, nil
		case errors.Is(gerr, access.ErrNotFound):
			return done, site + ": no such site, or it isn't active.", nil
		default:
			return done, "", gerr
		}
	}
	return done, "", nil
}
