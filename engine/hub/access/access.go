// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package access is who may do what on the hub (ADR-0017): hub roles
// (operator, member, suspended) and site roles (site admin, site user),
// managed by operators and site admins in the console.
//
//   - Operators manage people and hub roles, and may grant access at any site.
//   - A site's admins manage who may use their site. When a site admin removes
//     someone, operators can't add them back until a site admin does (the
//     site's veto).
//   - Site users launch only the templates, at the sizes, that the site's
//     admins approved them for (ADR-0037, approvals.go). Operators can make
//     someone a site user but can't approve for them.
//   - Site admins launch anything at their site. So may pool operators, at
//     every active site, unless that site's admin removed them (the veto
//     applies to them too).
//   - Suspending someone ends their console sessions and their running
//     sessions at once. Revoking site access ends their sessions there;
//     narrowing their approvals ends the ones no longer covered.
//
// Every change is audited. Access can be given to an email address before
// its owner has ever signed in; it is claimed at sign-in with a verified email.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool/engine/hub/store"
)

// Site roles.
const (
	RoleUser  = "user"
	RoleAdmin = "admin"
)

// PendingTTL is how long access given to an unknown email waits to be claimed.
const PendingTTL = 30 * 24 * time.Hour

// ValidationError is a refusal safe to show to the person who asked.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

var ErrNotFound = errors.New("not found")

// Stopper ends a person's live sessions (every site if site is "").
type Stopper interface {
	StopAll(ctx context.Context, actor, owner, site, reason string) (int, error)
	// StopUnapproved ends owner's sessions at site whose template and size
	// allowed refuses.
	StopUnapproved(ctx context.Context, actor, owner, site, reason string, allowed func(template, size string) bool) (int, error)
}

