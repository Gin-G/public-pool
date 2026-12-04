// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package limits is what people may use (ADR-0022): concurrent sessions,
// CPU, memory and GPUs, set by pool operators (per person, pool-wide) and by
// a site's admins (per person at their site, and the site's totals). The hub
// checks every launch against all of them and refuses one that would go over,
// saying which limit.
//
// With nothing set, a person may run the site's maxSessionsPerUser sessions
// (2 if the site doesn't say) and no GPUs at each site: conservative, and
// raised by operators or site admins. Later, CILogon allocations can set
// per-person limits through the same rows.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Gin-G/public-pool-src/engine/hub/store"
)

// Scopes.
const (
	ScopePool      = "pool"
	ScopeSite      = "site"
	ScopeSiteTotal = "site-total"
)

// DefaultSessionsPerSite applies when neither the site nor anyone set one.
const DefaultSessionsPerSite = 2

var ErrNotFound = errors.New("not found")

// ValidationError is a refusal safe to show to the person who asked.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

// Limits are caps; nil or "" means no cap.
type Limits struct {
	MaxSessions *int   `json:"maxSessions,omitempty"`
	MaxCPU      string `json:"maxCPU,omitempty"`
	MaxMemory   string `json:"maxMemory,omitempty"`
	MaxGPUs     *int   `json:"maxGPUs,omitempty"`
}

// Empty: no caps at all.
func (l Limits) Empty() bool {
	return l.MaxSessions == nil && l.MaxCPU == "" && l.MaxMemory == "" && l.MaxGPUs == nil
}

// Check validates the values (quantities parse, counts aren't negative).
func (l Limits) Check() error {
	if l.MaxSessions != nil && *l.MaxSessions < 0 || l.MaxGPUs != nil && *l.MaxGPUs < 0 {
		return ValidationError{"Limits can't be negative."}
	}
	for what, q := range map[string]string{"CPU": l.MaxCPU, "memory": l.MaxMemory} {
		if q == "" {
			continue
		}
		if v, err := resource.ParseQuantity(q); err != nil || v.Sign() < 0 {
			return ValidationError{fmt.Sprintf("%s must be a Kubernetes quantity (like 8, 500m, 64Gi), not %q.", what, q)}
		}
	}
	return nil
}

// Resources a session uses (from its size), recorded with its work order.
type Resources struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
	GPUs   int    `json:"gpus,omitempty"`
}

// Usage adds up sessions and their resources.
type Usage struct {
	Sessions int
	CPU      resource.Quantity
	Memory   resource.Quantity
	GPUs     int
}

func (u *Usage) add(r Resources) {
	u.Sessions++
	if q, err := resource.ParseQuantity(r.CPU); err == nil {
		u.CPU.Add(q)
	}
	if q, err := resource.ParseQuantity(r.Memory); err == nil {
		u.Memory.Add(q)
	}
	u.GPUs += r.GPUs
}

// CPUString and MemoryString show usage for people.
func (u Usage) CPUString() string    { return u.CPU.String() }
func (u Usage) MemoryString() string { return u.Memory.String() }

