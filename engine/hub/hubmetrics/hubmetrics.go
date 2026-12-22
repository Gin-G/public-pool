// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package hubmetrics reports the pool's state from the hub's database at
// scrape time (docs/metrics.md): sites and their health, sessions by state,
// work waiting for sites, requests waiting for people, and how many people
// use the hub. Results are cached briefly so several Prometheus servers (or
// HA pairs) scraping the same hub cost one set of queries.
//
// Event counters (audit events, tunnels, work orders) live with the code
// that counts them; see store, tunnel and workorders.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package hubmetrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// Tunnels says which sites have a live tunnel (tunnel.Registry).
type Tunnels interface {
	ConnectedSites() []string
}

// Collector is a prometheus.Collector over the hub's database.
type Collector struct {
	Store   *store.Store
	Orders  *workorders.Service
	Tunnels Tunnels // optional
	Log     *slog.Logger

	CacheFor time.Duration // default 15s
	Timeout  time.Duration // default 5s

	mu     sync.Mutex
	at     time.Time
	cached []prometheus.Metric
}

func desc(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc("public_pool_hub_"+name, help, labels, nil)
}

var (
	dbUp = desc("database_up",
		"1 if the hub's last metrics queries succeeded, else 0 (the other pool metrics are then missing).")
	collectSeconds = desc("metrics_collect_seconds",
		"How long the last metrics queries took.")

	sites = desc("sites",
		"Sites in the pool, by state (active, suspended, revoked, left).", "state")
	siteHealth = desc("site_health",
		"1 for each site's current health: Ready, Degraded, NotReady (preflight phase from its offer), Unreachable (no heartbeat for 3m) or Unknown (no offer yet). Sites that left or were revoked are left out.", "site", "health")
	siteCordoned = desc("site_cordoned",
		"1 while a maintenance window cordons or drains the site (no new sessions), else 0 (ADR-0024).", "site")
	siteLastSeen = desc("site_last_seen_timestamp_seconds",
		"When the site's agent last published its offer (its heartbeat), as a Unix time.", "site")
	siteTunnel = desc("site_tunnel_connected",
		"1 if the site's agent has a tunnel open to this hub replica, else 0.", "site")
	tunnelsConnected = desc("tunnels_connected",
		"Site tunnels open to this hub replica.")
	siteUsers = desc("site_users",
		"Site users of the site. What each may launch is up to its admins.", "site")

	sessions = desc("sessions",
		"Session work orders by site, state (queued, delivered, running, stopped, failed) and template. Stopped and failed are all-time totals.", "site", "state", "template")
	outstanding = desc("work_orders_outstanding",
		"Work orders a site hasn't finished: queued (not yet pulled) or delivered (being carried out), by site and type.", "site", "type", "state")
	oldestQueued = desc("work_order_oldest_queued_seconds",
		"Age of the oldest work order a site hasn't pulled yet (0 when none). A site that stays above a minute isn't pulling.", "site")

	joinRequests = desc("join_requests_pending",
		"Clusters that asked to join and wait for a pool operator's approval.")
	joinCodes = desc("join_codes_pending",
		"Join codes printed by agents that no one has entered at /join yet (unexpired).")
	invitations = desc("invitations_open",
		"Invitations not yet used, revoked, or expired.")
	hostingRequests = desc("hosting_requests_pending",
		"Requests to host a site that wait for a pool operator.")
	accessRequests = desc("access_requests_pending",
		"Requests for access to a site that wait for its admins.")
	pendingAccess = desc("pending_access_grants",
		"Access granted by email to people who haven't signed in yet (unexpired).")

	people = desc("people",
		"People known to the hub (they have signed in at least once).")
	peopleSuspended = desc("people_suspended",
		"People whose access is suspended.")
	operators = desc("operators",
		"Pool operators.")
	members = desc("members",
		"Pool members.")
	peopleSignedIn = desc("people_signed_in",
		"People who signed in within the window (1h, 24h, 7d).", "window")
	peopleOnline = desc("people_online",
		"People who used the console or the launch pages in the last 15 minutes.")
	signedIn = desc("console_sessions",
		"Unexpired console sign-ins.")
	templatesDesc = desc("templates",
		"Templates active sites host (ADR-0034), by source: site (their chart) or console (added by their admins in the hub).", "source")
	templateBans = desc("template_bans",
		"Templates and image repositories the pool's operators banned.")
)

