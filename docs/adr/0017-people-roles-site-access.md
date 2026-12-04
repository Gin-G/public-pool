# ADR-0017: People, roles, and site access

- **Status:** Accepted (2026-11-18). Choices by the project lead:
  - operators and a site's admins may both grant access at a site, and a site
    admin's removal is a veto;
  - sites can opt in to allocating uids automatically.
- **Date:** 2026-11-18
- **Deciders:** project lead
- **Related:**
  - ADR-0004 (identity mapping), ADR-0014 (site admins sign in), ADR-0015
    (the hub's own cluster), ADR-0016 (first session slice)
  - docs/identity-mapping.md, docs/security/authz-matrix.md

## Context

Until now the hub had two roles, and neither could be managed in the console:

- **Pool operators** came from `engine.hub.bootstrapOperators`.
- **Site contacts** were the people who confirmed a cluster.

Under `signIn: invited`, nobody else could sign in. Only operators and contacts
could launch sessions: operators everywhere, contacts at their own sites. So:

- There was no way to let a researcher use a site.
- A second operator meant a `helm upgrade`.
- There was no way to shut someone out.
- The launch page gave no reason why a site was missing.

A site also needed a hand-edited identity map (sub → uid) before anyone could
launch there. That is the right choice for sites with real POSIX accounts, and
a wall for a homelab or a cloud site with none.

CILogon (later) will bring federated identities and group claims. Roles managed
here should still work then, and should be able to attach to groups.

## Decision

### Roles

| Scope | Role | May |
|---|---|---|
| Hub | **Operator** (one or more) | Everything in the operator console. Manage people and hub roles. Launch at, and grant access at, any site, except where a site admin vetoed it. |
| Hub | **Member** | Sign in. Ask sites for access. |
| Hub | **Suspended** (a state, not a role) | Nothing. Their roles are kept, so restoring them brings everything back. |
| Site | **Site admin** (formerly "contact"; same table) | Launch at the site. Manage who may use it: grant, demote, remove, decide access requests. |
| Site | **Site user** | Launch at the site. |

- **Launching** takes a site role there, or being a pool operator: operators
  may launch at every active site by default, with no grant of their own
  (amended 2026-11-19 by the project lead). A site admin can still remove an
  operator from their site (the veto below); the site page lists operators as
  "pool operator, by default".
  - The migration's explicit grants for existing operators are harmless
    duplicates of this default.
- **Sign-in under `invited`** is let in by any of:
  - a role (operator, member, site admin, site user);
  - a pending invitation;
  - pending access;
  - a cluster waiting for approval.

  Suspended people are refused under `open` as well.
- **Operators:**
  - can promote and demote each other;
  - can't demote the last operator;
  - must demote an operator before suspending or removing them;
  - can't suspend or remove themselves.
- **A site's last admin** can only be removed by an operator.

### The site's veto

When a site admin removes someone from their site, it is recorded as a denial.
Until a site admin adds that person back, operators can't grant them access
there. Sites keep sovereignty over their clusters: the pool can't impose users
on them.

### Granting access before a first sign-in

Operators and site admins can name a person by email or by OIDC subject. An
email nobody has signed in with becomes **pending access**:

- It lasts 30 days.
- It is claimed only by a sign-in whose identity provider **verified** that
  email.
- The hub emails the person when email is on (`engine.hub.email`). Otherwise
  the console says to tell them.

### Access requests

Any signed-in person can ask a site for access, with a note. That site's admins
see the request under My sites and on the site's page; operators see it on the
People tab. Approving it makes them a site user.

### Effects are immediate

Roles are read on every request (console, product services, internal API).

- **Suspending or removing access** deletes the person's console sessions,
  session-host cookies and unspent session tokens.
- **Running sessions are stopped:**
  - an order not yet delivered is marked stopped;
  - a delivered or running session gets a `session-stop.v1` order;
  - this uses `workorders.StopAll`.
- **Revoking site access** stops that person's sessions at that site.
- **The internal API enforces access itself.** It refuses `session.v1` orders
  and session tokens for anyone without access, whatever the product services
  decide.

### Console

- **Operator console → People:**
  - add someone by email: a member, and optionally a site user at the sites
    ticked (pending until their first sign-in if they haven't signed in);
  - the list shows each person's role (hub operator, site admin, or member,
    which includes site users), their sites, and when they were last seen,
    with one **Manage access** button;
  - **Manage access** (`/people/access?sub=…`): their role at each site (no
    access, site user, site admin) set one site at a time, make or unmake a
    hub operator, make a member, suspend, restore, or remove all access;
  - pending access;
  - access requests from every site.
- There can be any number of operators, and any number of admins at a site.
- **`/sites/{name}`** (operators and that site's admins), in tabs:
  **Overview** (cluster gauges, nodes, who's using it), **Apps & sizes**,
  **Networks**, **Limits**, and **Access** (who may use the site, give access
  as user or admin, make admin or site user, remove, pending access, access
  requests, and denials). Forms return to their tab.
- **My sites:** sites you can use (with a launch link), sites you look after
  (as gauge tiles like the Pool tab, opening the site's page), and asking for
  access. In the nav only for
  operators and site admins (with **Enter a code**); members get just
  **Launch**, and signing in takes them there. Anyone with an unused
  invitation to host a site lands on My sites instead. The Launch page links
  to My sites for asking a site for access.
- **Quick launch:** anyone may star a launch (app, site and size) on the
  launch pages; it's stored per person in the hub (`engine.favorites`,
  internal API `listFavorites`/`setFavorite`, at most 24). A favorite grants
  nothing: launching it goes through every launch check.

Every change is audited and needs a fresh sign-in, like approvals do.

### Identity at the site: opt-in automatic uids

The hub decides **who may launch**. The site still decides **who a person runs
as**. Sites choose `publicPool.identityMapping.provider`:

- **`static`** (default): the hand-maintained map. Unmapped people are refused
  at the site, even when the hub granted access. For sites with real POSIX
  accounts and POSIX-owned data.
- **`allocate`**: each pool subject gets a stable uid (and gid) from
  `allocate.uidStart`–`uidEnd`, on their first launch. Details:
  - Allocations are stored in a ConfigMap at the site.
  - Uids are never reused.
  - Writes use optimistic concurrency.
  - For sites with no POSIX accounts to match (homelab, cloud).

See docs/identity-mapping.md §4.4–4.5.

## Consequences

- Site admins can let people sign in to the hub by granting them site access.
  This is intentional: sites vouch for their own users. Operators can still
  suspend anyone pool-wide.
- Operators launch everywhere unless a site admin removed them. The launch
  page shows operators every site, and says when a site's admin removed them.
- `contactSites` in the internal API is kept as an alias of `adminSites`.
  `launchSites` is new.

## Later

- **Groups:** grants attached to a CILogon group (`isMemberOf`) as well as to a
  person.
- Expiring grants, and allocation-backed limits per role.
- A site-side deny list for `allocate`, as a local veto that doesn't depend on
  the hub.
