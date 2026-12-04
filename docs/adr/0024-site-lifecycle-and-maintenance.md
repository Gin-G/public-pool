# ADR-0024: Site lifecycle: maintenance windows (notice, cordon, drain), remove, delete

- **Status:** Accepted (2026-11-20). Hub side implemented; the agent side (local drain, `public-pool-agent leave`) is **(design)**.
- **Date:** 2026-11-20
- **Deciders:** project lead
- **Related:** ADR-0002 (enrollment; `suspendSite`, `revokeSite`, `leavePool`),
  ADR-0014 (site admins), ADR-0017 (roles), ADR-0023 (signed stop orders),
  [site-enrollment.md](https://github.com/Gin-G/public-pool/blob/main/docs/site-enrollment.md),
  [authz-matrix.md](../security/authz-matrix.md)

## Context

Joining was built (ADR-0014, ADR-0015), but nothing took a site back out.
The docs described `suspendSite`, `revokeSite`, `leavePool`, a
`public-pool site suspend` CLI and a site-side `policy.drain`. None of it
existed: the CLI was a stub, the operations were only in the OpenAPI spec, and
the agent never read `policy.drain`. The only way out was uninstalling the
chart, and the hub then showed the site as Unreachable forever.

The project lead asked for:

- a graceful way for a pool operator, or a site admin for their own site, to
  take a site out, modeled on Kubernetes' cordon / drain / delete;
- a way to warn people ahead of time ("this site/hub goes down in 5
  minutes"): a message operators and site admins enter in a Maintenance tab,
  with a start (0 = now, or a time) and a time limit, where scheduling a
  cordon puts the message up by itself;
- no iframes around sessions: the warning shows on hub pages.

## Decision drivers

- A site's admins decide about their own cluster (sovereignty), without
  waiting for an operator.
- Operators can act on any site, and site admins can't undo an operator's
  decision.
- Hub↔site stays outbound-only: the hub never reaches into the site; drained
  sessions get the same signed `session-stop.v1` orders as any stop.
- People get warned before their sessions are affected.
- One mechanism for "warn", "no new sessions" and "stop sessions", not three.

## Options

### Option A: separate cordon, drain and notice controls

Cordon and drain as site states, with notices as a separate feature.

- **Pros:** maps one-to-one onto kubectl verbs.
- **Cons:** two sources of truth (a cordon flag and a notice that says so),
  and scheduling one means scheduling the other.

### Option B: maintenance windows carry the action (chosen)

A **maintenance window** has a message, a start (now or later), an optional
end, and an action: `notice`, `cordon` or `drain`. A site is cordoned exactly
while a `cordon` or `drain` window is in force. Ending the window uncordons it.

- **Pros:** one record does the warning and the action. "Cordon now" is a
  window that starts now with no end. A scheduled cordon shows its message
  from the moment it's scheduled.
- **Cons:** "cordon" isn't a field on the site; the hub works it out from
  the windows (one indexed query).

## Decision

Option B, plus remove and delete:

| Step | k8s analogue | What happens | Undo | Who |
|---|---|---|---|---|
| **Notice** window | — | A message on every hub page (console and launch pages) for people it concerns, from scheduling until it ends | End or cancel it | Operators (one site, or the whole pool); a site's admins (their site) |
| **Cordon** window | `kubectl cordon` | From its start, no new sessions at the site (the hub refuses `session.v1` orders; stop orders still go). The agent stays connected; running sessions keep going | End it | Operators; the site's admins |
| **Drain** window | `kubectl drain` | Cordon, and at its start the hub sends signed `session-stop.v1` orders (reason `Maintenance`) for every live session at the site | End it (stopped sessions stay stopped) | Operators; the site's admins |
| **Remove** | `kubectl delete node` | Site state `left`: its agent can't authenticate, nobody can launch, its open windows end. Refused while sessions are live unless forced; forcing marks them stopped at the hub (the site can no longer be told). Then uninstall the release | A new invitation and approval (the name is reused) | Operators; the site's admins |
| **Delete** | — | Forget the site: access lists, apps, sizes, networks, limits, windows and session history. The audit log keeps everything. Frees the name | None | Operators only, after remove |

Rules:

- Windows have a start (`0` minutes or empty = now, minutes from now, or a
  UTC date and time) and an end (a duration, a UTC date and time, or none:
  until someone ends it). Scheduling up to a year ahead.
- **Pool-wide windows** (no site) are operators-only and notices only, for
  example before a hub upgrade. Cordon and drain are per site.
- A window **an operator set can't be ended by the site's admins.** The
  reverse is allowed: operators can end any window.
- **Who sees a notice:** pool-wide ones, everyone signed in; a site's,
  everyone who may launch at or manage that site, and all operators.
- **Email:** when the hub can send email, people with live sessions at the
  site (anywhere, for a pool-wide notice) get one when the window is
  scheduled. Best effort.
- **The launch pages** show a cordoned site as "Closed for maintenance" and
  warn about upcoming windows on the site's page and the app's page.
- A hub loop (every 15 s, safe on several replicas) starts windows (drain:
  sends the stop orders) and ends windows whose end has passed. Launches
  check the windows themselves, so a cordon applies at its start time even
  before the loop runs.
- Every step is audited (`maintenance.schedule`, `.start`, `.end`,
  `.cancel`; `site.remove` and `site.delete` as alerts) and needs a fresh
  login. Removing or deleting needs the site's name typed to confirm.
- Remove keeps the site's settings and access lists: joining again with a new
  invitation picks them up. Delete is how to start fresh.

Metrics: `public_pool_hub_site_cordoned{site}`; `public_pool_hub_sites`
gains state `left`.

### Not built yet (design)

- **Site-side drain** (`engine.site.policy.drain: true`): the agent would
  publish its offer with `draining` and the hub would treat it as a cordon
  the hub can't lift. The value exists in the chart; the agent doesn't read
  it yet.
- **`public-pool-agent leave`**: the agent side of remove: publish
  `Draining`, wait for sessions to end (or stop them after `--grace`),
  call `leavePool`, delete its credential Secret. Today a site admin removes
  the site in the console, then uninstalls the release.
- **The REST operations** `suspendSite`, `revokeSite`, `leavePool` and the
  `public-pool` CLI: still spec-only. The console does all of the above.
- **An agent told it was removed** still retries with errors until it's
  uninstalled; it should stop and say so.
- **Emails at the start** of a window (only at scheduling today), and
  per-person notification settings.
- The local `hubTrust.distrust` break-glass (ADR-0012) is unrelated and still
  unbuilt.

## Consequences

- `engine.sites.state` gains `left`; `suspended` stays in the schema but is
  unused (cordon is a window, not a state).
- New table `engine.maintenance_windows` (migration `0014`).
- Console: a Maintenance tab on each site's page (schedule, end, remove,
  delete) and on the operator console (all windows, pool-wide notices); a
  banner on every page.
- Internal API: `web-sessions:resolve` returns `notices`; `offers` returns
  `cordoned` and each site's open `maintenance` windows; launches at a
  cordoned site get 409.
- A compromised hub could already stop sessions with stop orders (ADR-0023);
  drains add no new power. A site admin could already uninstall; remove adds
  the graceful path.

## Open questions

- [ ] Should a drain give each session its own grace period after the start
      (e.g. stop at start + N minutes, warning in the session)? Today the
      warning period is the time between scheduling and the start.
- [ ] Notify people in an open session tab (no iframe): browser
      notifications from an open hub tab, or a message through the session's
      own interface. Today: hub pages and email.

## Links

- Kubernetes: [Safely drain a node](https://kubernetes.io/docs/tasks/administer-cluster/safely-drain-node/)
