// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package limits

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool-src/engine/durations"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
)

// Session timeouts (ADR-0033): how long a session may sit with nothing sent
// to it from the browser (Idle), and how long it may run in all
// (MaxLifetime). The pool's operators set the default; each site's admins may
// set their own, else the site inherits the pool's; a site's chart may cap
// either, and its agent enforces the stricter.

// Timeouts as set at one scope. nil: not set here; 0: no limit.
type Timeouts struct {
	Idle        *time.Duration
	MaxLifetime *time.Duration
	UpdatedBy   string
	UpdatedAt   time.Time
}

// Bounds on what anyone may set (0, no limit, is always allowed).
const (
	MinIdle        = 5 * time.Minute
	MinMaxLifetime = 15 * time.Minute
	MaxTimeout     = 365 * 24 * time.Hour
)

// EffectiveTimeout is what applies to a launch at a site, and where each value
// comes from: "site", "pool", "hub" (the hub's chart), or "site cap" (the
// site's own chart, which its agent enforces whatever the hub says).
type EffectiveTimeout struct {
	Idle, MaxLifetime         time.Duration
	IdleFrom, MaxLifetimeFrom string
}

// TimeoutDefaults are the hub chart's engine.hub.sessionTimeouts, used while
// the pool's operators haven't set their own.
type TimeoutDefaults struct {
	Idle, MaxLifetime time.Duration
}

// GetTimeouts returns what's set for site ("" for the pool's default).
func (s *Service) GetTimeouts(ctx context.Context, site string) (Timeouts, error) {
	var t Timeouts
	var idle, life *int64
	err := s.Store.Pool.QueryRow(ctx, `SELECT idle_seconds, max_lifetime_seconds, updated_by, updated_at
		FROM engine.session_timeouts WHERE site_name = $1`, site).Scan(&idle, &life, &t.UpdatedBy, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Timeouts{}, nil
	}
	if err != nil {
		return t, err
	}
	t.Idle, t.MaxLifetime = seconds(idle), seconds(life)
	return t, nil
}

func seconds(n *int64) *time.Duration {
	if n == nil {
		return nil
	}
	d := time.Duration(*n) * time.Second
	return &d
}

func secs(d *time.Duration) any {
	if d == nil {
		return nil
	}
	return int64(*d / time.Second)
}

// SetTimeouts records the timeouts for site ("" for the pool's default);
// nil values are "not set here". Both nil removes the row.
func (s *Service) SetTimeouts(ctx context.Context, actor, site string, t Timeouts) error {
	for _, c := range []struct {
		d    *time.Duration
		min  time.Duration
		what string
	}{{t.Idle, MinIdle, "The idle timeout"}, {t.MaxLifetime, MinMaxLifetime, "The longest a session may run"}} {
		if c.d == nil || *c.d == 0 {
			continue
		}
		if *c.d < c.min || *c.d > MaxTimeout {
			return ValidationError{fmt.Sprintf("%s must be between %s and %s, or 0 for no limit.", c.what, Format(c.min), Format(MaxTimeout))}
		}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if t.Idle == nil && t.MaxLifetime == nil {
			if _, err := tx.Exec(ctx, "DELETE FROM engine.session_timeouts WHERE site_name = $1", site); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO engine.session_timeouts (site_name, idle_seconds, max_lifetime_seconds, updated_by, updated_at)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (site_name) DO UPDATE
			SET idle_seconds = $2, max_lifetime_seconds = $3, updated_by = $4, updated_at = $5`,
			site, secs(t.Idle), secs(t.MaxLifetime), actor, s.now()); err != nil {
			return err
		}
		target := site
		if target == "" {
			target = "pool"
		}
		return store.Audit(ctx, tx, actor, "timeouts.set", target, false, map[string]any{
			"idle": FormatPtr(t.Idle), "maxLifetime": FormatPtr(t.MaxLifetime)})
	})
}

// EffectiveTimeouts is what applies to a launch at site: its own, else the
// pool's, else TimeoutDefaults (the hub's chart); then no longer than the caps the site
// reports from its chart (0: none), which its agent enforces anyway.
func (s *Service) EffectiveTimeouts(ctx context.Context, site string, capIdle, capMax time.Duration) (EffectiveTimeout, error) {
	def := s.TimeoutDefaults
	siteT, err := s.GetTimeouts(ctx, site)
	if err != nil {
		return EffectiveTimeout{}, err
	}
	pool, err := s.GetTimeouts(ctx, "")
	if err != nil {
		return EffectiveTimeout{}, err
	}
	pick := func(site, pool *time.Duration, def time.Duration) (time.Duration, string) {
		switch {
		case site != nil:
			return *site, "site"
		case pool != nil:
			return *pool, "pool"
		}
		return def, "hub"
	}
	var e EffectiveTimeout
	e.Idle, e.IdleFrom = pick(siteT.Idle, pool.Idle, def.Idle)
	e.MaxLifetime, e.MaxLifetimeFrom = pick(siteT.MaxLifetime, pool.MaxLifetime, def.MaxLifetime)
	if d := durations.Shorter(e.Idle, capIdle); d != e.Idle {
		e.Idle, e.IdleFrom = d, "site cap"
	}
	if d := durations.Shorter(e.MaxLifetime, capMax); d != e.MaxLifetime {
		e.MaxLifetime, e.MaxLifetimeFrom = d, "site cap"
	}
	return e, nil
}

// ParseTimeout reads a timeout from a form or the chart (durations.Parse).
func ParseTimeout(v string) (*time.Duration, error) {
	d, err := durations.Parse(v)
	if err != nil {
		return nil, ValidationError{err.Error()}
	}
	return d, nil
}

// Format shows a timeout (durations.Format).
func Format(d time.Duration) string { return durations.Format(d) }

// FormatPtr is Format, or "" when not set.
func FormatPtr(d *time.Duration) string {
	if d == nil {
		return ""
	}
	return Format(*d)
}
