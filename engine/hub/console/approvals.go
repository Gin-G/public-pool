// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/templates"
)

// What each person may launch (ADR-0037): a site's admins tick apps and
// sizes, and people ask for one app at one size.

// approvalGrid is the apps-by-sizes table of checkboxes on the Access tab.
type approvalGrid struct {
	Sizes []string
	Rows  []approvalRow
}

type approvalRow struct {
	Template, Title string
	Cells           []approvalCell
}

type approvalCell struct {
	Value string // "template/size"; "" when the site doesn't offer that size for it
	Size  string
	On    bool
}

// newApprovalGrid lays out what the site hosts, with list ticked. Anything
// in list the site no longer has is shown too, so that saving keeps it
// unless someone unticks it.
func newApprovalGrid(list []access.Approval, ts []templates.SiteTemplate, sizes []string) approvalGrid {
	g := approvalGrid{Sizes: slices.Clone(sizes)}
	type row struct {
		name, title string
		sizes       []string // nil: every size
	}
	rows := []row{{name: access.Any, title: "Every app, also ones added later"}}
	for _, t := range ts {
		if t.Size != nil && !slices.Contains(g.Sizes, t.Size.Name) {
			g.Sizes = append(g.Sizes, t.Size.Name)
		}
		if !slices.ContainsFunc(rows, func(r row) bool { return r.name == t.Name }) {
			rows = append(rows, row{t.Name, t.Title, t.Sizes})
		}
	}
	for _, a := range list {
		if a.Size != access.Any && !slices.Contains(g.Sizes, a.Size) {
			g.Sizes = append(g.Sizes, a.Size)
		}
		if !slices.ContainsFunc(rows, func(r row) bool { return r.name == a.Template }) {
			rows = append(rows, row{a.Template, a.Template + " (not hosted now)", []string{}})
		}
	}
	for _, r := range rows {
		out := approvalRow{Template: r.name, Title: r.title}
		for _, z := range append([]string{access.Any}, g.Sizes...) {
			c := approvalCell{Size: z, On: slices.Contains(list, access.Approval{Template: r.name, Size: z})}
			if c.On || z == access.Any || (r.name == access.Any && slices.Contains(sizes, z)) || slices.Contains(r.sizes, z) {
				c.Value = r.name + "/" + z
			}
			out.Cells = append(out.Cells, c)
		}
		g.Rows = append(g.Rows, out)
	}
	return g
}

// approvalsFrom reads the grid's ticked boxes. The access service checks
// the names.
func approvalsFrom(r *http.Request) []access.Approval {
	out := []access.Approval{}
	for _, v := range r.Form["approve"] {
		t, z, _ := strings.Cut(v, "/")
		out = append(out, access.Approval{Template: t, Size: z})
	}
	return out
}

// setApprovals replaces what one site user may launch.
func (c *Console) setApprovals(w http.ResponseWriter, r *http.Request, s *Session) {
	site := r.PathValue("name")
	to := back(r, "/sites/"+url.PathEscape(site)+"?tab=access")
	list := approvalsFrom(r)
	err := c.access.SetApprovals(r.Context(), s.Sub, s.Roles, site, r.FormValue("sub"), list)
	if c.accessError(w, r, "setApprovals", err, to) {
		return
	}
	http.Redirect(w, r, withFlash(to, "Saved. Any sessions they have here that this no longer covers are being stopped."), http.StatusSeeOther)
}

// askSite is a site on the Ask form, with what it offers.
type askSite struct {
	Site    string
	Options []askOption
}

type askOption struct {
	Template, Size, Label string
	Selected              bool
}

func (o askOption) Value(site string) string { return site + "/" + o.Template + "/" + o.Size }

// offered is every app and size that active sites offer now.
func (c *Console) offered(ctx context.Context) ([]askSite, error) {
	names, caps, err := c.activeCaps(ctx)
	if err != nil {
		return nil, err
	}
	var out []askSite
	for _, site := range names {
		ts, err := c.cfg.Templates.Launchable(ctx, site, caps[site])
		if err != nil {
			return nil, err
		}
		sizes, _, err := c.cfg.Templates.SiteSizes(ctx, site, caps[site])
		if err != nil {
			return nil, err
		}
		a := askSite{Site: site}
		for _, t := range ts {
			for _, z := range t.Sizes {
				label := t.Title + ", " + z
				of := sizes
				if t.Size != nil {
					of = []engineconfig.Flavor{*t.Size}
				}
				for _, f := range of {
					if f.Name == z {
						label += " (" + f.CPU + " CPU, " + f.Memory + ")"
					}
				}
				a.Options = append(a.Options, askOption{Template: t.Name, Size: z, Label: label})
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// askable is what s could ask for: what sites offer, less what they may
// launch already or have asked for. want ("site/template" or
// "site/template/size") is preselected.
func (c *Console) askable(ctx context.Context, s *Session, asked []access.Request, want string) ([]askSite, error) {
	all, err := c.offered(ctx)
	if err != nil {
		return nil, err
	}
	var out []askSite
	picked := false
	for _, a := range all {
		var left []askOption
		for _, o := range a.Options {
			if s.Roles.MayLaunch(a.Site, o.Template, o.Size) || slices.ContainsFunc(asked, func(q access.Request) bool {
				return q.State == "pending" && q.Site == a.Site && q.Template == o.Template && q.Size == o.Size
			}) {
				continue
			}
			if v := o.Value(a.Site); !picked && want != "" && (v == want || strings.HasPrefix(v, want+"/")) {
				o.Selected, picked = true, true
			}
			left = append(left, o)
		}
		if len(left) > 0 {
			out = append(out, askSite{Site: a.Site, Options: left})
		}
	}
	return out, nil
}

// requestAccess asks a site's admins for one app at one size.
func (c *Console) requestAccess(w http.ResponseWriter, r *http.Request, s *Session) {
	const to = "/my?tab=sites"
	all, err := c.offered(r.Context())
	if err != nil {
		c.internal(w, "requestAccess", err)
		return
	}
	for _, a := range all {
		for _, o := range a.Options {
			if o.Value(a.Site) != r.FormValue("want") {
				continue
			}
			_, err := c.access.RequestAccess(r.Context(), s.Sub, a.Site, o.Template, o.Size, r.FormValue("note"))
			if c.accessError(w, r, "requestAccess", err, to) {
				return
			}
			http.Redirect(w, r, withFlash(to, "Asked for "+o.Label+" at "+a.Site+". Its admins will decide."), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, withError(to, "Choose an app and a size a site offers now."), http.StatusSeeOther)
}
