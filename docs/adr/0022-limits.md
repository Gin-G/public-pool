# ADR-0022: Limits on what people may use

- **Status:** Accepted (2026-11-19). Choices by the project lead:
  - limits first, then usage and capacity stats;
  - conservative defaults.
- **Date:** 2026-11-19
- **Deciders:** project lead
- **Related:** ADR-0017 (people and roles), ADR-0021 (sizes), docs/metrics.md

## Context

The only cap was a site's `maxSessionsPerUser`, enforced by a pod quota in
each session namespace. Operators and site admins had no way to:

- limit what one person may use;
- keep GPUs for some people;
- cap a site's total use.

Later, CILogon allocations will say what people may use.

## Decision

Limits cap concurrent **sessions**, and the total **CPU**, **memory** and
**GPUs** of a person's live sessions (queued, starting, or running). There
are three scopes:

| Scope | Set by | Applies to |
|---|---|---|
| `pool` | operators (Operator console → Limits) | one person across every site together; a default for everyone plus per-person rows |
| `site` | the site's admins and operators (site page) | one person at that site; a default plus per-person rows |
| `site-total` | the site's admins and operators (site page) | everyone together at that site |

- A person's own row replaces the default for that scope; it isn't added to
  it. Blank fields mean no limit.
- **Conservative defaults** apply at a site with no `site` default:
  - the site's own `maxSessionsPerUser` sessions per person (2 if the site
    doesn't say);
  - **no GPUs**.

  To let people use GPU sizes, a site admin raises the GPU limit, for them or
  as the default.
- **Enforcement at launch:**
  - the hub records each session's resources in its work order (from its
    size) and adds up the live ones;
  - it refuses a launch that would break any limit, naming it, e.g. "Not
    launched: your limit at test-pool: 2 sessions at a time.";
  - the check and the order it admits happen under one lock, so two launches
    at once can't both slip under a limit (one hub replica);
  - the site's pod quota per namespace (`maxSessionsPerUser`) still applies as
    the site's own cap.
- Every change is audited and needs a recent sign-in. The services count
  refusals as `launches_total{result="limit"}`.
- **CILogon later:** allocations become per-person `pool` (or `site`) rows,
  written by a sync instead of by hand.

## Consequences

- Sessions started before this have no recorded resources: they count as
  sessions, not as CPU, memory or GPUs.
- With more than one hub replica, the lock would have to move into the
  database (an advisory lock per person).

## Usage and capacity in the console

- **Site page** (its Overview tab; limits on the Limits tab):
  - gauges for CPU, memory, GPUs and sessions: what's in use now against
    what the site can hold (below);
  - who is using it;
  - what the site's Ready, schedulable nodes can hold. The agent reports
    the nodes' allocatable CPU, memory and GPUs in its offer. That needs
    read-only access to Nodes, which `engine.site.capacity.reportNodes`
    (default on) grants; a site can turn it off.
- **Pool tab:** each site as a tile with the same gauges, opening its site
  page.
- **Launch page:** each site the person may launch at as a tile with the
  same gauges (totals from the internal API `listOffers`, never who), opening
  the site's launch page (`/app/sites/<site>`): its apps, its gauges and
  nodes, and the person's own use against their limits there (internal API
  `getUsage`). Apps open `/app/apps/<template>`, where each site offering the
  app shows its load next to its sizes. Pool-wide use against pool limits is on
  the launch page when pool limits apply.

The gauges measure CPU, memory and GPUs against what the nodes hold, or, when
a site doesn't report its nodes, against the site's limit for everyone
together; sessions only against that limit. With neither, a gauge shows the
use and "no cap".

Capacity is shared with anything else the cluster runs, so it's an upper
bound, not what's free.
