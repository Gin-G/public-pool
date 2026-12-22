# ADR-0009: Future launch backends: Coder and Open OnDemand adapters

- **Status:** Withdrawn (2026-12-22). The project lead: "We don't need the
  coder and Open OnDemand backends." `native` is the only backend.
- **Date:** 2026-11-16
- **Related:** docs/sessions.md, docs/roadmap.md, ADR-0003, ADR-0004, threat model T-1

## Context

Launch backends are pluggable behind one adapter interface. Phase 0–3 scaffold
only `native`: Public Pool's own session pod (`product/sessions/native/`).
Some sites already run Coder or Open OnDemand (OOD) and may prefer that
Public Pool sessions land there, with their existing auth, accounting, and
HPC integration.

## Decision drivers

- Sites keep sovereignty, including the choice of session platform.
- Work orders stay intent-only (T-1). An adapter turns intent into a backend-specific request **at the site**.
- Identity mapping (ADR-0004) still decides who the session runs as, or the backend's own identity system must be shown to agree.
- Must not expand hub trust (the hub never holds backend admin credentials).

## Adapter interface (sketch)

A site-side Go interface used by the session controller:

```go
Launch(ctx, SessionIntent, SiteIdentity, []ResolvedDataset, EnvRender) (BackendRef, error)
Status(ctx, BackendRef) (Phase, URL, error)
Stop(ctx, BackendRef) error
Capabilities() []Interface
```

Session routing (direct or tunnel, ADR-0003) and session tokens remain
Public Pool's, unless the backend's own auth is used and documented.

## Options

### Coder

- Adapter calls the site's Coder API to create a workspace from a site-defined template, passing dataset and environment parameters.
- **Pros:** mature workspace lifecycle; existing site investment.
- **Cons:** Coder has its own users and auth. Mapping pool identity to Coder users needs design. TODO(verify): Coder's API for creating workspaces on behalf of users, its template parameter model, and license terms for the features required.

### Open OnDemand

- Adapter submits an OOD interactive app.
- **Pros:** standard at HPC centers; native HPC-scheduler integration.
- **Cons:** OOD runs per-user web servers authenticated by the site's own login, and it isn't built around an external API for launching apps on behalf of users. TODO(verify): whether OOD has any supported API for programmatic app launch; otherwise the adapter may only deep-link the user into OOD (no lifecycle control).

### Deep-link only (both)

- The portal offers "Open at site X in Coder/OOD" with a dataset hint. No lifecycle management.
- **Pros:** trivial; no new trust.
- **Cons:** no unified "my sessions", timeouts, or metrics.

## Recommended default

- Keep the adapter interface in Phase 1 code with `native` as the only implementation.
- Revisit in Phase 4 (see roadmap). Start with **deep-link** for OOD, and an **API adapter** for Coder if a participating site asks for it.

## Consequences

- The `Session` CRD carries `spec.backend` (default `native`). The work-order payload doesn't change.
- Pilot metrics must tag sessions by backend.

## Open questions / TODO(verify)

- [ ] Coder and OOD API capabilities and licensing, as above.
- [ ] How backend-managed identities reconcile with the site's identity map.

## Links

- docs/roadmap.md; docs/prior-art.md
