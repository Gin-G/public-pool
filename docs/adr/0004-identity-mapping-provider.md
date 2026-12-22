# ADR-0004: Identity-mapping provider interface and default

- **Status:** Accepted (2026-12-22) as built: `static` and `allocate`. The
  `ldap` and `accountAPI` providers below are dropped: "We don't [need] LDAP
  account mapping or anything like that."
- **Date:** 2026-11-16
- **Related:** docs/identity-mapping.md, threat model T-6, ADR-0005

## Context

Each site maps a pool identity (CILogon `sub`, plus the login claims the site
is allowed to see) to a site POSIX identity:
`{username, uid, gid, supplementalGroups, home?}`. That identity sets
`runAsUser`, `runAsGroup`, and `supplementalGroups`, and decides which datasets
(`public` / `group:<name>`) the user may mount.

Mapping runs **only at the site**, inside the agent's Go controllers. The hub
never stores UIDs. See `docs/identity-mapping.md` for the full pipeline and
failure modes (F1–F11).

This ADR covers:

1. the provider interface
2. which providers ship and which is the default
3. how names are made consistent inside containers (`/etc/passwd` and `/etc/group`)

## Decision drivers

- Correctness over convenience. Fail closed (T-6).
- Phase 1 needs zero external infrastructure (homelab, kind, Codespaces).
- Phase 3 (production HPC sites) needs a real directory lookup.
- Auditable: every session records the provider and map version.
- Works with arbitrary user images (environment profiles).

## Options

### Interface shape

- **A. Compiled-in Go interface** in `product/identity/`:
  - `Resolve(ctx, poolIdentity, loginClaims) (SiteIdentity, error)`
  - `Health(ctx) error`
  - `Version() string`
  - errors: `ErrUnmapped`, `ErrInvalid`, `ErrProviderUnavailable`
  - Pros: simple, fast, typed.
  - Cons: new providers need a rebuild.
- **B. Out-of-process** (gRPC or HTTP webhook) providers.
  - Pros: sites write providers in any language.
  - Cons: more moving parts, another trust boundary.
- **C. A with one built-in `accountAPI` provider** that calls a site HTTPS endpoint.
  - Covers B's use case without a plugin system.

### Providers

| Provider | Pros | Cons |
|---|---|---|
| `static` (YAML in a ConfigMap or Secret, kind `StaticIdentityMap`) | No infrastructure; easy to review; versioned | Manual; doesn't scale beyond tens of users |
| `ldap` (SSSD-compatible attributes) | Matches how HPC centers already store POSIX identity | Needs a site rule to get from pool identity to directory entry. TODO(verify) which attribute (if any) holds an ACCESS username at a given HPC center. |
| `accountAPI` | Sites with an account portal integrate directly | Request/response schema to design and version |
| `allocate` (added with ADR-0017; implemented) | No map to edit: a stable uid per person from a site-set range, stored at the site | Only for sites without real POSIX accounts for their users; uids mean nothing outside the site; no supplementary groups. [identity-mapping §4.5](../identity-mapping.md) |

### Name consistency in containers

- **N1. `nss_wrapper`** (`LD_PRELOAD` with generated passwd/group files).
  - Pros: no writes to `/etc`.
  - Cons: depends on the image having it; `LD_PRELOAD` is fragile with static binaries.
- **N2. Init step writes `/etc/passwd` and `/etc/group`** into a writable copy that is mounted over the originals (emptyDir + subPath).
  - Pros: works with most images, nothing preloaded.
  - Cons: overrides image entries; subPath mounts don't update live.
- **N3. Images built with no user entries plus a projected file.** Only works for our own base images.

## Recommended default

- **Interface: C.** A compiled-in Go interface, plus a built-in `accountAPI` provider. No plugin system until someone needs one.
- **Providers: `static` is the Phase 1 default and the only one implemented in Phase 1.** `ldap` comes in Phase 3, designed with the first production HPC site. `accountAPI` is specified here, implemented on demand.
- **Names: N2** (init step writes passwd and group overlays), with base images in `product/images/base/` designed for it. Fall back to N1 if N2 breaks an interface (re-check for the desktop interface, ADR-0007).
- **Validation is shared across providers:**
  - UID ≥ `uidFloor` (default 1000), never 0
  - unique `sub`, unique UID unless `sharedUID` and `allowSharedUID`
  - every GID resolvable
  - a `version` string
- **Caching:** a short TTL (`identityMapping.cacheTTL`, default 5m). Provider outages fail closed for new sessions only.

## Consequences

- `public-pool identity resolve <sub> --site <site>`: an admin dry-run that shows exactly what a session would run as (T-6 mitigation). It runs on the site side through the agent; the hub never sees the result.
- Every session's site audit record includes `{sub, uid, gid, groups, provider, version}`.
- Preflight calls `Health()` and validates the static map.
- `publicIdentity` (shared UID for public datasets) stays opt-in and off by default.

## Open questions / TODO(verify)

- [ ] Which login claims a site may receive from the hub (identity-mapping Q3). Needed by `ldap`. Depends on what CILogon actually releases for ACCESS (ADR-0005).
- [ ] Whether a site may map multiple `sub`s to one person (account linking, Q2). TODO(verify) CILogon linking behavior.
- [ ] `supplementalGroupsPolicy: Strict`: TODO(verify) the Kubernetes version and maturity, and runtime support (containerd/CRI-O versions). Preflight must detect it.
- [ ] Should the static map default to a Secret rather than a ConfigMap (Q5)?

## Links

- docs/identity-mapping.md; docs/security/threat-model.md T-6