type Service struct {
	Store *store.Store
	Now   func() time.Time
	// TimeoutDefaults: the hub chart's session timeouts, while the pool's
	// operators haven't set their own (ADR-0033).
	TimeoutDefaults TimeoutDefaults
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Row is one stored limit.
type Row struct {
	ID, Scope, Site, Sub, Who string // Who: the person's email, else name, else subject
	Limits
	UpdatedAt time.Time
	UpdatedBy string
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Set stores limits for (scope, site, sub); empty Limits deletes the row.
// sub may be a subject or the email of someone who has signed in.
func (s *Service) Set(ctx context.Context, actor, scope, site, who string, l Limits) error {
	if err := l.Check(); err != nil {
		return err
	}
	switch scope {
	case ScopePool:
		site = ""
	case ScopeSite, ScopeSiteTotal:
		if site == "" {
			return ValidationError{"Which site?"}
		}
	default:
		return ValidationError{"Unknown scope."}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		sub := ""
		if who = strings.TrimSpace(who); who != "" {
			if scope == ScopeSiteTotal {
				return ValidationError{"Site totals apply to everyone, not one person."}
			}
			err := tx.QueryRow(ctx, `SELECT sub FROM engine.people WHERE sub = $1
				UNION ALL SELECT sub FROM engine.people WHERE email_verified AND lower(email) = lower($1) LIMIT 1`, who).Scan(&sub)
			if errors.Is(err, pgx.ErrNoRows) {
				return ValidationError{"No one has signed in with that email or subject yet."}
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM engine.limits WHERE scope = $1 AND coalesce(site_name, '') = $2 AND coalesce(sub, '') = $3`, scope, site, sub); err != nil {
			return err
		}
		if !l.Empty() {
			if _, err := tx.Exec(ctx, `INSERT INTO engine.limits (scope, site_name, sub, max_sessions, max_cpu, max_memory, max_gpus, updated_at, updated_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, scope, nullable(site), nullable(sub), l.MaxSessions, nullable(l.MaxCPU), nullable(l.MaxMemory), l.MaxGPUs, s.now(), actor); err != nil {
				return err
			}
		}
		detail, _ := json.Marshal(l)
		return store.Audit(ctx, tx, actor, "limits.set", site, false, map[string]any{"scope": scope, "sub": sub, "limits": string(detail)})
	})
}

// List returns rows for a scope (site "" for pool), defaults first.
func (s *Service) List(ctx context.Context, scope, site string) ([]Row, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT l.id, l.scope, coalesce(l.site_name, ''), coalesce(l.sub, ''),
		coalesce(nullif(p.email, ''), nullif(p.name, ''), l.sub, ''),
		l.max_sessions, coalesce(l.max_cpu, ''), coalesce(l.max_memory, ''), l.max_gpus, l.updated_at,
		coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = l.updated_by), l.updated_by)
		FROM engine.limits l LEFT JOIN engine.people p ON p.sub = l.sub
		WHERE l.scope = $1 AND coalesce(l.site_name, '') = $2 ORDER BY l.sub NULLS FIRST, 5`, scope, site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Row, error) {
		var x Row
		err := r.Scan(&x.ID, &x.Scope, &x.Site, &x.Sub, &x.Who, &x.MaxSessions, &x.MaxCPU, &x.MaxMemory, &x.MaxGPUs, &x.UpdatedAt, &x.UpdatedBy)
		return x, err
	})
}

func (s *Service) get(ctx context.Context, scope, site, sub string) (Limits, bool, error) {
	var l Limits
	err := s.Store.Pool.QueryRow(ctx, `SELECT max_sessions, coalesce(max_cpu, ''), coalesce(max_memory, ''), max_gpus FROM engine.limits
		WHERE scope = $1 AND coalesce(site_name, '') = $2 AND coalesce(sub, '') = $3`, scope, site, sub).
		Scan(&l.MaxSessions, &l.MaxCPU, &l.MaxMemory, &l.MaxGPUs)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, false, nil
	}
	return l, err == nil, err
}

// Effective are the limits that apply to one person launching at one site.
type Effective struct {
	Pool      Limits // the person's pool-wide limits
	Site      Limits // the person's limits at this site
	SiteTotal Limits // everyone together at this site
}

// For works out the limits for sub at site. siteSessionsPerUser is the
// site's own maxSessionsPerUser (0: unknown), the default per person there.
func (s *Service) For(ctx context.Context, sub, site string, siteSessionsPerUser int) (Effective, error) {
	var e Effective
	var err error
	var ok bool
	if e.Pool, ok, err = s.get(ctx, ScopePool, "", sub); err != nil {
		return e, err
	} else if !ok {
		if e.Pool, _, err = s.get(ctx, ScopePool, "", ""); err != nil {
			return e, err
		}
	}
	if e.Site, ok, err = s.get(ctx, ScopeSite, site, sub); err != nil {
		return e, err
	} else if !ok {
		var found bool
		if e.Site, found, err = s.get(ctx, ScopeSite, site, ""); err != nil {
			return e, err
		}
		if !found {
			// Conservative defaults: the site's per-person sessions, no GPUs.
			n := siteSessionsPerUser
			if n <= 0 {
				n = DefaultSessionsPerSite
			}
			zero := 0
			e.Site = Limits{MaxSessions: &n, MaxGPUs: &zero}
		}
	}
	if e.SiteTotal, _, err = s.get(ctx, ScopeSiteTotal, site, ""); err != nil {
		return e, err
	}
	return e, nil
}

// Usage of live sessions (queued, delivered or running): one person's across
// the pool and at a site, and everyone's at that site.
type Current struct {
	PersonPool, PersonSite, SiteTotal Usage
}

func (s *Service) Current(ctx context.Context, sub, site string) (Current, error) {
	var c Current
	rows, err := s.Store.Pool.Query(ctx, `SELECT owner_sub, site_name, coalesce(payload->'resources', '{}'::jsonb)
		FROM engine.work_orders WHERE type = 'session.v1' AND state IN ('queued', 'delivered', 'running')
		  AND (owner_sub = $1 OR site_name = $2)`, sub, site)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var owner, at string
		var raw []byte
		if err := rows.Scan(&owner, &at, &raw); err != nil {
			return c, err
		}
		var r Resources
		_ = json.Unmarshal(raw, &r)
		if owner == sub {
			c.PersonPool.add(r)
			if at == site {
				c.PersonSite.add(r)
			}
		}
		if at == site {
			c.SiteTotal.add(r)
		}
	}
	return c, rows.Err()
}

// over says which cap adding r to u would break ("" if none).
func over(l Limits, u Usage, r Resources, where string) string {
	if l.MaxSessions != nil && u.Sessions+1 > *l.MaxSessions {
		return fmt.Sprintf("%s: %d session%s at a time", where, *l.MaxSessions, plural(*l.MaxSessions))
	}
	if l.MaxGPUs != nil && r.GPUs > 0 && u.GPUs+r.GPUs > *l.MaxGPUs {
		if *l.MaxGPUs == 0 {
			return where + ": no GPUs (ask an admin to raise the GPU limit)"
		}
		return fmt.Sprintf("%s: %d GPU%s at a time", where, *l.MaxGPUs, plural(*l.MaxGPUs))
	}
	for _, x := range []struct {
		what, max, add string
		used           resource.Quantity
	}{{"CPU", l.MaxCPU, r.CPU, u.CPU}, {"memory", l.MaxMemory, r.Memory, u.Memory}} {
		if x.max == "" {
			continue
		}
		max, err1 := resource.ParseQuantity(x.max)
		add, err2 := resource.ParseQuantity(x.add)
		if err1 != nil || err2 != nil {
			continue
		}
		total := x.used.DeepCopy()
		total.Add(add)
		if total.Cmp(max) > 0 {
			return fmt.Sprintf("%s: %s %s in total (%s in use)", where, x.max, x.what, x.used.String())
		}
	}
	return ""
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Admit checks one more session of resources r for sub at site against every
// limit, and returns a refusal naming the first one it would break.
func (s *Service) Admit(ctx context.Context, sub, site string, siteSessionsPerUser int, r Resources) error {
	e, err := s.For(ctx, sub, site, siteSessionsPerUser)
	if err != nil {
		return err
	}
	c, err := s.Current(ctx, sub, site)
	if err != nil {
		return err
	}
	for _, x := range []struct {
		l     Limits
		u     Usage
		where string
	}{
		{e.Site, c.PersonSite, "your limit at " + site},
		{e.Pool, c.PersonPool, "your limit across the pool"},
		{e.SiteTotal, c.SiteTotal, site + " is at its limit for everyone"},
	} {
		if why := over(x.l, x.u, r, x.where); why != "" {
			return ValidationError{"Not launched: " + why + "."}
		}
	}
	return nil
}

// IntPtr parses an optional count from a form ("" → nil).
func IntPtr(v string) (*int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return nil, ValidationError{fmt.Sprintf("%q isn't a count.", v)}
	}
	return &n, nil
}

// --- usage, for the console (ADR-0022) ---------------------------------------

// PersonUsage is one person's live sessions at a site.
type PersonUsage struct {
	Sub, Who string
	Usage
}

// BySite adds up live sessions per site.
func (s *Service) BySite(ctx context.Context) (map[string]Usage, error) {
	out := map[string]Usage{}
	err := s.each(ctx, "", func(site, _, _ string, r Resources) {
		u := out[site]
		u.add(r)
		out[site] = u
	})
	return out, err
}

// ByPerson lists who has live sessions at a site, most sessions first.
func (s *Service) ByPerson(ctx context.Context, site string) ([]PersonUsage, error) {
	idx := map[string]int{}
	var out []PersonUsage
	err := s.each(ctx, site, func(_, sub, who string, r Resources) {
		i, ok := idx[sub]
		if !ok {
			i = len(out)
			idx[sub] = i
			out = append(out, PersonUsage{Sub: sub, Who: who})
		}
		out[i].add(r)
	})
	slices.SortStableFunc(out, func(a, b PersonUsage) int { return b.Sessions - a.Sessions })
	return out, err
}

// Mine is one person's usage and limits at every site where they have live
// sessions or may launch, and across the pool.
type Mine struct {
	Pool      Usage
	PoolLimit Limits
	Sites     map[string]Usage
}

func (s *Service) Mine(ctx context.Context, sub string) (Mine, error) {
	m := Mine{Sites: map[string]Usage{}}
	rows, err := s.Store.Pool.Query(ctx, `SELECT site_name, coalesce(payload->'resources', '{}'::jsonb) FROM engine.work_orders
		WHERE type = 'session.v1' AND state IN ('queued', 'delivered', 'running') AND owner_sub = $1`, sub)
	if err != nil {
		return m, err
	}
	for rows.Next() {
		var site string
		var raw []byte
		if err := rows.Scan(&site, &raw); err != nil {
			rows.Close()
			return m, err
		}
		var r Resources
		_ = json.Unmarshal(raw, &r)
		m.Pool.add(r)
		u := m.Sites[site]
		u.add(r)
		m.Sites[site] = u
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return m, err
	}
	var ok bool
	if m.PoolLimit, ok, err = s.get(ctx, ScopePool, "", sub); err == nil && !ok {
		m.PoolLimit, _, err = s.get(ctx, ScopePool, "", "")
	}
	return m, err
}

// each calls fn for every live session (at one site, or everywhere if site is "").
func (s *Service) each(ctx context.Context, site string, fn func(site, sub, who string, r Resources)) error {
	rows, err := s.Store.Pool.Query(ctx, `SELECT w.site_name, w.owner_sub, coalesce(nullif(p.email, ''), nullif(p.name, ''), w.owner_sub),
		coalesce(w.payload->'resources', '{}'::jsonb)
		FROM engine.work_orders w LEFT JOIN engine.people p ON p.sub = w.owner_sub
		WHERE w.type = 'session.v1' AND w.state IN ('queued', 'delivered', 'running') AND ($1 = '' OR w.site_name = $1)`, site)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at, sub, who string
		var raw []byte
		if err := rows.Scan(&at, &sub, &who, &raw); err != nil {
			return err
		}
		var r Resources
		_ = json.Unmarshal(raw, &r)
		fn(at, sub, who, r)
	}
	return rows.Err()
}
