# ADR-0036: Public Pool is its own product

- **Status:** Accepted (project lead, 2026-12-21)
- **Date:** 2026-12-21
- **Deciders:** project lead
- **Related:** ADR-0001 (engine and product), ADR-0014 (OIDC sign-in),
  ADR-0017 (roles and site access), ADR-0030 (the hub can't widen access),
  ADR-0034 (sites own their templates), ADR-0037 (approvals per template)

## Context

This code began as Research Pool: researchers signing in through CILogon and
ACCESS to work next to large datasets at research institutions. ADR-0034
moved the templates to a general audience, but the README, the architecture,
the guides, the API's role names and the chart's defaults still described
Research Pool.

The project lead (2026-12-21): Public Pool is "a public version of the same
concept. Connecting remote k8s clusters together for remote workloads with
OIDC integration to control who can access what."

## Decision

### 1. What Public Pool is

Public Pool connects Kubernetes clusters in different places, run by
different people, into one pool, and runs remote workloads on them. OIDC
sign-in, roles at the hub, and each site's own policy control who can use
what. Three things define it:

- **Remote clusters, connected outbound only.** Any conformant cluster can be
  a site: a homelab node, a cloud cluster, an organization's cluster.
- **Remote workloads.** Today these are interactive sessions reached in the
  browser: VS Code, a terminal, a desktop, or any web app a site hosts.
  **Batch jobs are out of scope** (project lead, 2026-12-21).
- **Any OIDC provider.** Access follows the person's sign-in: the hub decides
  who may use which site, and each site checks the sign-in itself and has the
  last word.

"Public" is the audience, not the door. Joining as a site still takes an
invitation, a confirmed code and an operator's approval (ADR-0014), and
people still need to be let in (ADR-0017). A pool open to strangers needs
the work listed in [`docs/roadmap.md`](../roadmap.md) first.

### 2. Words

- The person who launches a session is a **user**. "Researcher" is gone from
  the guides, the UI and the API: the role in the OpenAPI specs and the
  authorization matrix is `user`.
- Older ADRs keep their words; they record what was decided and why. Where
  one says "researcher", read "user"; where one says "CILogon in production",
  read "the pool's OIDC provider".
- The prefix is `pp` (`PP_*` variables, `pp-s-` namespaces, `__Secure-pp_*`
  cookies, the `pp` release name in examples). It was `rp`, from Research
  Pool, and was changed everywhere at once, before the first release. Older
  ADRs and applied migrations keep `rp`.

### 3. The chart's default is generic OIDC

`publicPool.auth.provider` defaults to `oidc`, and a hub must name its
`issuer`. Before, a hub that named no issuer silently used CILogon's.
`cilogon` stays as a shorthand for that issuer. `accessIdP` defaults to
`false`; nothing reads it. The project lead: "generic OIDC makes sense and
tends to be the industry standard".

### 4. Designs carried over from Research Pool

**Dropped** (project lead, 2026-12-21: "Drop the dataset, profile, and
allocations design"). None of it was built. The guides, CRDs, API operations,
chart values and examples for these are gone:

- the dataset catalog and mounts, and placement by dataset (ADR-0008);
- user environment profiles: a git-based image, packages and dotfiles;
- allocations read at login (ADR-0005).

In their place, a site's admins approve each person for specific templates and
sizes (ADR-0037).

**Kept as designs**, not built and not scheduled, marked **(design)**:

- portable workspaces: files that follow a person between sites (ADR-0025),
  without the git-based profile;
- `ldap` and `accountAPI` identity mapping (ADR-0004), and home mounts;
- Coder and Open OnDemand backends (ADR-0009).

Mapping people to a site's own POSIX accounts (`static`) is built and stays.
Sites whose users have no accounts there use `allocate`, and the example
values for a single-node pool now do.

## Consequences

- **Breaking for a hub that relied on the CILogon default:** it now fails to
  render until it sets `provider: cilogon`, or `issuer`. There is no release
  yet, so only installs from a checkout are affected.
- **Breaking for an installed pool:** the `pp` rename changes environment
  variables, cookies, headers, namespace names and labels. A development
  install must be uninstalled and installed again, and Codespaces secrets
  named `RP_*` renamed to `PP_*`. Everyone signs in again.
- The role rename touches only the specs, the matrix and the CI check that
  compares them. No handler used the name.
- Research Pool goes its own way. Fixes to code the two share are carried
  over by hand.

## Open questions

- [ ] Do the designs still kept in §4 have a place in Public Pool?

## Links

- `docs/architecture.md`, `docs/roadmap.md`