type Service struct {
	Store *store.Store
	// Sessions ends sessions when access goes away; nil skips that (tests).
	Sessions Stopper
	Now      func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Roles is everything one person may do, read fresh on each request.
type Roles struct {
	Operator   bool
	Member     bool
	Suspended  bool
	AdminSites []string // active sites this person is a site admin of
	UserSites  []string // active sites this person is a site user of (not counting admin)
	// OperatorSites: for operators, every active site whose admins haven't
	// removed them (launching there by default).
	OperatorSites []string
	// Approvals: what they were approved for as a site user, by site. Use
	// Approved or MayLaunch, which know about admins and operators.
	Approvals map[string][]Approval
}

// LaunchSites are the active sites this person has access to. What they may
// launch there is MayLaunch's to say.
func (r Roles) LaunchSites() []string {
	if r.Suspended {
		return []string{}
	}
	out := append([]string{}, r.AdminSites...)
	for _, list := range [][]string{r.UserSites, r.OperatorSites} {
		for _, s := range list {
			if !contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

func (r Roles) IsAdmin(site string) bool { return contains(r.AdminSites, site) }

// MayManageSite: operators and that site's admins.
func (r Roles) MayManageSite(site string) bool {
	return !r.Suspended && (r.Operator || r.IsAdmin(site))
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Roles reads one person's roles.
func (s *Service) Roles(ctx context.Context, sub string) (Roles, error) {
	return roles(ctx, s.Store.Pool, sub)
}

func roles(ctx context.Context, q store.Querier, sub string) (Roles, error) {
	var r Roles
	err := q.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1),
		EXISTS (SELECT 1 FROM engine.members WHERE sub = $1),
		EXISTS (SELECT 1 FROM engine.people WHERE sub = $1 AND suspended_at IS NOT NULL),
		coalesce((SELECT array_agg(c.site_name ORDER BY c.site_name) FROM engine.site_contacts c JOIN engine.sites t ON t.name = c.site_name
			WHERE c.sub = $1 AND t.state = 'active'), '{}'),
		coalesce((SELECT array_agg(u.site_name ORDER BY u.site_name) FROM engine.site_users u JOIN engine.sites t ON t.name = u.site_name
			WHERE u.sub = $1 AND t.state = 'active'
			  AND NOT EXISTS (SELECT 1 FROM engine.site_contacts c WHERE c.site_name = u.site_name AND c.sub = u.sub)), '{}'),
		coalesce((SELECT array_agg(t.name ORDER BY t.name) FROM engine.sites t
			WHERE t.state = 'active' AND EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)
			  AND NOT EXISTS (SELECT 1 FROM engine.site_denials d WHERE d.site_name = t.name AND d.sub = $1)), '{}')`, sub).
		Scan(&r.Operator, &r.Member, &r.Suspended, &r.AdminSites, &r.UserSites, &r.OperatorSites)
	if err != nil {
		return r, err
	}
	r.Approvals, err = approvalsBy(ctx, q, "site_name", "sub", sub)
	return r, err
}

// MayLaunchAt: has access to the site (admin, user or operator there, not
// suspended, site active). Launching also takes Roles.MayLaunch.
func (s *Service) MayLaunchAt(ctx context.Context, sub, site string) (bool, error) {
	r, err := s.Roles(ctx, sub)
	if err != nil {
		return false, err
	}
	return contains(r.LaunchSites(), site), nil
}

// --- people -----------------------------------------------------------------

// Person is one row of the operators' People page.
type Person struct {
	Sub, Email, Name string
	LastSeen         time.Time
	Operator         bool
	Member           bool
	Suspended        bool
	SuspendedAt      *time.Time
	AdminSites       []string
	UserSites        []string
}

// Display is the person's email, else name, else subject.
func (p Person) Display() string {
	switch {
	case p.Email != "":
		return p.Email
	case p.Name != "":
		return p.Name
	}
	return p.Sub
}

// Role is the person's highest role, for the People list: "operator" (hub
// operator), "admin" (a site admin somewhere), "member" (may sign in, and
// launch wherever they're a site user), or "" (signed in once, no access).
func (p Person) Role() string {
	switch {
	case p.Operator:
		return "operator"
	case len(p.AdminSites) > 0:
		return "admin"
	case p.Member || len(p.UserSites) > 0:
		return "member"
	}
	return ""
}

// SiteRole is the person's role at one site: RoleAdmin, RoleUser, or "".
func (p Person) SiteRole(site string) string {
	switch {
	case contains(p.AdminSites, site):
		return RoleAdmin
	case contains(p.UserSites, site):
		return RoleUser
	}
	return ""
}

// DeniedSites are the sites whose admins removed this person: only a site
// admin there can add them back (ADR-0017).
func (s *Service) DeniedSites(ctx context.Context, sub string) ([]string, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT site_name FROM engine.site_denials WHERE sub = $1 ORDER BY site_name", sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// HasAccess: any reason to be let in besides having signed in once.
func (p Person) HasAccess() bool {
	return p.Operator || p.Member || len(p.AdminSites) > 0 || len(p.UserSites) > 0
}

// ListPeople returns everyone who has signed in, operators first, then by email.
func (s *Service) ListPeople(ctx context.Context) ([]Person, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT p.sub, p.email, p.name, p.last_seen,
		EXISTS (SELECT 1 FROM engine.operators o WHERE o.sub = p.sub) AS op,
		EXISTS (SELECT 1 FROM engine.members m WHERE m.sub = p.sub),
		p.suspended_at,
		coalesce((SELECT array_agg(c.site_name ORDER BY c.site_name) FROM engine.site_contacts c WHERE c.sub = p.sub), '{}'),
		coalesce((SELECT array_agg(u.site_name ORDER BY u.site_name) FROM engine.site_users u WHERE u.sub = p.sub
			AND NOT EXISTS (SELECT 1 FROM engine.site_contacts c WHERE c.site_name = u.site_name AND c.sub = u.sub)), '{}')
		FROM engine.people p ORDER BY op DESC, lower(coalesce(nullif(p.email, ''), p.name, p.sub))`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Person, error) {
		var p Person
		err := r.Scan(&p.Sub, &p.Email, &p.Name, &p.LastSeen, &p.Operator, &p.Member, &p.SuspendedAt, &p.AdminSites, &p.UserSites)
		p.Suspended = p.SuspendedAt != nil
		return p, err
	})
}

// GetPerson returns one person.
func (s *Service) GetPerson(ctx context.Context, sub string) (Person, error) {
	all, err := s.ListPeople(ctx)
	if err != nil {
		return Person{}, err
	}
	for _, p := range all {
		if p.Sub == sub {
			return p, nil
		}
	}
	return Person{}, ErrNotFound
}

// resolve finds a person by subject, or by email (verified at sign-in).
// Returns "" (and no error) for an email nobody has signed in with yet.
func resolve(ctx context.Context, q store.Querier, who string) (sub string, email string, err error) {
	who = strings.TrimSpace(who)
	if who == "" {
		return "", "", ValidationError{"Enter an email address or an OIDC subject."}
	}
	err = q.QueryRow(ctx, "SELECT sub FROM engine.people WHERE sub = $1", who).Scan(&sub)
	if err == nil {
		return sub, "", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	if !strings.Contains(who, "@") || len(who) > 320 || strings.ContainsAny(who, " \t\r\n<>") {
		return "", "", ValidationError{"No one has signed in with that subject. Use their email address instead, or ask them to sign in once."}
	}
	rows, err := q.Query(ctx, "SELECT sub FROM engine.people WHERE email_verified AND lower(email) = lower($1)", who)
	if err != nil {
		return "", "", err
	}
	subs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", "", err
	}
	switch len(subs) {
	case 0:
		return "", who, nil
	case 1:
		return subs[0], "", nil
	}
	return "", "", ValidationError{"More than one account has signed in with that email. Use the OIDC subject instead (shown on the People page)."}
}

// AddResult says what adding someone did.
type AddResult struct {
	Sub     string // set when the person has signed in before
	Email   string // set when access waits for this email's first sign-in
	Already bool   // they already had it
}

// Pending: access waits for the email's owner to sign in.
func (a AddResult) Pending() bool { return a.Sub == "" }

// AddMember lets someone sign in to the hub (operators).
func (s *Service) AddMember(ctx context.Context, actor, who string) (AddResult, error) {
	var res AddResult
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		sub, email, err := resolve(ctx, tx, who)
		if err != nil {
			return err
		}
		res.Sub, res.Email = sub, email
		if sub == "" {
			return s.addPending(ctx, tx, actor, email, "", "member", nil)
		}
		tag, err := tx.Exec(ctx, "INSERT INTO engine.members (sub, added_at, added_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", sub, s.now(), actor)
		if err != nil {
			return err
		}
		res.Already = tag.RowsAffected() == 0
		if res.Already {
			return nil
		}
		return store.Audit(ctx, tx, actor, "people.member-add", "", false, map[string]any{"sub": sub})
	})
	return res, err
}

