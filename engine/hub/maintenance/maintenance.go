// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package maintenance: a site's lifecycle after it joins (ADR-0024).
//
//   - A maintenance window is a message for people, from a start time (now,
//     or later) until an end time (or until someone ends it). It is shown in
//     the hub from the moment it's scheduled.
//   - Its action applies at the start: notice (nothing more), cordon (no new
//     sessions at the site; running ones keep going), or drain (cordon, and
//     the site's running sessions get signed stop orders). Ending the window
//     uncordons the site.
//   - Remove takes a site out of the pool: state 'left', its agent can no
//     longer authenticate, and joining again takes a new invitation and
//     approval. It needs the site drained first, unless forced.
//   - Delete (operators only, after remove) drops everything the hub keeps
//     for the site except the audit log, and frees the name.
//
// Pool operators may do all of this for any site, and post pool-wide
// notices. A site's admins may do it for their own site, except deleting it
// and ending a window an operator set.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// Actions a window takes at its start.
const (
	ActionNotice = "notice"
	ActionCordon = "cordon"
	ActionDrain  = "drain"
)

// MaxMessage is the longest message a window may carry, in characters.
const MaxMessage = 500

// MaxAhead is how far ahead a window may be scheduled.
const MaxAhead = 366 * 24 * time.Hour

// ReasonCode is the reason drained sessions show.
const ReasonCode = "Maintenance"

// ValidationError is a refusal to show the person as is.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

// ErrNotFound: no such window or site (or not one this person manages).
var ErrNotFound = errors.New("not found")