// Describe sends nothing: the collector is unchecked, since which series
// exist depends on the database.
func (c *Collector) Describe(chan<- *prometheus.Desc) {}

func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cacheFor := c.CacheFor
	if cacheFor == 0 {
		cacheFor = 15 * time.Second
	}
	if c.cached == nil || time.Since(c.at) >= cacheFor {
		timeout := c.Timeout
		if timeout == 0 {
			timeout = 5 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		start := time.Now()
		ms, err := c.collect(ctx)
		cancel()
		took := time.Since(start).Seconds()
		up := 1.0
		if err != nil {
			if c.Log != nil {
				c.Log.Warn("metrics: database queries", "err", err)
			}
			ms, up = nil, 0
		}
		ms = append(ms, prometheus.MustNewConstMetric(dbUp, prometheus.GaugeValue, up),
			prometheus.MustNewConstMetric(collectSeconds, prometheus.GaugeValue, took))
		c.cached, c.at = ms, time.Now()
	}
	for _, m := range c.cached {
		ch <- m
	}
	// The tunnel registry is in memory: always current.
	if c.Tunnels != nil {
		ch <- prometheus.MustNewConstMetric(tunnelsConnected, prometheus.GaugeValue, float64(len(c.Tunnels.ConnectedSites())))
	}
}