// addPending keeps access for an email's first sign-in. approvals replaces
// what was waiting; nil leaves it.
func (s *Service) addPending(ctx context.Context, tx pgx.Tx, actor, email, site, role string, approvals []Approval) error {
	var siteArg any
	if site != "" {
		siteArg = site
	}
	now := s.now()
	var set any // NULL: leave as is
	if approvals != nil {
		b, err := json.Marshal(approvals)
		if err != nil {
			return err
		}
		set = string(b)
	}
	// Refresh the expiry if it's already there.
	tag, err := tx.Exec(ctx, `UPDATE engine.pending_access SET expires_at = $4, added_by = $5, added_at = $6, approvals = coalesce($7::jsonb, approvals)
		WHERE lower(email) = lower($1) AND coalesce(site_name, '') = $2 AND role = $3`, email, site, role, now.Add(PendingTTL), actor, now, set)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO engine.pending_access (email, site_name, role, added_at, added_by, expires_at, approvals)
			VALUES ($1, $2, $3, $4, $5, $6, coalesce($7::jsonb, '[]'))`, email, siteArg, role, now, actor, now.Add(PendingTTL), set); err != nil {
			return err
		}
	}
	return store.Audit(ctx, tx, actor, "access.pending-add", site, false, map[string]any{"email": email, "role": role, "approvals": Summary(approvals)})
}

// SetOperator promotes or demotes. The last operator can't be demoted.
func (s *Service) SetOperator(ctx context.Context, actor, sub string, on bool) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE engine.operators IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var suspended *time.Time
		if err := tx.QueryRow(ctx, "SELECT suspended_at FROM engine.people WHERE sub = $1", sub).Scan(&suspended); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if on {
			if suspended != nil {
				return ValidationError{"Restore this person before making them an operator."}
			}
			tag, err := tx.Exec(ctx, "INSERT INTO engine.operators (sub, added_by) VALUES ($1, $2) ON CONFLICT DO NOTHING", sub, actor)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			return store.Audit(ctx, tx, actor, "people.operator-add", "", true, map[string]any{"sub": sub})
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.operators").Scan(&n); err != nil {
			return err
		}
		var is bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)", sub).Scan(&is); err != nil || !is {
			return err
		}
		if n <= 1 {
			return ValidationError{"This is the only pool operator. Make someone else an operator first."}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.operators WHERE sub = $1", sub); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "people.operator-remove", "", true, map[string]any{"sub": sub})
	})
}

// Suspend shuts someone out: no sign-in, console sessions end, and their
// running sessions are stopped. Operators must be demoted first, and nobody
// can suspend themselves.
func (s *Service) Suspend(ctx context.Context, actor, sub string) error {
	if actor == sub {
		return ValidationError{"You can't suspend yourself."}
	}
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var op bool
		var suspended *time.Time
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1), suspended_at FROM engine.people WHERE sub = $1`, sub).Scan(&op, &suspended)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if op {
			return ValidationError{"Remove this person's operator role first."}
		}
		if suspended != nil {
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE engine.people SET suspended_at = $2, suspended_by = $3 WHERE sub = $1", sub, s.now(), actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.web_sessions WHERE sub = $1", sub); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE engine.access_requests SET state = 'declined', decided_at = $2, decided_by = $3, decision_note = 'suspended' WHERE sub = $1 AND state = 'pending'", sub, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "people.suspend", "", true, map[string]any{"sub": sub})
	})
	if err != nil {
		return err
	}
	return s.stop(ctx, actor, sub, "", "suspended from the pool")
}

