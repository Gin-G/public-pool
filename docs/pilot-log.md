# Pilot log

> Status: **template.** Fill in as sites join. The hub records most of these
> automatically from day one (`publicPool.pilotMetrics.enabled: true`), so the
> evidence exists when a funding proposal needs it. No proposal content lives
> here.

## How the data is collected

| Metric | Recorded by | Source event |
|---|---|---|
| Install → first session, per site | Hub | Time from the site's `startDeviceEnrollment` (the closest proxy for "installed") and from `approveSite`, to the first `Running` session at that site. The admin also notes the actual install start time in the per-site table, because the hub can't see it. |
| Sites, organizations | Hub | Site records (organization is captured at `createInvitation`). |
| Datasets published (count, total size) | Hub | Latest `publishResources(datasets)` per site, using `size`. |
| Sessions launched | Hub | `launchSession` + `reportWorkOrderStatus` |
| Session length | Hub | `Running` → `Stopped`/`Lost` timestamps |
| Failure causes | Site → hub | Reason codes only: preflight check IDs (`PF-…`) and session reasons (`unmapped`, `dataset-denied`, `idmap-mismatch`, `provider-unavailable`, `image-pull`, `mount-failed`, `quota-exceeded`, `env-incompatible`, …) |
| Interfaces used | Hub | Session spec |

Exported with `getPilotMetrics` (pool operator; site admins see their own site).
Metrics carry **no** UIDs, paths, or dataset mount details. Per-user data is
aggregated (counts of distinct users), not listed.

## Summary (update monthly)

| Month | Sites | Orgs | Datasets | Data size | Sessions | Distinct users | Median session length | Median install→first session |
|---|---|---|---|---|---|---|---|---|
| YYYY-MM | | | | | | | | |

## Per-site log

| Site | Org | Phase | Install start (admin-reported) | Join requested | Approved | First session | Install→first session | Cluster type (fresh/brownfield) | Ingress mode | Notes |
|---|---|---|---|---|---|---|---|---|---|---|
| example-site | Example University | 1 | | | | | | fresh | ingress | |

## Failure causes

| Period | Reason code | Count | Sites affected | Fixed by | Doc/issue |
|---|---|---|---|---|---|
| | `PF-DATASET-OWNER` (idmap) | | | | |
| | `unmapped` | | | | |
| | `PF-NETPOL-ENFORCED` | | | | |

Identity-mapping and preflight failures matter most: they test the claim that
the hard problem is solvable at sites we don't control.

## Quickstart timings (Phase 1+)

Per [quickstart.md](https://github.com/Gin-G/public-pool/blob/main/docs/quickstart.md) step budgets. CI records these on every run;
also record human runs here.

| Date | Who/where | Step 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | Total | Over budget? |
|---|---|---|---|---|---|---|---|---|---|---|---|---|
| | | | | | | | | | | | | |

## Qualitative notes

Short entries: what surprised site admins, what researchers did, what broke.
Date each one.

- YYYY-MM-DD —
