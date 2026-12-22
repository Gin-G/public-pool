# ADR-0038: Running more than one hub replica

- **Status:** Accepted (2026-12-22: "let's get something in place"). Built:
  Option A, stages 1 to 4, with mutual TLS between replicas instead of a
  token (see [As built](#as-built)). The default is still one replica.
- **Date:** 2026-12-21
- **Deciders:** project lead
- **Related:** ADR-0003 and ADR-0016 (tunnel), ADR-0011 (database), ADR-0023
  (session access, OpenBao), ADR-0028 §5 (network policies), threat model T-1

## Context

The hub is one Deployment with one replica. When its pod or node goes away,
nobody can sign in or launch, and every open session connection drops until
it is back. Sessions themselves keep running at the sites.

It takes less than an overhaul. What the code does today:

| State | Where | With several replicas |
|---|---|---|
| Sign-ins, session access, codes, proof replay cache | Postgres | Works |
| Work orders | Postgres, pulled with `SKIP LOCKED` | Works |
| Launch limits, approvals, stopping sessions | Postgres advisory lock | Works; that lock was written for it |
| Migrations | Postgres advisory lock | Works |
| Maintenance windows, sweeps | Periodic, conditional updates | Works; replicas repeat idle work |
| Session DNS records | Periodic, converges | Works; replicas may race and retry |
| Signing | OpenBao | Works |
| **Site tunnels** | **`tunnel.Registry`, in memory** | **Breaks**: a site's agent is connected to one replica, and a request that lands on another gets "Site not connected" |
| Whether a site is connected (offers, metrics) | The same registry | Wrong on every replica but one |
| Rate limits (join codes, code lookups) | In memory | Weaker: N replicas allow N times as much |
| OIDC discovery, hub keys, metrics | In-memory caches | Works |

So one thing needs building: reaching a tunnel held by another replica. The
default rolling update already runs two hub pods for a moment on every
upgrade, so this gap shows up briefly even at one replica.

## Decision drivers

- Losing one replica costs a reconnect, not an outage.
- Sites keep one outbound connection, and agents already installed keep
  working. Sites upgrade on their own schedule.
- No new way for one component to impersonate another.
- No new service for a small pool to run.

## Options

### Option A: replicas forward to the one that holds the tunnel

A table records which replica holds each site's tunnel, with its pod address
and a heartbeat. A replica asked for a site it doesn't hold opens a stream to
the owner on a new internal listener, and the owner carries on with
`Registry.Dial`.

- **Pros:** no agent change. The change sits behind `Dial` and `Connected`; the
  session proxy, with all its access checks, stays as it is. Any ingress works.
- **Cons:** an extra hop inside the cluster for some requests. A new listener
  that must be authenticated, since it reaches sessions behind their login.

### Option B: every agent connects to every replica

- **Pros:** no forwarding and no extra hop; losing a replica costs nothing.
- **Cons:** agents must learn how many replicas there are and reach each one
  through a load balancer, which balances rather than addresses. N times the
  connections. Every site must upgrade first.

### Option C: the ingress routes each site to one replica

Hash on the site's host name, for browsers and agents alike.

- **Pros:** no hub code.
- **Cons:** depends on the ingress controller, and agents and browsers use
  different host names, so both would have to hash alike. Rebalancing breaks
  live connections, and a cluster's existing ingress may not support it.

### Option D: a message broker or a separate tunnel service

- **Pros:** scales past what a pool needs.
- **Cons:** another stateful service to run, secure and upgrade. The tunnel
  service would itself need A or B to have replicas.

## Decision

**Option A.** In stages, each useful alone:

1. **Ownership.** `engine.site_tunnels(site_name primary key, replica,
   address, generation, seen_at)`. A replica writes its row when a tunnel
   opens, refreshes it every 10 seconds, and deletes it on close only if the
   generation is still its own. A row older than 30 seconds is no owner.
   `Connected` and the offers read this table. When an agent reconnects
   elsewhere, the old owner sees a newer generation and closes its tunnel.
2. **Forwarding.** A `peer` listener on its own port. `Registry.Dial` looks
   locally first, then asks the owner, which only looks locally, so a request
   is never forwarded twice. A failed forward is "Site not connected", as
   today.
3. **Rate limits** in Postgres, or divided by the replica count. The bound on
   pending join codes is in the database already.
4. **Rollout.** A PodDisruptionBudget, spreading across nodes, and draining: a
   replica going away stops being ready, then closes its tunnels so agents
   reconnect elsewhere within seconds.
5. **Raise the default** to 2, and drop the chart's check, once an end-to-end
   test kills the owning replica during a session and the session comes back.

**Security of the peer listener.** Whoever can use it reaches any session's
port without its login, so a NetworkPolicy that admits only hub pods isn't
enough alone: some CNIs don't enforce them. Each call also carries the
caller's projected ServiceAccount token with an audience of its own, checked
by TokenReview as the internal API does, and only the hub's own account is
accepted. The traffic stays between pods in one cluster, which ADR-0027
allows in plain text. TLS between replicas would need certificates the chart
doesn't have today: open.

**What it doesn't fix.** The hub is as available as its database and OpenBao.
Bundled Postgres can run several instances (`bundled.instances`). Bundled
OpenBao runs one, and while it is down nobody can launch, though open sessions
keep working. A pool that needs more uses `openbao.mode: external`. The launch
pages (`services`) hold no state and can get replicas at the same time.

## As built

Where this differs from the plan above, this is what the code does.

- **Two tables** (migration 0022): `engine.hub_replicas`, one row per running
  hub process with its address, certificate fingerprint and last heartbeat,
  and `engine.site_tunnels`, the replica holding each site's tunnel. The
  heartbeat is one row per replica instead of one per site. Generations come
  from a database sequence, so of two tunnels a site opened, every replica
  agrees which is newer.
- **Mutual TLS, no token.** At start, each replica makes a key and a
  self-signed certificate, keeps the key in memory only, and publishes the
  certificate's SHA-256 fingerprint in its row. The caller accepts only the
  fingerprint of the replica it looked up; the listener accepts only that of a
  replica that is alive. So there is nothing to store, distribute or rotate,
  no TokenReview per connection, and no plain text between pods. The trust is
  in the database, where session ownership and sign-ins already live: someone
  who can write to it can already open sessions.
- **`Reachable`** (offers, "Site not connected") asks the database. The tunnel
  metrics stay per replica, and `tunnel_forwarded_total` counts streams
  opened through another one.
- **Rate limits** are token buckets in Postgres (`engine.rate_limits`). If the
  database can't answer, the request is refused.
- **Draining:** on SIGTERM a replica reports not ready, serves 5 more seconds,
  then closes its tunnels and gives up its row. Browser connections through
  it drop, and pages reconnect.
- **The chart** adds a PodDisruptionBudget and a spread across nodes above one
  replica, and gives the launch pages the same number. The peers port is not in
  the Service, and the NetworkPolicy admits only hub pods to it.
- It also works at one replica: an update runs two hub pods for a moment, and
  they now reach each other's tunnels.

## Consequences

- Losing a replica costs its browser connections, and its sites a reconnect.
  A replica that dies without a word is believed for up to 30 seconds, unless
  its sites reconnect elsewhere first, which they do as soon as they notice.
- Threat model T-4a covers the listener between replicas.
- Each replica opens its own database connections, so `max_connections` must
  allow for all of them, plus one more during an update.
- Agents needed no change.

## Open questions

- [ ] Make two the default? It costs a small pool a second hub and launch pod
  for little while it has one node, one Postgres and one OpenBao.
- [ ] TODO(verify): how long common ingress controllers keep WebSockets open
  to a pod that is no longer ready.

## Links

- `engine/hub/tunnel`, `engine/agent/sitelink`, `docs/architecture.md`