// Restore lifts a suspension. Their roles were kept.
func (s *Service) Restore(ctx context.Context, actor, sub string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE engine.people SET suspended_at = NULL, suspended_by = NULL WHERE sub = $1 AND suspended_at IS NOT NULL", sub)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return store.Audit(ctx, tx, actor, "people.restore", "", true, map[string]any{"sub": sub})
	})
}

// RemoveAccess takes away every role (member, site admin, site user) and stops
// their sessions. Under signIn=invited they can no longer sign in. Their
// record stays, for the audit log. Operators must be demoted first.
func (s *Service) RemoveAccess(ctx context.Context, actor, sub string) error {
	if actor == sub {
		return ValidationError{"You can't remove your own access."}
	}
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var op bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)", sub).Scan(&op); err != nil {
			return err
		}
		if op {
			return ValidationError{"Remove this person's operator role first."}
		}
		for _, q := range []string{
			"DELETE FROM engine.members WHERE sub = $1",
			"DELETE FROM engine.site_users WHERE sub = $1",
			"DELETE FROM engine.site_contacts WHERE sub = $1",
			"DELETE FROM engine.web_sessions WHERE sub = $1",
		} {
			if _, err := tx.Exec(ctx, q, sub); err != nil {
				return err
			}
		}
		return store.Audit(ctx, tx, actor, "people.remove-access", "", true, map[string]any{"sub": sub})
	})
	if err != nil {
		return err
	}
	return s.stop(ctx, actor, sub, "", "access to the pool removed")
}

func (s *Service) stop(ctx context.Context, actor, sub, site, reason string) error {
	if s.Sessions == nil {
		return nil
	}
	_, err := s.Sessions.StopAll(ctx, actor, sub, site, reason)
	return err
}

// Pending is access waiting for an email's first sign-in.
type Pending struct {
	ID, Email, Site, Role, AddedBy string
	AddedAt, ExpiresAt             time.Time
	Approvals                      []Approval
}

