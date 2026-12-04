# ADR-0006: Implementation languages

- **Status:** Accepted (Go + Python). The portal frontend is an open sub-question.
- **Date:** 2026-11-16
- **Deciders:** project lead
- **Related:** ADR-0001

## Context

Public Pool has Kubernetes controllers and agents (site side), a security-
critical engine API (hub side), and research-facing web services (hub side).
The team is small. Contributors from the research computing community are more
likely to know Python. The Kubernetes controller ecosystem (controller-runtime,
client-go, kubebuilder) is Go-first.

## Decision drivers

- Mature Kubernetes controller tooling for the agent and CRDs.
- Single static binaries for the agent and auth proxy (small images, easy to audit).
- Fast iteration on product services (catalog search, portal backend).
- Contributor familiarity in research computing.
- Keep the engine/product boundary (ADR-0001) enforceable.

## Options

- **A. All Go.** One toolchain, but product iteration is slower and less familiar to many research developers.
- **B. All Python** (e.g. kopf for controllers). Familiar, but controller tooling is weaker, and the agent and auth proxy would be heavier to ship.
- **C. Go for engine and site-side code, Python (FastAPI) for hub product services.**

## Decision

**Option C.**

| Component | Language | Location |
|---|---|---|
| Engine hub (enrollment, registry, placement, work orders, tunnel, audit) — `public-pool-hub` | Go | `engine/hub/`, main in `cmd/public-pool-hub/` |
| Site agent (`run`, `join`, `preflight`) — `public-pool-agent` | Go | `engine/agent/`, main in `cmd/public-pool-agent/` |
| Site-side product controllers: sessions/native, identity providers, dataset mounts | Go | `product/sessions/native/`, `product/identity/` (linked into the agent through engine extension points) |
| Session auth proxy — `public-pool-auth-proxy` | Go | `product/sessions/native/` |
| Operator CLI — `public-pool` | Go | `cmd/public-pool/` (ADR-0001 rule 5) |
| Hub product services (auth, datasets, sessions API, environments, pilot metrics) | Python 3.12, FastAPI | `product/services/`, package `public_pool`, `product/pyproject.toml` |
| Portal frontend | **Open** | `product/portal/` |
| Pool operator console (invitations, join requests, approval) | Go, server-rendered `html/template`, no JavaScript; served by `public-pool-hub` on the public listener, OIDC login | `engine/hub/console/` |

- **Go:** single module `github.com/Gin-G/public-pool-src` at the repo root, with depguard enforcing the boundary.
- **Python:** talks to the engine only over `engine/api/openapi.yaml`.

## Consequences

- Two toolchains in CI (Go: lint, test, depguard; Python: ruff, pytest, type checks).
- OpenAPI specs are the contract between Go and Python. CI validates both specs, and generated clients are optional.
- Container images: `public-pool-hub`, `-agent`, `-auth-proxy` (Go, distroless/static); `-services` (Python); `-portal`.

## Open questions / TODO(verify)

- [ ] Portal frontend (researchers). The operator console is decided separately (above, project lead 2026-11-17): it lives beside enrollment in the engine, so a pool runs it without the product services. Options: server-rendered templates with htmx from FastAPI (fewest moving parts), or a SPA (React/Svelte) built into a static image. Recommendation: server-rendered first, since the core flow is a few pages. Decide before Phase 1 portal work.
- [ ] Minimum Go version. Track the latest stable at Phase 1 start; record it in `go.mod`. TODO(verify).
- [ ] Python dependency management tool (uv vs. pip-tools). Pin with a lock file either way.

## Links

- ADR-0001; docs/architecture.md §2
