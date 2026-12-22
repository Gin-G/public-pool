# ADR-0030: The hub can't widen who launches, or how much

- **Status:** Accepted (2026-12-01)
- **Date:** 2026-12-01
- **Deciders:** project lead
- **Related:** ADR-0017 (access), ADR-0022 (limits), ADR-0023 §3 (signed
  orders, ID tokens), ADR-0026 (site policy),
  [threat model](../security/threat-model.md) T-1, T-4a

## Context

The pool deploys Kubernetes resources on request, so the question that
matters most is whether anyone can get resources they aren't entitled to:
a launch at a site they have no access to, more sessions than their limit,
or an order that does something other than what they asked.

A review of the launch path (browser → portal → hub internal API → signed
order → agent) found the outside paths closed: the portal checks a CSRF
token and the Origin; only the portal's ServiceAccount reaches the internal
API; the hub launches only for the person whose console cookie came with the
request and only where access grants allow; every order is signed by the
hub's key in OpenBao, addressed to one site, valid 5 minutes and used once;
the site verifies the owner's ID token with the identity provider itself.
A man in the middle can't forge or alter an order (signature), replay one
(single use, expiry), or use someone else's sign-in (the token's subject
must be the order's owner).

It found three gaps:

1. **The launch limit held in one process only.** The check and the order it
   admitted were serialized by a mutex in the hub process; with
   `engine.hub.replicas > 1`, concurrent launches could each pass the check
   and together exceed a person's or a site's limit.
2. **Stop orders carried a payload the caller wrote**, and the hub signed it.
   It names the route the agent stops (within the owner's own namespaces, so
   only another of their sessions), but the hub shouldn't sign what it
   didn't build.
3. **Who may launch at a site was decided by the hub**, unless the site
   listed people in `allowUsers`. The site verifies *who* the person is, but
   took the hub's word that they had access. `requiredClaims` checked only
   that a claim existed, not its value. A compromised hub could launch at
   any site for anyone whose recent sign-in it holds.

## Decision

1. **Launch limits are checked under a database lock.** The limit check runs
   in the transaction that inserts the order, holding a Postgres advisory
   transaction lock (`workorders.WithAdmit`), so no other launch, from any
   hub replica, is checked or inserted in between.
2. **The hub signs only payloads it built.** A stop order's payload is the
   stopped session's route, from the hub's own record of that session,
   whatever the caller sent.
3. **Sites can require entitlements the identity provider asserts:**
   `engine.site.policy.requiredClaimValues`, for each claim a list of
   accepted values (a string claim, or any element of a list claim, must be
   one of them), e.g. `{ isMemberOf: [CO:COU:pool-users] }` from
   CILogon/COmanage. The agent reads them from the ID token it verified
   itself, so a site that sets it no longer depends on the hub for who may
   launch: the identity provider is the authority, and the hub can neither
   forge nor widen it. Launches without them fail with `NotEntitled`. This
   is also how an allocation system (ACCESS, a campus group) becomes
   something a site checks directly, rather than something the hub claims.

The hub's own access grants (ADR-0017) stay: they decide what the console
offers, and are enough for sites that trust the pool's operators. Sites that
don't, set `allowUsers` or `requiredClaimValues`.

## Consequences

- Concurrent launches can't overrun a limit, whatever the number of hub
  replicas (`TestAdmitSerialized` fails without the lock).
- With `requiredClaimValues`, a compromised hub can launch at that site only
  for people the identity provider says belong there, and only while it
  holds their recent sign-in.
- The hub doesn't know a site's `requiredClaimValues` yet, so it may offer a
  site where the launch will then fail `NotEntitled`. Publishing them in the
  site's offer, so the console hides such sites, is follow-up work.
- Still open for a compromised hub (threat model T-1): it chooses which image
  digest an order names, within the site's allowed repositories, unless the
  site pins its versions (ADR-0032); new hub keys now wait a week at each site
  (ADR-0031).