// ListPending returns unexpired pending access (one site, or all if site is "").
func (s *Service) ListPending(ctx context.Context, site string) ([]Pending, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT id, email, coalesce(site_name, ''), role,
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = added_by), added_by),
		added_at, expires_at, approvals FROM engine.pending_access
		WHERE expires_at > $1 AND ($2 = '' OR site_name = $2) ORDER BY added_at`, s.now(), site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Pending, error) {
		var p Pending
		return p, r.Scan(&p.ID, &p.Email, &p.Site, &p.Role, &p.AddedBy, &p.AddedAt, &p.ExpiresAt, &p.Approvals)
	})
}

// CancelPending withdraws pending access. Site-level entries may also be
// withdrawn by that site's admins.
func (s *Service) CancelPending(ctx context.Context, actor string, roles Roles, id string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var site string
		var email string
		err := tx.QueryRow(ctx, "SELECT coalesce(site_name, ''), email FROM engine.pending_access WHERE id = $1", id).Scan(&site, &email)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !(roles.Operator || (site != "" && roles.IsAdmin(site))) || roles.Suspended {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.pending_access WHERE id = $1", id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "access.pending-cancel", site, false, map[string]any{"email": email})
	})
}

// Claim turns access given to a verified email into roles. Called at sign-in.
func (s *Service) Claim(ctx context.Context, sub, email string, verified bool) error {
	if !verified || email == "" {
		return nil
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM engine.pending_access WHERE lower(email) = lower($1) AND expires_at > $2
			RETURNING coalesce(site_name, ''), role, added_by, approvals`, email, s.now())
		if err != nil {
			return err
		}
		type grant struct {
			site, role, by string
			approvals      []Approval
		}
		gs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (grant, error) {
			var g grant
			return g, r.Scan(&g.site, &g.role, &g.by, &g.approvals)
		})
		if err != nil {
			return err
		}
		now := s.now()
		for _, g := range gs {
			var q string
			switch g.role {
			case "member":
				_, err = tx.Exec(ctx, "INSERT INTO engine.members (sub, added_at, added_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", sub, now, g.by)
			case RoleUser:
				q = "INSERT INTO engine.site_users (site_name, sub, added_at, added_by) SELECT $1, $2, $3, $4 WHERE EXISTS (SELECT 1 FROM engine.sites WHERE name = $1 AND state = 'active') ON CONFLICT DO NOTHING"
			case RoleAdmin:
				q = "INSERT INTO engine.site_contacts (site_name, sub, added_at, added_by) SELECT $1, $2, $3, $4 WHERE EXISTS (SELECT 1 FROM engine.sites WHERE name = $1 AND state = 'active') ON CONFLICT DO NOTHING"
			}
			if q != "" {
				var n int64
				if n, err = rowsAffected(tx.Exec(ctx, q, g.site, sub, now, g.by)); err == nil && n > 0 && g.role == RoleUser {
					_, err = addApprovals(ctx, tx, g.site, sub, g.by, now, g.approvals)
				}
			}
			if err != nil {
				return err
			}
			if err := store.Audit(ctx, tx, sub, "access.claim", g.site, false, map[string]any{"email": email, "role": g.role}); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- site access --------------------------------------------------------------

// SiteMember is one person with a role at a site.
type SiteMember struct {
	Sub, Email, Name, Role, AddedBy string
	AddedAt                         time.Time
	Suspended                       bool
	Approvals                       []Approval // site users: what they may launch
}

func (m SiteMember) Display() string {
	return Person{Sub: m.Sub, Email: m.Email, Name: m.Name}.Display()
}

// SiteMembers lists a site's admins, then pool operators who launch there by
// default (role "operator", no grant of their own), then its users.
func (s *Service) SiteMembers(ctx context.Context, site string) ([]SiteMember, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT x.sub, coalesce(p.email, ''), coalesce(p.name, ''), x.role,
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = x.added_by), x.added_by),
		x.added_at, p.suspended_at IS NOT NULL
		FROM (SELECT sub, 'admin' AS role, added_by, added_at FROM engine.site_contacts WHERE site_name = $1
		      UNION ALL
		      SELECT u.sub, 'user', u.added_by, u.added_at FROM engine.site_users u WHERE u.site_name = $1
		        AND NOT EXISTS (SELECT 1 FROM engine.site_contacts c WHERE c.site_name = u.site_name AND c.sub = u.sub)
		      UNION ALL
		      SELECT o.sub, 'operator', o.added_by, o.added_at FROM engine.operators o
		      WHERE NOT EXISTS (SELECT 1 FROM engine.site_contacts c WHERE c.site_name = $1 AND c.sub = o.sub)
		        AND NOT EXISTS (SELECT 1 FROM engine.site_users u WHERE u.site_name = $1 AND u.sub = o.sub)
		        AND NOT EXISTS (SELECT 1 FROM engine.site_denials d WHERE d.site_name = $1 AND d.sub = o.sub)) x
		LEFT JOIN engine.people p ON p.sub = x.sub
		ORDER BY x.role, lower(coalesce(nullif(p.email, ''), x.sub))`, site)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SiteMember, error) {
		var m SiteMember
		return m, r.Scan(&m.Sub, &m.Email, &m.Name, &m.Role, &m.AddedBy, &m.AddedAt, &m.Suspended)
	})
	if err != nil {
		return nil, err
	}
	by, err := approvalsBy(ctx, s.Store.Pool, "sub", "site_name", site)
	for i := range out {
		if out[i].Role == RoleUser {
			out[i].Approvals = by[out[i].Sub]
		}
	}
	return out, err
}

// Denial is someone a site admin removed (operators can't add them back).
type Denial struct {
	Sub, Display, DeniedBy string
	DeniedAt               time.Time
}

func (s *Service) SiteDenials(ctx context.Context, site string) ([]Denial, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT d.sub, coalesce(nullif(p.email, ''), nullif(p.name, ''), d.sub),
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = d.denied_by), d.denied_by), d.denied_at
		FROM engine.site_denials d LEFT JOIN engine.people p ON p.sub = d.sub WHERE d.site_name = $1 ORDER BY d.denied_at DESC`, site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Denial, error) {
		var d Denial
		return d, r.Scan(&d.Sub, &d.Display, &d.DeniedBy, &d.DeniedAt)
	})
}

