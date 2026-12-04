# ADR-0001: Engine/product boundary and naming

- **Status:** Accepted (naming, boundary rules). API group domain ownership is still an open item.
- **Date:** 2026-11-16
- **Deciders:** project lead
- **Related:** docs/architecture.md §2, ADR-0006, ADR-0010

## Context

Public Pool has two kinds of machinery:

1. Generic "pool of Kubernetes clusters" machinery: enrollment, site
   credentials, offers, signed work orders, placement, status, the hub tunnel.
   Nothing in it is specific to research.
2. Research-specific features: CILogon/ACCESS login, the dataset catalog,
   pool→POSIX identity mapping, interactive sessions, user environment profiles.

The generic part could be reused by others, for example a GPU pool or a
teaching pool. That only stays true if the generic part never depends on the
research part.

## Decision drivers

- Reusability of the engine without dragging research concepts along.
- A boundary that can be checked mechanically, not just by convention.
- One name to explain to funders, sites, and users.
- Minimal ceremony while the project has one primary maintainer.

## Options

### Naming

- **A. Separate engine brand** (a second project name for `engine/`).
  - Pros: clearer for outside reuse.
  - Cons: two names to explain, two sets of docs, premature before anyone else uses it.
- **B. "Public Pool" everywhere.** `engine/` is "the Public Pool engine".
  - Pros: one name, simpler docs and pitch. Can split later if adoption warrants.
  - Cons: outside reusers see "research" in group names and binaries.

### Boundary enforcement

- **A. Separate Go modules** for `engine/` and `product/`.
  - Pros: compiler-enforced.
  - Cons: multi-module overhead (replace directives, versioning) for a tiny team.
- **B. Single module + lint rule** (`depguard`: no `engine/**` import of `product/**`), checked in CI.
  - Pros: simple, still enforced.
  - Cons: enforcement depends on CI being green.

## Decision

- **Naming: B.** The name is "Public Pool" across the board. There is no separate engine brand.
  - Binaries: `public-pool-hub`, `public-pool-agent` (`run|join|preflight`), `public-pool` (operator CLI), `public-pool-auth-proxy`.
  - Images: `ghcr.io/gin-g/public-pool-{hub,services,portal,agent,auth-proxy,terminal,code-server}`.
- **Enforcement: B.** One Go module, `github.com/Gin-G/public-pool-src`, with a `depguard` rule in CI.
  - Python hub services live only under `product/` (package `public_pool`, `product/pyproject.toml`). They call the engine **only through its HTTP API** (`engine/api/openapi.yaml`), never through shared code.
- **CRD API groups:**
  - `engine.public-pool.io/v1alpha1`: `SiteOffer`, `WorkOrder`.
  - `public-pool.io/v1alpha1`: `Session`, `UserEnvironment`, `DatasetMount`, and the `StaticIdentityMap` config kind.

### Boundary rules

1. `engine/` never imports `product/`. Product code plugs into engine extension points:
   - work-order payload types (`session.v1`, `session-stop.v1`)
   - placement filters (data locality, identity eligibility)
   - preflight checks
   - published-resource kinds (`datasets`) carried by the engine's generic `publishResources` channel
2. Engine APIs, CRDs, and docs contain no research vocabulary (dataset, CILogon, UID, session). The payloads are opaque to the engine.
3. Engine types that product code extends are versioned interfaces in `engine/` (Go) or API schemas in `engine/api/openapi.yaml`.
4. The audit log and the signing keys are engine concerns. Pilot metrics are product concerns built on engine events.
5. Shipped binaries that combine engine and product code (`public-pool-agent`, `public-pool`, `public-pool-hub`) have their `main` packages in a top-level `cmd/`. `cmd/` may import both; it holds wiring only, no logic. Libraries stay in `engine/` and `product/`. A reuser builds their own `cmd/` against `engine/`.

## Consequences

- Outside reusers inherit `public-pool` names. Revisit with a rename ADR if an external adopter appears.
- CI must include the depguard check. Any exception needs an ADR.
- Splitting into separate modules later stays mechanical, because the import rule already holds.

## Open questions / TODO(verify)

- [ ] **Domain ownership:** `public-pool.io` is not known to be owned by the project. Before any `v1beta1` CRD, either register it or move to a group under a domain the project controls. Renaming CRD groups after release requires migration, so do this before Phase 3.
- [ ] Should the extension points be compiled-in Go interfaces only, or also allow out-of-process plugins? Default: compiled-in only until there is a second product.

## Links

- docs/architecture.md §2
- ADR-0006 (languages)