func (c *Collector) collect(ctx context.Context) ([]prometheus.Metric, error) {
	var out []prometheus.Metric
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		out = append(out, prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...))
	}
	pool := c.Store.Pool

	// Sites by state; each site's health and heartbeat.
	byState := map[string]float64{"active": 0, "suspended": 0, "revoked": 0, "left": 0}
	if err := eachRow(ctx, pool, "SELECT state, count(*) FROM engine.sites GROUP BY state", func(r pgx.Rows) error {
		var state string
		var n int64
		if err := r.Scan(&state, &n); err != nil {
			return err
		}
		byState[state] = float64(n)
		return nil
	}); err != nil {
		return nil, err
	}
	for state, n := range byState {
		gauge(sites, n, state)
	}
	offers, err := c.Orders.Offers(ctx)
	if err != nil {
		return nil, err
	}
	connected := map[string]bool{}
	if c.Tunnels != nil {
		for _, s := range c.Tunnels.ConnectedSites() {
			connected[s] = true
		}
	}
	for _, o := range offers {
		gauge(siteHealth, 1, o.Site, o.Health)
		gauge(siteCordoned, b2f(o.Cordoned), o.Site)
		if o.LastSeen != nil {
			gauge(siteLastSeen, float64(o.LastSeen.UnixMilli())/1000, o.Site)
		}
		if c.Tunnels != nil {
			gauge(siteTunnel, b2f(connected[o.Site]), o.Site)
		}
	}
	if err := eachRow(ctx, pool, `SELECT u.site_name, count(*) FROM engine.site_users u
		JOIN engine.sites s ON s.name = u.site_name WHERE s.state NOT IN ('revoked', 'left') GROUP BY u.site_name`, func(r pgx.Rows) error {
		var site string
		var n int64
		if err := r.Scan(&site, &n); err != nil {
			return err
		}
		gauge(siteUsers, float64(n), site)
		return nil
	}); err != nil {
		return nil, err
	}

	// Sessions and outstanding work.
	if err := eachRow(ctx, pool, `SELECT site_name, state, coalesce(payload->'template'->>'name', payload->>'interface', ''), count(*)
		FROM engine.work_orders WHERE type = 'session.v1' GROUP BY 1, 2, 3`, func(r pgx.Rows) error {
		var site, state, tpl string
		var n int64
		if err := r.Scan(&site, &state, &tpl, &n); err != nil {
			return err
		}
		gauge(sessions, float64(n), site, state, tpl)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := eachRow(ctx, pool, `SELECT site_name, type, state, count(*) FROM engine.work_orders
		WHERE state IN ('queued', 'delivered') GROUP BY 1, 2, 3`, func(r pgx.Rows) error {
		var site, typ, state string
		var n int64
		if err := r.Scan(&site, &typ, &state, &n); err != nil {
			return err
		}
		gauge(outstanding, float64(n), site, typ, state)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := eachRow(ctx, pool, `SELECT s.name, coalesce(extract(epoch FROM now() - min(w.created_at)), 0)::float8
		FROM engine.sites s LEFT JOIN engine.work_orders w ON w.site_name = s.name AND w.state = 'queued'
		WHERE s.state = 'active' GROUP BY s.name`, func(r pgx.Rows) error {
		var site string
		var age float64
		if err := r.Scan(&site, &age); err != nil {
			return err
		}
		gauge(oldestQueued, max(age, 0), site)
		return nil
	}); err != nil {
		return nil, err
	}

	// Waiting for people; people.
	var n [16]int64
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM engine.enrollments WHERE state = 'pending'),
		(SELECT count(*) FROM engine.device_enrollments WHERE confirmed_at IS NULL AND expires_at > now()),
		(SELECT count(*) FROM engine.invitations WHERE used_at IS NULL AND revoked_at IS NULL AND expires_at > now()),
		(SELECT count(*) FROM engine.hosting_requests WHERE state = 'pending'),
		(SELECT count(*) FROM engine.access_requests WHERE state = 'pending'),
		(SELECT count(*) FROM engine.pending_access WHERE expires_at > now()),
		(SELECT count(*) FROM engine.people),
		(SELECT count(*) FROM engine.people WHERE suspended_at IS NOT NULL),
		(SELECT count(*) FROM engine.operators),
		(SELECT count(*) FROM engine.members),
		(SELECT count(*) FROM engine.people WHERE last_seen > now() - interval '1 hour'),
		(SELECT count(*) FROM engine.people WHERE last_seen > now() - interval '24 hours'),
		(SELECT count(*) FROM engine.people WHERE last_seen > now() - interval '7 days'),
		(SELECT count(*) FROM engine.web_sessions WHERE expires_at > now()),
		(SELECT count(*) FROM engine.template_bans),
		(SELECT count(DISTINCT sub) FROM engine.web_sessions WHERE expires_at > now() AND last_seen > now() - interval '15 minutes')`).Scan(
		&n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &n[6], &n[7], &n[8], &n[9], &n[10], &n[11], &n[12], &n[13], &n[14], &n[15]); err != nil {
		return nil, err
	}
	// Templates sites host (ADR-0034): their chart's, from their offers, and
	// those their admins added in the console.
	var chart, console int64
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT coalesce(sum(jsonb_array_length(offer->'templates')), 0) FROM engine.sites
			WHERE state = 'active' AND jsonb_typeof(offer->'templates') = 'array'),
		(SELECT count(*) FROM engine.site_templates t JOIN engine.sites s ON s.name = t.site_name
			WHERE t.spec IS NOT NULL AND s.state = 'active')`).Scan(&chart, &console); err != nil {
		return nil, err
	}
	for i, d := range []*prometheus.Desc{joinRequests, joinCodes, invitations, hostingRequests, accessRequests, pendingAccess,
		people, peopleSuspended, operators, members} {
		gauge(d, float64(n[i]))
	}
	gauge(peopleSignedIn, float64(n[10]), "1h")
	gauge(peopleSignedIn, float64(n[11]), "24h")
	gauge(peopleSignedIn, float64(n[12]), "7d")
	gauge(peopleOnline, float64(n[15]))
	gauge(signedIn, float64(n[13]))
	gauge(templatesDesc, float64(chart), "site")
	gauge(templatesDesc, float64(console), "console")
	gauge(templateBans, float64(n[14]))
	return out, nil
}

func eachRow(ctx context.Context, pool interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, fn func(pgx.Rows) error) error {
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