// activeSite checks the site exists and is active.
func activeSite(ctx context.Context, q store.Querier, site string) error {
	var state string
	err := q.QueryRow(ctx, "SELECT state FROM engine.sites WHERE name = $1", site).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if state != "active" {
		return ValidationError{fmt.Sprintf("Site %s is %s; access can't be changed.", site, state)}
	}
	return nil
}

// Grant gives someone a role at a site. actorRoles must allow managing the
// site. An operator who isn't a site admin there can't re-add someone a site
// admin removed; a site admin adding them lifts that.
//
// approvals adds to what they may launch as a site user (ADR-0037); only the
// site's admins may give any. Without, a new site user may only ask.
func (s *Service) Grant(ctx context.Context, actor string, actorRoles Roles, site, who, role string, approvals ...Approval) (AddResult, error) {
	var res AddResult
	if role != RoleUser && role != RoleAdmin {
		return res, ValidationError{"Role must be site user or site admin."}
	}
	if !actorRoles.MayManageSite(site) {
		return res, ErrNotFound
	}
	asAdmin := actorRoles.IsAdmin(site)
	if role == RoleAdmin {
		approvals = nil // admins launch anything
	}
	if len(approvals) > 0 && !asAdmin {
		return res, errOnlyAdmins(site)
	}
	approvals, err := normalize(approvals)
	if err != nil {
		return res, err
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := activeSite(ctx, tx, site); err != nil {
			return err
		}
		sub, email, err := resolve(ctx, tx, who)
		if err != nil {
			return err
		}
		res.Sub, res.Email = sub, email
		if sub == "" {
			return s.addPending(ctx, tx, actor, email, site, role, pendingApprovals(asAdmin, approvals))
		}
		var denied, suspended bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM engine.site_denials WHERE site_name = $1 AND sub = $2),
			EXISTS (SELECT 1 FROM engine.people WHERE sub = $2 AND suspended_at IS NOT NULL)`, site, sub).Scan(&denied, &suspended); err != nil {
			return err
		}
		if suspended {
			return ValidationError{"That person is suspended from the pool."}
		}
		if denied && !asAdmin {
			return ValidationError{fmt.Sprintf("A site admin of %s removed this person from the site. Only a site admin of %s can add them back.", site, site)}
		}
		if denied {
			if _, err := tx.Exec(ctx, "DELETE FROM engine.site_denials WHERE site_name = $1 AND sub = $2", site, sub); err != nil {
				return err
			}
		}
		now := s.now()
		var tag interface{ RowsAffected() int64 }
		if role == RoleAdmin {
			tag, err = tx.Exec(ctx, "INSERT INTO engine.site_contacts (site_name, sub, added_at, added_by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", site, sub, now, actor)
		} else {
			tag, err = tx.Exec(ctx, "INSERT INTO engine.site_users (site_name, sub, added_at, added_by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", site, sub, now, actor)
		}
		if err != nil {
			return err
		}
		added, err := addApprovals(ctx, tx, site, sub, actor, now, approvals)
		if err != nil {
			return err
		}
		res.Already = tag.RowsAffected() == 0 && !added
		if err := s.settleRequests(ctx, tx, actor, site, sub); err != nil {
			return err
		}
		if res.Already {
			return nil
		}
		detail := map[string]any{"sub": sub, "role": role}
		if role == RoleUser {
			detail["approvals"] = Summary(approvals)
		}
		return store.Audit(ctx, tx, actor, "access.grant", site, false, detail)
	})
	return res, err
}

// Revoke takes a role at a site away: RoleAdmin makes a site admin a plain
// site user (with the approvals they had as one, if any); RoleUser removes
// them from the site. A site admin removing someone records a denial (the
// veto). The last site admin can only be removed by an operator. Sessions
// they have there and may no longer launch are stopped.
func (s *Service) Revoke(ctx context.Context, actor string, actorRoles Roles, site, sub, role string) error {
	if role != RoleUser && role != RoleAdmin {
		return ValidationError{"Role must be site user or site admin."}
	}
	if !actorRoles.MayManageSite(site) {
		return ErrNotFound
	}
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if role == RoleAdmin {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_contacts WHERE site_name = $1", site).Scan(&n); err != nil {
				return err
			}
			if n <= 1 && !actorRoles.Operator {
				return ValidationError{"You're removing the site's last admin. Add another admin first, or ask a pool operator."}
			}
			// Removing the admin role keeps them as a site user ("remove" does both).
			tag, err := tx.Exec(ctx, "DELETE FROM engine.site_contacts WHERE site_name = $1 AND sub = $2", site, sub)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
			if _, err := tx.Exec(ctx, "INSERT INTO engine.site_users (site_name, sub, added_at, added_by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING", site, sub, s.now(), actor); err != nil {
				return err
			}
		} else {
			// Removing a site user also removes admin (an admin is a user too).
			a, err := tx.Exec(ctx, "DELETE FROM engine.site_users WHERE site_name = $1 AND sub = $2", site, sub)
			if err != nil {
				return err
			}
			b, err := tx.Exec(ctx, "DELETE FROM engine.site_contacts WHERE site_name = $1 AND sub = $2", site, sub)
			if err != nil {
				return err
			}
			if a.RowsAffected()+b.RowsAffected() == 0 {
				// A pool operator launches here by default, with no row to
				// delete: a site admin removing them records only the veto.
				var op bool
				if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)", sub).Scan(&op); err != nil {
					return err
				}
				if !op || !actorRoles.IsAdmin(site) || actor == sub {
					return ErrNotFound
				}
			}
			if b.RowsAffected() > 0 {
				var n int
				if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_contacts WHERE site_name = $1", site).Scan(&n); err != nil {
					return err
				}
				if n == 0 && !actorRoles.Operator {
					return ValidationError{"You're removing the site's last admin. Add another admin first, or ask a pool operator."}
				}
			}
			if actorRoles.IsAdmin(site) && actor != sub {
				if _, err := tx.Exec(ctx, `INSERT INTO engine.site_denials (site_name, sub, denied_at, denied_by) VALUES ($1, $2, $3, $4)
					ON CONFLICT (site_name, sub) DO UPDATE SET denied_at = $3, denied_by = $4`, site, sub, s.now(), actor); err != nil {
					return err
				}
			}
		}
		return store.Audit(ctx, tx, actor, "access.revoke", site, false, map[string]any{"sub": sub, "role": role})
	})
	if err != nil {
		return err
	}
	return s.stopUnapproved(ctx, actor, sub, site)
}

// pendingApprovals: an admin's choice replaces what waits for that email; an
// operator's (who can't approve) leaves it.
func pendingApprovals(asAdmin bool, list []Approval) []Approval {
	if !asAdmin {
		return nil
	}
	return list
}

func rowsAffected(tag interface{ RowsAffected() int64 }, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// --- access requests ------------------------------------------------------------

// Request is someone asking to launch a template at a size at a site.
// Requests from before ADR-0037 name neither.
type Request struct {
	ID, Site, Sub, Email, Name, Note, State, DecidedBy, DecisionNote string
	Template, Size                                                   string
	RequestedAt                                                      time.Time
	DecidedAt                                                        *time.Time
}

func (r Request) Display() string {
	return Person{Sub: r.Sub, Email: r.Email, Name: r.Name}.Display()
}

// RequestAccess asks a site's admins for one template at one size. The
// caller checks the site offers it.
func (s *Service) RequestAccess(ctx context.Context, sub, site, template, size, note string) (Request, error) {
	if !approvalName.MatchString(template) || !approvalName.MatchString(size) {
		return Request{}, ValidationError{"Choose an app and a size."}
	}
	note = strings.TrimSpace(note)
	if len(note) > 500 {
		return Request{}, ValidationError{"Keep the note under 500 characters."}
	}
	var id string
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := activeSite(ctx, tx, site); err != nil {
			if errors.Is(err, ErrNotFound) {
				return ValidationError{"There's no site by that name."}
			}
			return err
		}
		r, err := roles(ctx, tx, sub)
		if err != nil {
			return err
		}
		if r.Suspended {
			return ValidationError{"Your account is suspended."}
		}
		if r.MayLaunch(site, template, size) {
			return ValidationError{"You may already launch that at " + site + "."}
		}
		err = tx.QueryRow(ctx, `INSERT INTO engine.access_requests (site_name, sub, template, size, note, state, requested_at)
			VALUES ($1, $2, $3, $4, $5, 'pending', $6) ON CONFLICT (site_name, sub, template, size) WHERE state = 'pending' DO NOTHING RETURNING id`, site, sub, template, size, note, s.now()).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ValidationError{"You've already asked for that at " + site + "; a site admin will decide."}
		}
		if err != nil {
			return err
		}
		return store.Audit(ctx, tx, sub, "access.request", site, false, map[string]any{"request": id, "template": template, "size": size})
	})
	if err != nil {
		return Request{}, err
	}
	return s.GetRequest(ctx, id)
}

const requestCols = `r.id, r.site_name, r.sub, coalesce(p.email, ''), coalesce(p.name, ''), r.note, r.state,
	coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = r.decided_by), r.decided_by, ''),
	r.decision_note, r.requested_at, r.decided_at, r.template, r.size`

func scanRequest(r pgx.Row) (Request, error) {
	var q Request
	err := r.Scan(&q.ID, &q.Site, &q.Sub, &q.Email, &q.Name, &q.Note, &q.State, &q.DecidedBy, &q.DecisionNote, &q.RequestedAt, &q.DecidedAt, &q.Template, &q.Size)
	return q, err
}

func (s *Service) GetRequest(ctx context.Context, id string) (Request, error) {
	q, err := scanRequest(s.Store.Pool.QueryRow(ctx, "SELECT "+requestCols+" FROM engine.access_requests r LEFT JOIN engine.people p ON p.sub = r.sub WHERE r.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
		return q, ErrNotFound
	}
	return q, err
}

// RequestFilter selects access requests.
type RequestFilter struct {
	Site    string   // one site
	Sites   []string // any of these sites (a site admin's)
	Sub     string   // one person's own
	Pending bool
	Limit   int
}

func (s *Service) ListRequests(ctx context.Context, f RequestFilter) ([]Request, error) {
	if f.Limit == 0 {
		f.Limit = 100
	}
	if f.Sites == nil {
		f.Sites = []string{}
	}
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+requestCols+` FROM engine.access_requests r LEFT JOIN engine.people p ON p.sub = r.sub
		WHERE ($1 = '' OR r.site_name = $1) AND (cardinality($2::text[]) = 0 OR r.site_name = ANY($2))
		  AND ($3 = '' OR r.sub = $3) AND (NOT $4 OR r.state = 'pending')
		ORDER BY r.requested_at DESC LIMIT $5`, f.Site, f.Sites, f.Sub, f.Pending, f.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Request, error) { return scanRequest(r) })
}

// DecideRequest approves or declines a pending request. Approving gives
// exactly what was asked, so only the site's admins can; operators may
// decline.
func (s *Service) DecideRequest(ctx context.Context, actor string, actorRoles Roles, id string, approve bool, note string) (Request, error) {
	q, err := s.GetRequest(ctx, id)
	if err != nil {
		return q, err
	}
	if !actorRoles.MayManageSite(q.Site) {
		return q, ErrNotFound
	}
	if q.State != "pending" {
		return q, ValidationError{"That request was already decided."}
	}
	if approve {
		var want []Approval
		if q.Template != "" {
			want = []Approval{{q.Template, q.Size}}
		}
		if _, err := s.Grant(ctx, actor, actorRoles, q.Site, q.Sub, RoleUser, want...); err != nil {
			return q, err
		}
		// Grant marked it approved ("granted directly"); record the note.
		_, err = s.Store.Pool.Exec(ctx, "UPDATE engine.access_requests SET decision_note = $2 WHERE id = $1", id, strings.TrimSpace(note))
		if err != nil {
			return q, err
		}
		return s.GetRequest(ctx, id)
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE engine.access_requests SET state = 'declined', decided_at = $2, decided_by = $3, decision_note = $4
			WHERE id = $1 AND state = 'pending'`, id, s.now(), actor, strings.TrimSpace(note))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ValidationError{"That request was already decided."}
		}
		return store.Audit(ctx, tx, actor, "access.request-decline", q.Site, false, map[string]any{"request": id, "sub": q.Sub})
	})
	if err != nil {
		return q, err
	}
	return s.GetRequest(ctx, id)
}

func isBadUUID(err error) bool {
	return err != nil && strings.Contains(err.Error(), "invalid input syntax for type uuid")
}
