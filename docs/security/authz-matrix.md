# Authorization matrix

> Status: kept in step with the API specs. The operation IDs match `operationId`s in
> `engine/api/openapi.yaml` and `product/api/openapi.yaml`. Any operation not
> listed here is **denied**. A new operation is denied until it has a row here
> and a test.
>
> **Checked in CI against the specs, not the handlers:**
> [`.github/scripts/check-api-authz.py`](../../.github/scripts/check-api-authz.py)
> fails the build if an OpenAPI operation has no row here, if its roles in the
> spec differ from this table, if it allows `anonymous` without being on the
> allowlist, or if its listener doesn't match its roles. It doesn't look at
> the code: the hub console's form routes (`engine/hub/console`) and the
> portal's `/app/*` pages are in no spec, and many product operations below
> (`getMe`, `listSites`, audit and metrics) have no handler
> yet **(design)**; the portal serves only `/api/v1/sessions*`.

## Roles

| Role | Authenticated by | Scope |
|---|---|---|
| `anonymous` | nothing | — |
| `user` | Portal login (OIDC) | own resources (`sub`) |
| `site-admin` | Console login (OIDC). Holds invitations addressed to them; becomes a site's admin when the cluster they confirmed is approved (ADR-0014). Decides who may use their site, and which templates at which sizes each person may launch (ADR-0037); their removal of someone is a veto operators can't override (ADR-0017) | own invitations and site(s) |
| `pool-operator` | Portal/CLI login + a hub role binding `pool-operator` | whole pool |
| `site-agent` | Short-lived access token bound to the agent key, sent with a DPoP proof (ADR-0012). During enrollment: requests signed (DPoP) by the enrolling keypair | own site only (`site == credential.site`) |
| `hub-internal` | Service identity inside the hub namespace (Python services → Go engine), e.g. a projected ServiceAccount token, with the audience checked | hub |

Hub roles and site roles (ADR-0017): **operator**, **member** (may sign in),
and **suspended** (refused everywhere); at a site, **site admin** and **site
user**. A site user may launch only the templates, at the sizes, that the
site's admins approved for them (ADR-0037); a site admin anything there; pool
operators anything at every site unless that site's admin removed them. Only
a site's admins approve (`POST /sites/{name}/approvals`, and approving a
request for a template); operators may add site users and decline requests.
Roles and approvals are read on every request. Console actions that change them
(People tab and its Manage access page `/people/access`, `/sites/{name}`) are operator-only or site-admin-only as described
in the ADR, need a fresh login, and are audited. The launch pages (`/app/`,
`/app/sites/{site}`, `/app/apps/{template}`) show a site only to people with access there, with only the apps approved for them, and
every site to pool operators; a site's gauges are totals, never who.

An operator can make themselves a site's admin (the button on its Access tab, the
same `POST /sites/{name}/access`), and approves there from then on. It is
audited and shown in the site's list of people, and refused if one of the
site's admins had removed them.

Settings files (ADR-0039), console only: `GET` and `POST /settings` and
`POST /settings/delete` are for anyone signed in, on their own files. The person
is always the one signed in, never a parameter; nobody reads another's.
Changes are audited by path and size, never content. They don't need a fresh
login.

Maintenance and leaving (ADR-0024), console only: a site's Maintenance tab
(`POST /sites/{name}/maintenance`, `/sites/{name}/remove`,
`/maintenance/{id}/end`) is for pool operators and that site's admins;
pool-wide notices (`POST /maintenance`) and deleting a removed site
(`POST /sites/{name}/delete`) are operator-only. A site's admins can't end a
window an operator set. All need a fresh login and are audited; remove and
delete need the site's name typed. Notices are shown to the people a window
concerns: pool-wide ones to everyone signed in, a site's to those who may
launch at or manage it, and all of them to operators.

Rules applied on top of the matrix:

1. **Default deny.** No row means no access.
2. A user may hold several roles. Access is the union, but each scope is
   evaluated separately: `site-admin(A)` grants nothing at site B.
3. `site-agent` credentials can **never** call product user endpoints, and
   user tokens can never call agent endpoints.
4. State changes are written to the audit log with the principal and target
   (`engine.audit`). **(design)** Auditing every decision, denials included:
   refusals by the internal API, the session proxy and the agent API aren't
   audited today.
5. **(design)** Per-principal rate limits on mutating operations. Today only
   join-code requests (per source network) and code lookups and confirmations
   (one budget per person) are rate-limited.
