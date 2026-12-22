// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package access

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool/engine/hub/store"
)

// Any, as an approval's template or size, means every one.
const Any = "*"

// maxApprovals bounds one person's approvals at one site.
const maxApprovals = 500

// Approval lets a site user launch one template at one size (ADR-0037).
type Approval struct {
	Template string `json:"template"`
	Size     string `json:"size"`
}

// Everything is what site admins, and operators by default, may launch.
var Everything = []Approval{{Any, Any}}

var approvalName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// Allows reports whether list covers template at size.
func Allows(list []Approval, template, size string) bool {
	for _, a := range list {
		if (a.Template == Any || a.Template == template) && (a.Size == Any || a.Size == size) {
			return true
		}
	}
	return false
}

// normalize checks approvals, sorts them, and drops those another covers.
func normalize(list []Approval) ([]Approval, error) {
	if len(list) > maxApprovals {
		return nil, ValidationError{"That's too many approvals for one person; use \"every app\" or \"any size\"."}
	}
	out := []Approval{}
	for i, a := range list {
		if (a.Template != Any && !approvalName.MatchString(a.Template)) || (a.Size != Any && !approvalName.MatchString(a.Size)) {
			return nil, ValidationError{"Choose apps and sizes from the list."}
		}
		covered := slices.Contains(list[:i], a) || slices.ContainsFunc(list, func(b Approval) bool {
			return b != a && Allows([]Approval{b}, a.Template, a.Size)
		})
		if !covered {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b Approval) int {
		return strings.Compare(a.Template+"/"+a.Size, b.Template+"/"+b.Size)
	})
	return out, nil
}

// Summary says what a list approves, for people: "vscode (small, medium); steam (any size)".
func Summary(list []Approval) string {
	if len(list) == 0 {
		return "nothing yet"
	}
	var names []string
	sizes := map[string][]string{}
	for _, a := range list {
		if _, ok := sizes[a.Template]; !ok {
			names = append(names, a.Template)
		}
		sizes[a.Template] = append(sizes[a.Template], a.Size)
	}
	parts := make([]string, 0, len(names))
	for _, n := range names {
		label := n
		if n == Any {
			label = "every app"
		}
		s := strings.Join(sizes[n], ", ")
		if slices.Contains(sizes[n], Any) {
			s = "any size"
		}
		parts = append(parts, label+" ("+s+")")
	}
	return strings.Join(parts, "; ")
}

// Approved is what this person may launch at site: everything for its admins
// and for operators (unless removed there), else what its admins approved.
func (r Roles) Approved(site string) []Approval {
	switch {
	case r.Suspended:
		return nil
	case contains(r.AdminSites, site), contains(r.OperatorSites, site):
		return Everything
	case contains(r.UserSites, site):
		return r.Approvals[site]
	}
	return nil
}

// MayLaunch: this person may launch template at size at site.
func (r Roles) MayLaunch(site, template, size string) bool {
	return Allows(r.Approved(site), template, size)
}

// approvalsBy reads approvals into a map: by site for one person, or by
// person for one site.
func approvalsBy(ctx context.Context, q store.Querier, keyCol, whereCol, value string) (map[string][]Approval, error) {
	rows, err := q.Query(ctx, "SELECT "+keyCol+", template, size FROM engine.template_approvals WHERE "+whereCol+" = $1 ORDER BY template, size", value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Approval{}
	for rows.Next() {
		var k string
		var a Approval
		if err := rows.Scan(&k, &a.Template, &a.Size); err != nil {
			return nil, err
		}
		out[k] = append(out[k], a)
	}
	return out, rows.Err()
}

func addApprovals(ctx context.Context, tx pgx.Tx, site, sub, by string, at time.Time, list []Approval) (added bool, err error) {
	for _, a := range list {
		tag, err := tx.Exec(ctx, `INSERT INTO engine.template_approvals (site_name, sub, template, size, added_at, added_by)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, site, sub, a.Template, a.Size, at, by)
		if err != nil {
			return false, err
		}
		added = added || tag.RowsAffected() > 0
	}
	return added, nil
}

// errOnlyAdmins: approving is the site's decision, not the pool's.
func errOnlyAdmins(site string) error {
	return ValidationError{"Only a site admin of " + site + " can approve what people launch there."}
}

// SetApprovals replaces what a site user may launch at a site (its admins
// only), and stops the sessions they have there that it no longer covers.
func (s *Service) SetApprovals(ctx context.Context, actor string, actorRoles Roles, site, sub string, list []Approval) error {
	if !actorRoles.MayManageSite(site) {
		return ErrNotFound
	}
	if !actorRoles.IsAdmin(site) {
		return errOnlyAdmins(site)
	}
	list, err := normalize(list)
	if err != nil {
		return err
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := activeSite(ctx, tx, site); err != nil {
			return err
		}
		var one int
		err := tx.QueryRow(ctx, "SELECT 1 FROM engine.site_users WHERE site_name = $1 AND sub = $2 FOR UPDATE", site, sub).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.template_approvals WHERE site_name = $1 AND sub = $2", site, sub); err != nil {
			return err
		}
		if _, err := addApprovals(ctx, tx, site, sub, actor, s.now(), list); err != nil {
			return err
		}
		if err := s.settleRequests(ctx, tx, actor, site, sub); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "access.approve", site, false, map[string]any{"sub": sub, "approvals": Summary(list)})
	})
	if err != nil {
		return err
	}
	return s.stopUnapproved(ctx, actor, sub, site)
}

// settleRequests marks sub's pending requests at site approved once what
// they asked for is theirs.
func (s *Service) settleRequests(ctx context.Context, tx pgx.Tx, actor, site, sub string) error {
	r, err := roles(ctx, tx, sub)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, "SELECT id, template, size FROM engine.access_requests WHERE site_name = $1 AND sub = $2 AND state = 'pending'", site, sub)
	if err != nil {
		return err
	}
	type ask struct{ id, template, size string }
	asks, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ask, error) {
		var a ask
		return a, r.Scan(&a.id, &a.template, &a.size)
	})
	if err != nil {
		return err
	}
	for _, a := range asks {
		if a.template != "" && !r.MayLaunch(site, a.template, a.size) {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.access_requests SET state = 'approved', decided_at = $2, decided_by = $3, decision_note = 'granted directly'
			WHERE id = $1`, a.id, s.now(), actor); err != nil {
			return err
		}
	}
	return nil
}

// stopUnapproved ends sub's sessions at site that they may no longer launch.
func (s *Service) stopUnapproved(ctx context.Context, actor, sub, site string) error {
	if s.Sessions == nil {
		return nil
	}
	r, err := s.Roles(ctx, sub)
	if err != nil {
		return err
	}
	_, err = s.Sessions.StopUnapproved(ctx, actor, sub, site, "no longer approved for this at "+site,
		func(template, size string) bool { return r.MayLaunch(site, template, size) })
	return err
}
