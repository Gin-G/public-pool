# Prometheus metrics

Every Public Pool process serves Prometheus metrics. Nothing needs to be
turned on: the endpoints are always there, and none of them is reachable
through the Ingress.

| Component | Where | Endpoint |
|---|---|---|
| Hub engine | hub cluster, Service `<release>-public-pool-hub-metrics`, port `http` | `:9090/metrics` (its own listener, apart from the internal API, so a NetworkPolicy can let Prometheus in without the internal API) |
| Product services | hub cluster, Service `<release>-public-pool-services`, port `metrics` | `:9090/metrics` |
| Site agent | every site, Service `<release>-public-pool-agent-metrics`, port `metrics` | `:9090/metrics` |

## Scraping

With `platform.networkPolicy.enabled` (the default), only the pods in
`platform.networkPolicy.components.monitoring` may scrape `:9090` (any pod
when it's empty). Set it to your Prometheus's namespace and labels.

With the Prometheus Operator (kube-prometheus-stack), let the chart create
ServiceMonitors:

```yaml
platform:
  monitoring:
    serviceMonitor:
      enabled: true
      labels: { release: kube-prometheus-stack }   # whatever your Prometheus selects
      interval: 30s
```

A `role: hub` release gets ServiceMonitors for the hub and the product
services, a `role: site` release one for its agent, and `hub+site` all three.

Prometheus setups that discover pods by annotation instead can set
`platform.monitoring.podAnnotations: true`, which adds `prometheus.io/scrape`,
`prometheus.io/port` and `prometheus.io/path` to the three pods.

Each site exports its own agent metrics. Scrape them from the site's own
Prometheus, or federate them centrally. The hub can't scrape them for you:
the agent only makes outbound connections. For a pool-wide view without the
sites' Prometheus servers, use the hub's per-site metrics:
`public_pool_hub_site_*`, `public_pool_hub_sessions` and
`public_pool_hub_work_order_*`.

## What's exported

Labels never name people (no subjects, emails or names), and never carry
tokens, session routes or work order IDs. Site names, states, template
names, and route patterns such as `/api/v1/sessions/{order_id}` are the only
variable labels.

All three processes also export the standard Go or Python runtime and
`process_*` metrics. The Go processes also export
`public_pool_<hub|agent>_build_info{version}`.

### Hub engine (`public_pool_hub_*`)

**HTTP, all three listeners:**

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `http_requests_total` | counter | `listener` (public, agent, internal), `route`, `method`, `code` | Requests served. `route` is the matched pattern, `session` for the sessions host, `unmatched` otherwise. |
| `http_request_duration_seconds` | histogram | `listener`, `route`, `method` | Time to serve a request. WebSocket upgrades (tunnels, session terminals) are left out. |
| `http_requests_in_flight` | gauge | `listener` | Requests being served now, including open tunnels and WebSockets. |

**Pool state.** The hub reads these from its database at scrape time and
caches them for 15s:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `database_up` | gauge | | 1 if the queries succeeded. At 0, the rest of this table is missing from the scrape. |
| `metrics_collect_seconds` | gauge | | How long the queries took. |
| `sites` | gauge | `state` | Sites by state: active, suspended (unused), revoked, left (removed from the pool). |
| `site_health` | gauge | `site`, `health` | 1 for the site's current health: Ready, Degraded, NotReady, Unreachable (no heartbeat for 3 minutes) or Unknown (no offer yet). Sites that left or were revoked are left out. |
| `site_cordoned` | gauge | `site` | 1 while a maintenance window cordons or drains the site (no new sessions), else 0. |
| `site_last_seen_timestamp_seconds` | gauge | `site` | When the site's agent last published its offer, which is its heartbeat. |
| `site_tunnel_connected` | gauge | `site` | 1 if the site's tunnel is open to this hub replica. |
| `tunnels_connected` | gauge | | Tunnels open to this hub replica. |
| `site_users` | gauge | `site` | People with access to the site as its users. What each may launch is on the site's Access tab. |
| `sessions` | gauge | `site`, `state`, `template` | Session work orders by state: queued, delivered, running, stopped, failed. Stopped and failed are all-time totals. |
| `work_orders_outstanding` | gauge | `site`, `type`, `state` | Orders the site hasn't finished: queued or delivered. |
| `work_order_oldest_queued_seconds` | gauge | `site` | Age of the oldest order the site hasn't pulled yet. A site that stays above a minute isn't pulling. |
| `join_requests_pending` | gauge | | Clusters waiting for a pool operator's approval. |
| `join_codes_pending` | gauge | | Join codes no one has entered at `/join` yet. |
| `invitations_open` | gauge | | Invitations not yet used, revoked or expired. |
| `hosting_requests_pending`, `access_requests_pending` | gauge | | Requests waiting for an operator or a site admin. |
| `pending_access_grants` | gauge | | Access granted by email to people who haven't signed in yet. |
| `people`, `people_suspended`, `operators`, `members` | gauge | | People known to the hub, and their roles. |
| `people_signed_in` | gauge | `window` (1h, 24h, 7d) | People who signed in within the window. |
| `people_online` | gauge | | People who used the console or the launch pages in the last 15 minutes. |
| `console_sessions` | gauge | | Unexpired sign-ins. |
| `templates` | gauge | `source` | Templates active sites host: `site` (in their chart values) or `console` (added by their admins in the hub). |
| `template_bans` | gauge | | Templates and image repositories the pool's operators banned. |
| `db_connections` | gauge | `state` | The hub's Postgres pool, by state: acquired, idle, constructing. These five `db_*` metrics come from the pool itself, not from queries. |
| `db_max_connections` | gauge | | |
| `db_acquires_total`, `db_empty_acquires_total`, `db_canceled_acquires_total` | counter | | Connection acquires. An empty acquire had to wait. |
| `db_acquire_wait_seconds_total` | counter | | Time spent waiting for a connection. |

**Events:**

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `audit_events_total` | counter | `action`, `alert` | Every audit record: sign-ins (`console.login`, `console.login-denied`), invitations, join approvals and rejections, access changes, template changes, work orders and emails. See the console's Audit log for the full list of actions. |
| `work_orders_created_total` | counter | `site`, `type` | Launches (`session.v1`) and stops (`session-stop.v1`). |
| `work_order_reports_total` | counter | `site`, `type`, `state` | Statuses sites reported: running, stopped, failed. |
| `session_start_seconds` | histogram | `site` | Time from a launch to the site reporting the session running. |
| `tunnel_connections_total` | counter | `site` | Tunnels opened. Reconnects count again. |
| `tunnel_streams_total` | counter | `site`, `result` | Connections to sessions through a tunnel: ok, no_tunnel, refused, error. |
| `tunnel_forwarded_total` | counter | `site`, `result` | Connections to sessions this replica opened through the replica that holds the site's tunnel: ok, no_tunnel (no replica holds one), error. The other replica counts them in `tunnel_streams_total` too. |
| `tunnel_streams_open` | gauge | | Connections to sessions open now through tunnels to this replica. |
| `session_requests_total` | counter | `outcome` | Requests to the sessions host: proxied, closed (an open connection, such as a WebSocket, closed because its owner signed out, their console login idled out or ended, or the session stopped; checked every 10s), authorize (sent to the console to prove the owner's login), signed_in, link_expired (a code that's spent, expired, or presented without its browser's state), not_signed_in (a non-page request without a session cookie), not_found, ended, unreachable, no_tunnel, cross_origin (a WebSocket or a change from a page on another origin, refused), bad_path (an escaped `/`, `\` or `.`, a dot segment, or a service worker script from outside its session's path, refused), error. |
| `sweep_errors_total` | counter | | Failed runs of the hub's periodic work: cleanup, applying maintenance windows, and keeping sessions DNS records. |

With several hub replicas, a site has a tunnel to one of them, so
`site_tunnel_connected` and `tunnels_connected` are per replica: use
`max by (site)` for the first and `sum` for the second. The database metrics are the same on every replica.

### Product services (`public_pool_services_*`)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `http_requests_total` | counter | `route`, `method`, `code` | Requests to `/app` and `/api/v1`. `route` is the path template. |
| `http_request_duration_seconds` | histogram | `route`, `method` | |
| `http_requests_in_flight` | gauge | | |
| `hub_requests_total` | counter | `op`, `code` | Calls to the hub's internal API: resolve, offers, sessions, order, create_order, usage. `code` is `error` when there was no response. |
| `hub_request_duration_seconds` | histogram | `op` | |
| `launches_total` | counter | `result` | Launches asked for: started, refused (not allowed or not available), limit (over a limit), hub_error. |
| `stops_total` | counter | `result` | Stops asked for, with the same results. |

### Site agent (`public_pool_agent_*`)

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `joined` | gauge | | 1 once a pool operator has approved the site. 0 while it waits for approval. |
| `hub_requests_total` | counter | `op` (offer, pull, status), `code` | Calls to the hub. `code` is `error` when there was no response. |
| `hub_request_duration_seconds` | histogram | `op` | |
| `offer_published_timestamp_seconds` | gauge | | When the hub last accepted the site's offer. |
| `offer_phase` | gauge | `phase` | 1 for the phase in the last published offer. |
| `tunnel_up` | gauge | | 1 while the tunnel to the hub is open. |
| `tunnel_connects_total` | counter | `result` | Tunnel connection attempts: ok, error. |
| `tunnel_streams_total` | counter | `result` | Connections the hub asked for: ok, unknown_route, unreachable, bad_request. |
| `tunnel_streams_open` | gauge | | |
| `work_orders_in_flight` | gauge | | Orders being carried out now. |
| `work_orders_total` | counter | `type`, `state` | Orders carried out, by resulting state. |
| `work_order_duration_seconds` | histogram | `type`, `state` | Time to carry out an order. For a launch, this runs until the session is ready or has failed. |
| `work_order_status_lost_total` | counter | | Statuses the hub never received after every retry. |
| `work_orders_refused_total` | counter | | Orders dropped before running: unsigned, signed by an untrusted key, for another site, expired, or without a valid sign-in. Should stay 0; alert on any increase. |
| `site_key_rotations_total` | counter | | Site key versions registered with the hub after OpenBao rotated the key. |
| `sessions_ended_total` | counter | `reason` | Sessions this site ended on its own or found ended: `IdleTimeout`, `MaxLifetime`, `Exited`. |
| `hub_keys_pending` | gauge | | Hub signing keys announced to this site and still in their 7-day announcement window. The hub rotates weekly by default, so 1 is normal; alert on a rise your pool's operators didn't plan, which a compromised hub announcing its own key would cause. |
| `preflight_check` | gauge | `check`, `severity`, `status` | 1 for each check's status in the last run: Pass, Fail, Skipped, NotApplicable. |
| `preflight_phase` | gauge | `phase` | 1 for the phase from the last run. |
| `preflight_last_run_timestamp_seconds`, `preflight_duration_seconds` | gauge | | |
| `preflight_runs_total` | counter | `result` | ok means the run produced a report, whatever the checks found. error means it couldn't run. |

## Example alerts

These are starting points; tune the thresholds to your pool.

```yaml
groups:
  - name: public-pool
    rules:
      - alert: PublicPoolHubDatabaseDown
        expr: public_pool_hub_database_up == 0
        for: 5m
      - alert: PublicPoolSiteUnreachable
        expr: public_pool_hub_site_health{health="Unreachable"} == 1
        for: 10m
      - alert: PublicPoolSiteNotReady
        expr: public_pool_hub_site_health{health="NotReady"} == 1
        for: 30m
      - alert: PublicPoolSiteNotPulling
        expr: public_pool_hub_work_order_oldest_queued_seconds > 300
      - alert: PublicPoolJoinWaiting   # someone is waiting on an operator
        expr: public_pool_hub_join_requests_pending > 0
        for: 1d
      - alert: PublicPoolSessionsFailing
        expr: sum by (site) (increase(public_pool_hub_work_order_reports_total{type="session.v1",state="failed"}[1h])) > 3
      - alert: PublicPoolSecurityAlert   # the console's alert banner
        expr: increase(public_pool_hub_audit_events_total{alert="true"}[15m]) > 0
      - alert: PublicPoolAgentTunnelDown   # on the site's Prometheus
        expr: public_pool_agent_joined == 1 and public_pool_agent_tunnel_up == 0
        for: 10m
```
