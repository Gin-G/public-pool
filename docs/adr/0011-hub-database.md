# ADR-0011: Hub database: external Postgres vs. bundled operator

- **Status:** Proposed
- **Date:** 2026-11-16
- **Related:** values `engine.hub.database`, `dependencies.postgres`, ADR-0010, threat model T-1

## Context

The hub stores:

- sites, offers, invitations and enrollment state
- the dataset catalog (metadata only)
- environment profile pointers and renders
- sessions and work-order state
- the audit log and pilot metrics

Postgres is the target. The homelab PoC and kind CI need something that works
out of the box. A production hub cluster may already have Postgres options. TODO(verify)
which: CNPG, an external service, or something else.

Chart values (draft): `engine.hub.database.mode: external | bundled`,
`existingSecret` holding a connection `uri`, and `dependencies.postgres.install`
with `operator: cnpg`.

## Decision drivers

- Brownfield default: don't install operators unless asked.
- Homelab and CI need a one-flag database.
- Backups and upgrades are the operator's responsibility and must be documented.
- Audit records must outlive hub pod restarts.

## Options

- **A. External Postgres only.** Pros: cleanest. Cons: raises the bar for the homelab PoC and CI.
- **B. Bundled CloudNativePG operator + Cluster** when `dependencies.postgres.install: true`. Pros: production-grade operator. Cons: installs an operator with cluster-wide CRDs. That's acceptable only as an opt-in. TODO(verify) the CNPG chart version and its CRD footprint.
- **C. Bundled single Postgres StatefulSet** (no operator). Pros: no CRDs; smallest. Cons: we own the upgrade and backup story for it.
- **D. SQLite for hub+site / dev.** Pros: zero dependencies. Cons: a second storage backend to test; not for multi-replica hubs.

## Recommended default

- **Default `mode: external`** (brownfield-safe).
- **`values-fresh.yaml` and the homelab/kind examples: B (CNPG)**, so CI exercises a real operator path, with pinned chart version.
- If CNPG proves too heavy for kind CI time budgets, fall back to **C** for CI only and document it.
- **No SQLite.**
- Schema migrations run as a hub init step, are forward-only, and are versioned in `engine/hub/`.
  - TODO: the Python services share the DB or have their own schema. Recommendation: separate Postgres schemas for `engine` and `product`, with separate DB roles, so a product-service compromise can't rewrite engine enrollment state.

## Consequences

- `docs/pool-operator-guide.md` must cover backups (CNPG backup config or external), restore, and audit retention.
- Separate DB roles per schema is a defense-in-depth item (T-1).
- The quickstart time budget includes the bundled DB becoming ready.

## Open questions / TODO(verify)

- [ ] CNPG chart and operator versions to pin. TODO(verify).
- [ ] Audit log retention defaults and whether the audit log goes to a separate, append-only store.
- [ ] Production hub cluster database availability.

## Links

- charts/public-pool/values.yaml (`engine.hub.database`, `dependencies.postgres`)