6. **Listeners** (ADR-0012): user operations are served only on the `public`
   listener, agent operations only on the `agent` listener, and hub-internal
   operations only on the `internal` listener (ClusterIP, never exposed). The
   `peers` listener serves only the other hub replicas (ADR-0038). A
   valid credential presented on the wrong listener is rejected.
7. **Fresh login** for operator actions that change trust (`createInvitation`,
   `revokeInvitation`, `decideHostingRequest`, `approveSite`, `rejectSite`, `suspendSite`, `revokeSite`,
   operator-initiated `leavePool`): the operator's login must be at most
   `engine.hub.freshLogin` old (default 15m).

Legend: ✓ allowed, **own** = only own resources / own site, ✗ denied.

## Engine API (`/engine/v1`)

| Operation | anonymous | user | site-admin | pool-operator | site-agent | hub-internal | Notes |
|---|---|---|---|---|---|---|---|
| `createInvitation` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | Fresh login. For one person and one site name; nothing secret is returned (ADR-0014). |
| `listInvitations` | ✗ | own | own | ✓ | ✗ | ✗ | People see only invitations addressed to them (My sites). |
| `revokeInvitation` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | |
| `createHostingRequest` | ✗ | ✓ | ✓ | ✓ | ✗ | ✗ | Login required (no anonymous form). Rate-limited per user. Creates a request only (ADR-0013). |
| `listHostingRequests` | ✗ | own | own | ✓ | ✗ | ✗ | |
| `decideHostingRequest` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | Approval issues an invitation, not a site approval. |
| `startDeviceEnrollment` | signed by the key being registered | ✗ | ✗ | ✗ | ✗ | ✗ | Returns a 10-minute code. Creates nothing an operator sees. Rate-limited per source; hub-wide cap on open codes. |
| `getDeviceEnrollment` | signed by the registered key only | ✗ | ✗ | ✗ | ✗ | ✗ | Never returns the code again. |
| `confirmDevice` | ✗ | self | self | self | ✗ | ✗ | Fresh login. Only with the caller's own unused invitation for the same site name; any mismatch gets the same 404 as a wrong code. Code lookups and confirmations share one rate limit per person (ADR-0028 §6). **The only way a join request is created.** |
| `requestLocalEnrollment` | signed by the key in the hub's local-site Secret | ✗ | ✗ | ✗ | ✗ | ✗ | role hub+site only (ADR-0015). No invitation; creates a pending request an operator still approves. 404 for anything else. |
| `getEnrollmentStatus` | signed by the enrolling keypair only | ✗ | ✗ | ✗ | ✗ | ✗ | Signature must match the key bound at `startDeviceEnrollment`. |
| `approveSite` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | Fresh login. Shows who confirmed the cluster. **No other path to approval exists.** |
| `rejectSite` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | |
| `listSites` | ✗ | ✗ | own | ✓ | ✗ | ✓ | Users see sites via the product `listSites`. |
| `getSite` | ✗ | ✗ | own | ✓ | own | ✓ | |
| `suspendSite` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | **(design)** REST form of a cordon. Today the console's maintenance windows do it, for operators and the site's own admins (ADR-0024). |
| `revokeSite` | ✗ | ✗ | ✗ | ✓ | ✗ | ✗ | **(design)**. Today: console Remove (ADR-0024). |
| `rotateSiteKey` | ✗ | ✗ | ✗ | ✗ | own | ✗ | DPoP by the current key plus a second proof by the new key (ADR-0023). |
| `leavePool` | ✗ | ✗ | ✗ | ✓ (any site) | own | ✗ | **(design)**, for `public-pool-agent leave`. Today: console Remove by an operator or the site's admin (ADR-0024). |
| `publishOffer` | ✗ | ✗ | ✗ | ✗ | own | ✗ | |
| `pullWorkOrders` | ✗ | ✗ | ✗ | ✗ | own | ✗ | Returns only this site's orders, each signed with `aud == site`; the site verifies every one (ADR-0023). |
| `reportWorkOrderStatus` | ✗ | ✗ | ✗ | ✗ | own | ✗ | Only for orders addressed to this site and delivered to it; forward only, and an ended order never changes (ADR-0028 §4). |
| `resolveWebSession` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal listener only; ServiceAccount token checked by TokenReview, and only the product services' account is accepted (ADR-0016). |
| `listOffers` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; offers, health, tunnel state, and each site's total live use (no names) for the launch page's gauges. |
| `createWorkOrder` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal. The order is for the person signed in with the browser cookie the caller passes, never one it names; launches carry that sign-in's ID token, verified again at the site (ADR-0023). A `session.v1` order is refused unless its owner has access to the site and isn't suspended (ADR-0017), and is approved there for that template at that size (ADR-0037), whatever the caller decided. A stop order must name the owner's own session. A `session.v1` order is also refused (409) while the site is cordoned or its latest offer isn't `Ready` (ADR-0024, ADR-0026). |
| `listWorkOrders` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; only the orders of the person signed in with the `X-PP-Session` cookie the caller passes. No owner parameter, no list of everyone's; signed orders are never returned (ADR-0027). |
| `getWorkOrder` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; 404 unless it is the `X-PP-Session` person's own (ADR-0027). |
| `getUsage` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; the `X-PP-Session` person's live sessions and resources with their limits, for the launch page (ADR-0022). |
| `listFavorites` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; the `X-PP-Session` person's starred launches, for Quick launch. |
| `setFavorite` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Internal; stars or unstars a launch for the signed-in person behind the cookie, never a named owner. Grants nothing. |
| `evaluatePlacement` | ✗ | ✗ | ✗ | ✗ | ✗ | ✓ | Called by product services on behalf of an already-authorized user. |
| `getHubKeys` | ✗ | ✗ | ✗ | ✗ | own | ✗ | Public keys and endorsements; DPoP by the site's key (ADR-0023). |
| `openTunnel` | ✗ | ✗ | ✗ | ✗ | own | ✗ | One tunnel per site credential; routes only to that site's sessions. |

