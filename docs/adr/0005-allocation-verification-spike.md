# ADR-0005: Allocation and project verification at login (spike)

- **Status:** Withdrawn (2026-12-21): the project lead dropped the allocation design (ADR-0036 §4). It was a spike, never a decision.
- **Date:** 2026-11-16
- **Related:** docs/identity-mapping.md §5 and Q1, ADR-0004, threat model T-1 (open question 1)

## Context

Several features want to know which projects or allocations a researcher
belongs to:

- the reserved `project:<id>` dataset access rule
- future accounting against allocations (roadmap)
- possibly placement ("sites where your allocation is valid")

The project lead has decided **not to design `project` access until the hub is
connected to CILogon/ACCESS** and we can see what is actually released. Until
then, dataset access rules are only `public` and `group`, and
`values.schema.json` rejects `project`.

We do not know:

- what claims CILogon releases when the ACCESS IdP is used (username? affiliation? anything about allocations?). TODO(verify)
- whether ACCESS offers any API a third party may call to read a user's allocations or project memberships, under what terms, and with what credentials. TODO(verify). **Do not assume one exists.**
- whether sites (e.g. an HPC center) hold their own project→group mappings that would be a better source of truth. TODO(verify)

## Decision drivers

- Evidence over assumptions.
- Sites keep sovereignty: a site's own groups remain authoritative for file access (identity-mapping §5).
- No dependency on a service we have no agreement to use.

## Spike plan

1. Register a test OIDC client with CILogon (needed for Phase 1 anyway). Log in with ACCESS and record exactly which claims and scopes are available. Redact personal data before committing anything.
2. Read the official ACCESS documentation for anything about third-party programmatic access to allocation or project data. Record links and terms of use. Contact ACCESS if unclear. TODO(verify)
3. Ask an HPC center how project membership maps to POSIX groups on the center's shared file system today.
4. Write up findings here and pick an option below.

## Options (to evaluate after the spike)

- **A. No pool-level projects.** Sites express everything as POSIX groups (`group:<name>`).
  - Pros: simplest; matches site sovereignty.
  - Cons: users can't see "datasets for my project" across sites.
- **B. Project membership from IdP claims**, if CILogon/ACCESS releases something usable.
  - Pros: no extra API calls.
  - Cons: depends on what is released; claims may be stale until the next login.
- **C. Project membership from an external API** (ACCESS or other), if one exists and is permitted.
  - Pros: authoritative and current.
  - Cons: availability, terms, and credentials unknown.
- **D. Hub-managed projects** (operators or PIs maintain membership in the hub).
  - Pros: under our control.
  - Cons: duplicates allocation systems; trust issues if the hub is compromised (T-1).

## Recommended default

Until the spike completes: **Option A**. The `project` rule stays reserved and
schema-rejected. Revisit after step 4.

## Consequences

- Phase 1 isn't blocked. Datasets use `public` or `group`.
- The spike's claim inventory also feeds ADR-0004 (which claims providers can use) and the threat-model question about user-attested launches (T-1).

## Open questions / TODO(verify)

- [ ] CILogon claims for the ACCESS IdP.
- [ ] Existence and terms of any ACCESS allocation API.
- [ ] Whether `sub` is stable across a user's linked identities.

## Links

- docs/identity-mapping.md; docs/roadmap.md (accounting against allocations)