type Service struct {
	Store  *store.Store
	Orders *workorders.Service
	Now    func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Window is one maintenance window.
type Window struct {
	ID         int64
	Site       string // "" for the whole pool
	Message    string
	Action     string
	StartsAt   time.Time
	EndsAt     *time.Time
	CreatedBy  string // email, else name, else subject
	ByOperator bool
	CreatedAt  time.Time
	StartedAt  *time.Time
	EndedAt    *time.Time
	EndedBy    string
}

// Ended: someone ended it, or its end time has passed.
func (w Window) Ended(now time.Time) bool {
	return w.EndedAt != nil || (w.EndsAt != nil && !now.Before(*w.EndsAt))
}

// InForce: started and not ended.
func (w Window) InForce(now time.Time) bool { return !now.Before(w.StartsAt) && !w.Ended(now) }

// Upcoming: scheduled, not started yet.
func (w Window) Upcoming(now time.Time) bool { return now.Before(w.StartsAt) && !w.Ended(now) }

// Cordons: the window stops new sessions while it's in force.
func (w Window) Cordons() bool { return w.Action == ActionCordon || w.Action == ActionDrain }

// NewWindow is what a person schedules.
type NewWindow struct {
	Site     string // "" for the whole pool (operators, notices only)
	Message  string
	Action   string
	StartsAt time.Time  // zero: now
	EndsAt   *time.Time // nil: until someone ends it
}

// Schedule records a window. It shows in the hub at once; its action
// applies at StartsAt (a window starting now applies on the next Tick, and
// cordons at once: launches check the window themselves).
func (s *Service) Schedule(ctx context.Context, actor string, roles access.Roles, in NewWindow) (Window, error) {
	now := s.now()
	in.Message = strings.TrimSpace(in.Message)
	switch {
	case roles.Suspended:
		return Window{}, ErrNotFound
	case in.Message == "":
		return Window{}, ValidationError{"Write a message for people to see."}
	case utf8.RuneCountInString(in.Message) > MaxMessage:
		return Window{}, ValidationError{fmt.Sprintf("Keep the message under %d characters.", MaxMessage)}
	}
	switch in.Action {
	case ActionNotice, ActionCordon, ActionDrain:
	default:
		return Window{}, ValidationError{"Choose what happens: a notice only, cordon, or drain."}
	}
	if in.Site == "" {
		if !roles.Operator {
			return Window{}, ErrNotFound
		}
		if in.Action != ActionNotice {
			return Window{}, ValidationError{"A pool-wide window is a notice only; cordon or drain sites one at a time."}
		}
	} else if !roles.MayManageSite(in.Site) {
		return Window{}, ErrNotFound
	}
	if in.StartsAt.IsZero() || in.StartsAt.Before(now) {
		if !in.StartsAt.IsZero() && now.Sub(in.StartsAt) > 5*time.Minute {
			return Window{}, ValidationError{"That start time has passed. Leave it empty (or 0 minutes) to start now."}
		}
		in.StartsAt = now
	}
	if in.StartsAt.Sub(now) > MaxAhead {
		return Window{}, ValidationError{"Schedule it within a year."}
	}
	if in.EndsAt != nil && !in.EndsAt.After(in.StartsAt) {
		return Window{}, ValidationError{"The end has to come after the start."}
	}
	var site any
	if in.Site != "" {
		site = in.Site
	}
	var id int64
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if in.Site != "" {
			var state string
			err := tx.QueryRow(ctx, "SELECT state FROM engine.sites WHERE name = $1", in.Site).Scan(&state)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if state != "active" {
				return ValidationError{"The site isn't active."}
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.maintenance_windows
			(site_name, message, action, starts_at, ends_at, created_by, by_operator, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			site, in.Message, in.Action, in.StartsAt, in.EndsAt, actor, roles.Operator, now).Scan(&id); err != nil {
			return err
		}
		d := map[string]any{"window": id, "action": in.Action, "startsAt": in.StartsAt, "message": in.Message}
		if in.EndsAt != nil {
			d["endsAt"] = *in.EndsAt
		}
		return store.Audit(ctx, tx, actor, "maintenance.schedule", in.Site, in.Action == ActionDrain, d)
	})
	if err != nil {
		return Window{}, err
	}
	return s.Get(ctx, id)
}

// End ends a window now (before its start: cancels it). Ending a cordon or
// drain uncordons the site, unless another window still cordons it.
func (s *Service) End(ctx context.Context, actor string, roles access.Roles, id int64) error {
	w, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	now := s.now()
	switch {
	case roles.Suspended:
		return ErrNotFound
	case w.Site == "" && !roles.Operator:
		return ErrNotFound
	case w.Site != "" && !roles.MayManageSite(w.Site):
		return ErrNotFound
	case w.ByOperator && !roles.Operator:
		return ValidationError{"A pool operator scheduled this window, so only pool operators can end it."}
	case w.Ended(now):
		return ValidationError{"That window has already ended."}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE engine.maintenance_windows SET ended_at = $2, ended_by = $3
			WHERE id = $1 AND ended_at IS NULL`, id, now, actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ValidationError{"That window has already ended."}
		}
		what := "maintenance.end"
		if w.Upcoming(now) {
			what = "maintenance.cancel"
		}
		return store.Audit(ctx, tx, actor, what, w.Site, false, map[string]any{"window": id, "action": w.Action})
	})
}

const windowCols = `w.id, coalesce(w.site_name, ''), w.message, w.action, w.starts_at, w.ends_at,
	coalesce(nullif(p.email, ''), nullif(p.name, ''), w.created_by), w.by_operator, w.created_at, w.started_at, w.ended_at,
	coalesce(nullif(e.email, ''), nullif(e.name, ''), w.ended_by, '')`

const windowFrom = ` FROM engine.maintenance_windows w
	LEFT JOIN engine.people p ON p.sub = w.created_by
	LEFT JOIN engine.people e ON e.sub = w.ended_by`

func scanWindow(r pgx.Row) (Window, error) {
	var w Window
	err := r.Scan(&w.ID, &w.Site, &w.Message, &w.Action, &w.StartsAt, &w.EndsAt, &w.CreatedBy, &w.ByOperator,
		&w.CreatedAt, &w.StartedAt, &w.EndedAt, &w.EndedBy)
	return w, err
}

func (s *Service) Get(ctx context.Context, id int64) (Window, error) {
	w, err := scanWindow(s.Store.Pool.QueryRow(ctx, "SELECT "+windowCols+windowFrom+" WHERE w.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

// List returns windows newest-start first: one site's (site != ""), or
// every window (site == ""). Windows that ended are included up to limit
// in all.
func (s *Service) List(ctx context.Context, site string, limit int) ([]Window, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+windowCols+windowFrom+`
		WHERE ($1 = '' OR w.site_name = $1) ORDER BY (w.ended_at IS NULL AND (w.ends_at IS NULL OR w.ends_at > $3)) DESC, w.starts_at DESC LIMIT $2`,
		site, limit, s.now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Window, error) { return scanWindow(r) })
}

// Notices are the windows to show someone now: pool-wide ones, and those
// at sites (all of them if all), that haven't ended, soonest first.
func (s *Service) Notices(ctx context.Context, sites []string, all bool) ([]Window, error) {
	if sites == nil {
		sites = []string{}
	}
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+windowCols+windowFrom+`
		WHERE w.ended_at IS NULL AND (w.ends_at IS NULL OR w.ends_at > $1)
		  AND (w.site_name IS NULL OR $2 OR w.site_name = ANY($3))
		ORDER BY w.starts_at LIMIT 10`, s.now(), all, sites)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Window, error) { return scanWindow(r) })
}

// AffectedEmails are the emails of people with live sessions at site (every
// site if site == ""), to tell them about a window.
func (s *Service) AffectedEmails(ctx context.Context, site string) ([]string, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT DISTINCT p.email FROM engine.work_orders o JOIN engine.people p ON p.sub = o.owner_sub
		WHERE o.type = 'session.v1' AND o.state IN ('queued', 'delivered', 'running') AND ($1 = '' OR o.site_name = $1)
		  AND p.email <> '' ORDER BY p.email`, site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Tick applies windows whose start has come (drain: stops the site's
// sessions) and ends windows whose end has passed. The hub runs it every
// few seconds; it's safe on several replicas at once.
func (s *Service) Tick(ctx context.Context) error {
	now := s.now()
	rows, err := s.Store.Pool.Query(ctx, `UPDATE engine.maintenance_windows SET started_at = $1
		WHERE started_at IS NULL AND ended_at IS NULL AND starts_at <= $1 AND (ends_at IS NULL OR ends_at > $1)
		RETURNING id, coalesce(site_name, ''), action, message`, now)
	if err != nil {
		return err
	}
	type started struct {
		id                    int64
		site, action, message string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (started, error) {
		var x started
		return x, r.Scan(&x.id, &x.site, &x.action, &x.message)
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, x := range list {
		actor := "maintenance:" + strconv.FormatInt(x.id, 10)
		n := 0
		if x.action == ActionDrain && x.site != "" && s.Orders != nil {
			if n, err = s.Orders.StopSite(ctx, actor, x.site, ReasonCode, x.message); err != nil {
				// Try again on the next tick.
				_, _ = s.Store.Pool.Exec(ctx, "UPDATE engine.maintenance_windows SET started_at = NULL WHERE id = $1", x.id)
				errs = append(errs, fmt.Errorf("draining %s: %w", x.site, err))
				continue
			}
		}
		_ = store.Audit(ctx, s.Store.Pool, actor, "maintenance.start", x.site, false, map[string]any{"window": x.id, "action": x.action, "stopped": n})
	}
	rows, err = s.Store.Pool.Query(ctx, `UPDATE engine.maintenance_windows SET ended_at = ends_at
		WHERE ended_at IS NULL AND ends_at <= $1 RETURNING id, coalesce(site_name, ''), action`, now)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	ended, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (started, error) {
		var x started
		return x, r.Scan(&x.id, &x.site, &x.action)
	})
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, x := range ended {
		_ = store.Audit(ctx, s.Store.Pool, "maintenance:"+strconv.FormatInt(x.id, 10), "maintenance.end", x.site, false,
			map[string]any{"window": x.id, "action": x.action})
	}
	return errors.Join(errs...)
}

// --- remove and delete ------------------------------------------------------

// Remove takes site out of the pool (state 'left'). Its agent can't
// authenticate any more, its windows end, and nobody can launch there.
// With sessions still live it refuses unless force: those sessions are then
// marked stopped at the hub (the site can't be told any more; uninstalling
// the release removes them). Returns how many sessions force ended.
func (s *Service) Remove(ctx context.Context, actor string, roles access.Roles, site string, force bool) (int, error) {
	if !roles.MayManageSite(site) {
		return 0, ErrNotFound
	}
	now := s.now()
	n := 0
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var state string
		err := tx.QueryRow(ctx, "SELECT state FROM engine.sites WHERE name = $1 FOR UPDATE", site).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != "active" && state != "suspended" {
			return ValidationError{"The site has already left the pool."}
		}
		rows, err := tx.Query(ctx, `SELECT id, route_id FROM engine.work_orders
			WHERE type = 'session.v1' AND site_name = $1 AND state IN ('queued', 'delivered', 'running') FOR UPDATE`, site)
		if err != nil {
			return err
		}
		type live struct{ id, route string }
		all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (live, error) {
			var l live
			return l, r.Scan(&l.id, &l.route)
		})
		if err != nil {
			return err
		}
		if len(all) > 0 && !force {
			return ValidationError{fmt.Sprintf("%d session(s) at %s haven't ended. Drain the site first (schedule a drain starting now), "+
				"or remove it anyway if its agent is gone.", len(all), site)}
		}
		status, _ := json.Marshal(workorders.Status{State: workorders.StateStopped, Reason: "SiteRemoved",
			Message: "the site left the pool"})
		for _, l := range all {
			if _, err := tx.Exec(ctx, "UPDATE engine.work_orders SET state = 'stopped', status = $2, updated_at = $3 WHERE id = $1",
				l.id, status, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM engine.route_sessions WHERE route_id = $1", l.route); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM engine.session_tokens WHERE route_id = $1", l.route); err != nil {
				return err
			}
			n++
		}
		// Queued orders (stop orders) would never be delivered.
		if _, err := tx.Exec(ctx, `UPDATE engine.work_orders SET state = 'failed', updated_at = $2
			WHERE site_name = $1 AND state = 'queued'`, site, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.maintenance_windows SET ended_at = $2, ended_by = $3
			WHERE site_name = $1 AND ended_at IS NULL`, site, now, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE engine.sites SET state = 'left', left_at = $2, left_by = $3 WHERE name = $1",
			site, now, actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "site.remove", site, true, map[string]any{"forced": force, "sessionsEnded": n, "byOperator": roles.Operator})
	})
	return n, err
}

// siteTables hold rows for one site; Delete drops them (work orders last but
// one, the site itself last). The audit log is kept.
var siteTables = []string{
	"engine.maintenance_windows", "engine.favorites", "engine.site_contacts", "engine.template_approvals", "engine.site_users", "engine.site_denials",
	"engine.pending_access", "engine.access_requests", "engine.site_templates", "engine.site_sizes", "engine.limits",
	"engine.site_networks", "engine.template_bans", "engine.site_tunnels",
}

// Delete forgets a site that left or was revoked (pool operators only):
// its access lists, settings, windows and session history go; the audit log
// stays. The name can then be used again.
func (s *Service) Delete(ctx context.Context, actor string, roles access.Roles, site string) error {
	if !roles.Operator || roles.Suspended {
		return ErrNotFound
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var state string
		err := tx.QueryRow(ctx, "SELECT state FROM engine.sites WHERE name = $1 FOR UPDATE", site).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != "left" && state != "revoked" {
			return ValidationError{"Remove the site from the pool first."}
		}
		for _, t := range siteTables {
			if _, err := tx.Exec(ctx, "DELETE FROM "+t+" WHERE site_name = $1", site); err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM engine.route_sessions WHERE route_id IN
			(SELECT route_id FROM engine.work_orders WHERE site_name = $1 AND route_id IS NOT NULL)`, site); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM engine.session_tokens WHERE route_id IN
			(SELECT route_id FROM engine.work_orders WHERE site_name = $1 AND route_id IS NOT NULL)`, site); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.work_orders WHERE site_name = $1", site); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.sites WHERE name = $1", site); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "site.delete", site, true, map[string]any{"was": state})
	})
}