## Product API (`/api/v1`)

| Operation | anonymous | user | site-admin | pool-operator | site-agent | hub-internal | Notes |
|---|---|---|---|---|---|---|---|
| `login` | ✓ | ✓ | ✓ | ✓ | ✗ | ✗ | Starts OIDC. |
| `authCallback` | ✓ (with valid state) | — | — | — | ✗ | ✗ | State/nonce/PKCE checked. **(design)** IdP allowlist (`auth.allowedIdPs`/`accessIdP` aren't read). |
| `logout` | ✗ | ✓ | ✓ | ✓ | ✗ | ✗ | |
| `getMe` | ✗ | own | own | own | ✗ | ✗ | Shows the user's `sub` (needed for identity maps). |
| `listSites` | ✗ | ✓ (status summary) | ✓ | ✓ | ✗ | ✗ | Users see name, organization, status, interfaces. No internals. |
| `launchSession` | ✗ | ✓ (for self) | ✓ (for self) | ✓ (for self) | ✗ | ✗ | **Nobody launches on behalf of another user.** The site enforces again (two-key model). |
| `listMySessions` | ✗ | own | own | own | ✗ | ✗ | |
| `getSession` | ✗ | own | ✗ | ✗ | ✗ | ✗ | Owner only today. **(design)** Site admins (own site) and operators, metadata only; they never receive session tokens. |
| `stopSession` | ✗ | own | ✗ | ✗ | ✗ | ✗ | Owner only through the API. Site admins and operators end sessions with maintenance windows (drain) or Remove in the console (ADR-0024). **(design)** Admin/operator stops with a reason. |
| `listAuditEvents` | ✗ | own (own events) | own site | ✓ | ✗ | ✗ | |
| `getPilotMetrics` | ✗ | ✗ | own site | ✓ | ✗ | ✗ | |

## Site-side enforcement (second key)

These checks run at the site regardless of what the hub authorized:

| Check | Source |
|---|---|
| Work order signature, `aud`, `exp`/`nbf`, replay (in memory: lost when the agent restarts) | Pinned hub keys |
| A launch carries the owner's ID token, verified with the identity provider; its subject is the owner | `engine.site.trust.oidc` |
| Payload type is one the site supports | Agent config |
| The site's preflight is `Ready` (ADR-0026) | Preflight |
| User not in `policy.denyUsers`, and in `policy.allowUsers` if set; `policy.requiredClaims` in the verified token (ADR-0026), with the values `policy.requiredClaimValues` lists (ADR-0030) | Values |
| **(design)** Site not draining (`policy.drain` isn't read; use a console maintenance window) | Values |
| User maps to a valid site identity | Identity provider |
| Interface kind, size within the site's limits, hub-set networks within `hubAllowedWithin` | Offer + `capacity` + `networkPolicy` |
| Image from an allowed repository, pinned (by digest with `requireDigest`) | `publicPool.sessions.allowedRegistries`, `requireDigest` |

## Open questions

- Should `pool-operator` be split (e.g. an `auditor` role that can read
  audit/metrics only)?
- Should site admins be able to approve which users may use their site from the
  portal, or only through values (`allowUsers`)?
