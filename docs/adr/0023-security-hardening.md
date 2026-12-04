# ADR-0023: Sessions bound to the login, closed session networks, signed and user-backed work orders, keys in OpenBao

- **Status:** Accepted (2026-11-20)
- **Date:** 2026-11-20
- **Deciders:** project lead
- **Related:** ADR-0003, ADR-0012 (credential lifecycle; partly superseded),
  ADR-0016, ADR-0018 (session paths), ADR-0021 (hub-set, site-capped),
  [threat model](../security/threat-model.md) T-1, T-4, T-5, T-12,
  [credentials](../security/credentials.md)

## Context

A security review on 2026-11-20 found:

1. **Anyone could open someone else's session link.** The one-time sign-in
   link for a session (`/s/<route>/_rp/auth?t=…`) worked in any browser.
   Every session shares one origin (ADR-0018). An attacker could therefore
   send their own link to a victim, run their page on the sessions host, and
   drive the victim's session from it.
2. **Session pods could reach the cluster.** Egress was `0.0.0.0/0` minus
   the cloud metadata address. On most CNIs that includes pod, Service and
   node IPs: the kube-apiserver, kubelets, other tenants, and the hub's
   database in `hub+site`.
3. **Work orders were not signed.** The agent ran whatever its pull
   returned. Anyone who controlled the hub process or its database could start
   sessions at every site as any user.
4. **Agent keys were permanent.** They sat in a Kubernetes Secret and never
   rotated.

## Decision

### 1. A session opens only for its owner's hub login

Opening a session works like an OAuth authorization-code flow. The hub
console is the authorization server, and the session proxy is the client.

1. The product portal links to `https://<sessionHost>/s/<route>/`. It mints
   nothing itself.
2. The browser has no route cookie yet. The proxy therefore:
   - sets a short-lived state cookie, `__Secure-rp_st_<route>`, with
     `Path=/s/<route>/`;
   - redirects to the console:
     `https://<hubHost>/sessions/authorize?route=<r>&state=<s>`.
3. The console requires its own login (a live console sign-in, not a
   recently re-authenticated one; the launch itself already needed a fresh
   enough ID token). It checks that
   the signed-in person **is the route's owner** and may still launch at that
   site. It then mints a one-time code (60 s). The code is bound to the
   route, the owner, `SHA-256(state)` and the console login it came from. The
   console redirects back to `/s/<route>/_rp/auth?code=…&state=…`.
4. The proxy accepts the code only if `state` matches the state cookie. It
   exchanges the code for the route cookie and clears the state cookie.
5. The route cookie is tied to that console login. Signing out of the hub, or
   the login expiring, ends access to every session it opened.

This blocks both ways in:

- A link to someone else's route bounces to the console, where the person
  signed in is not the owner, so it is refused.
- A forwarded `_rp/auth` link fails because the victim's browser has no
  matching state cookie.

Sessions stay on one host (ADR-0018 stands), so no wildcard DNS is needed.
The internal `session-tokens` operation is removed.

### 2. Session pods reach nothing on the cluster; site admins open specific ranges

- **Always denied:** every private, shared, loopback, link-local, multicast
  and reserved range, IPv4 and IPv6. The list is
  `engine/netguard.AlwaysDenied`. On a cluster whose pod, Service or node
  addresses fall in those ranges, the cluster is unreachable. Nothing in
  values can turn this off. IPv4-mapped IPv6 ranges (`::ffff:a.b.c.d/n`)
  are written as the IPv4 range they map: the API server reads them as
  IPv4, so they can't be exceptions to `::/0`, and traffic to them leaves
  as IPv4 anyway.
- **`denyCIDRs`** adds further ranges, for clusters that use public
  addresses.
- **DNS** goes only to the cluster DNS pods, selected by
  `platform.networkPolicy.sessions.dns`, on port 53.
- **Public internet:** `internet: true` by default; `false` closes it.
- **Allowed networks**, set by site admins only:
  - `allowedNetworks` in the site's chart is always applied. Each entry has
    a `name`, a `cidr` and optional `ports`. The typical use is HPC login
    nodes on 22/TCP.
  - In the hub console, a site's admins may add entries, following the
    ADR-0021 pattern. They must fall inside the chart's
    `hubAllowedWithin`, which is empty by default, so the console can add
    nothing. The hub refuses entries outside it. The agent re-checks every
    entry it receives.
- **No entry may contain a cluster address.** The agent refuses any entry
  that contains one of its own cluster's addresses: its pod IP, the
  kube-apiserver Service IP, or a node IP when nodes are readable.
  Researchers can't add ranges.
- **Preflight** `PF-SESSION-EGRESS` fails when a known cluster address is
  not covered by the deny set. When it fails, the site offers no sessions.
- **Updates:** the policy is updated at every launch, so value changes reach
  existing namespaces.

### 3. Signed work orders, backed by the user's own login

**Every order is signed by the hub.** The signature is a compact JWS
(EdDSA), made in OpenBao and never with a key the hub process holds. The
claims are:

- `iss`, the hub;
- `aud`, the site name;
- `iat`, `nbf`, and `exp` 5 minutes later;
- `jti`, the order ID;
- `typ`, the owner, the route ID, the order it stops (`stops`), and
  `payload`.

Orders are signed **when they are created** and stored signed. Someone who
can write only to the database can't make a valid order.

**Launch orders (`session.v1`) also carry the user's ID token.** This is the
raw ID token from the user's hub sign-in, signed by the identity provider.
The site checks it itself, using its own chart values:

- the issuer must be in `engine.site.trust.oidc.issuers`;
- the signature is checked against the issuer's JWKS, which the agent
  fetches outbound;
- the audience must contain the hub's client ID;
- the token must not be expired;
- `sub` must equal the order's owner;
- optionally, `auth_time` must be within `maxLoginAge`.

A compromised hub therefore can't start a session for someone who didn't
sign in recently.

**The order is tied to the login.** The product services no longer say who
an order is for. `createOrder` takes the caller's browser session, and the
hub reads the owner and ID token from that login. Launching with an expired
ID token returns `401 LoginExpired`, and the portal sends the person to sign
in again.

**Stop orders** (`session-stop.v1`) need only the hub's signature, because
they only take access away.

**The agent drops:**

- anything unsigned;
- anything signed by a key it doesn't trust;
- anything addressed to another site;
- anything expired, not yet valid, or already seen;
- a launch whose ID token fails its checks.

The agent also refuses a hub URL that isn't `https`.

**How the agent learns the hub's keys:**

- At enrollment, the approved enrollment status carries the hub's signing
  key set, and the agent pins it.
- Later key sets come from `GET /sites/{site}/hub-keys`. The agent accepts
  one only if it is signed by a key it already trusts. Rotation therefore
  extends trust. It never replaces trust with something unsigned.

### 4. Keys live in OpenBao, required on the hub and at every site

- **Hub:** the work-order signing key is an OpenBao Transit key:
  - `type=ed25519` and `exportable=false`;
  - `auto_rotate_period` defaults to 30 days;
  - the hub asks OpenBao to sign and never sees the private key;
  - old versions keep verifying until `min_available_version` moves past
    them.
- **Site:**
  - The agent's identity key is a Transit key in the site's own OpenBao,
    and the agent signs its DPoP proofs there.
  - When OpenBao rotates the key, the agent registers the new version with
    the hub through `rotateSiteKey`. It sends two proofs: one with the old
    version and one with the new.
  - The hub accepts both keys for 10 minutes, then only the new one.
- **No public endpoint:** OpenBao is never reached through an Ingress. The
  hub and agents talk to it through a ClusterIP Service, or at the address
  of an existing installation.
- **`openbao.mode: bundled`:**
  - the chart deploys OpenBao in its system namespace with no Ingress;
  - a NetworkPolicy lets only the hub or agent pod reach it;
  - a setup Job enables Transit and auth and creates the key and policy;
  - pods use **Kubernetes auth**.
- **`openbao.mode: external`:** an existing OpenBao or Vault, given by
  address, CA bundle, Transit mount, key name and role.
  - Pods use **JWT auth** against the cluster's ServiceAccount issuer, so
    the external OpenBao checks tokens with the cluster's public keys and
    never needs to reach the kube-apiserver.
  - Kubernetes auth is also allowed, where that path already exists.
- **Policies:** the hub's or agent's OpenBao policy allows only `sign` and
  reading public keys. It does not allow `config`, `export` or `rotate`. No
  OpenBao policy we ship allows changing `exportable`.
- **Why required everywhere:** the lead chose this so no agent or hub key
  ever exists in a Kubernetes Secret. The bundled mode keeps the quickstart
  a single install.

**ADR-0012 changes:** the planned access tokens and agent-held rotating keys
are superseded. Per-request DPoP proofs signed in OpenBao take their place.
ADR-0012's lifetimes, recovery key, and per-listener API surface stand.

## Consequences

- **Every site runs, or connects to, an OpenBao.** Bundled OpenBao must be
  unsealed after a restart unless an auto-unseal is configured. The chart
  documents this, and it is the main new operating cost.
  `TODO(verify)`: which OpenBao seal options suit a homelab.
- **Launches need a sign-in recent enough** for the ID token to be valid.
  `TODO(verify)`: CILogon's ID token lifetime. Dex issues 24 h by default.
- **The database holds ID tokens** with the console login they came from, and
  deletes them when the login ends. Each is useful only within its lifetime,
  and only together with a hub signature.
- **Remaining risk:** a compromised hub can still:
  - replay a user's ID token to that user's sites within the token's
    lifetime;
  - stop sessions.
- **New preflight check:** `PF-SESSION-EGRESS`.
- **Value changes:**
  - `platform.networkPolicy.sessions.{internet,dns,allowedNetworks,hubAllowedWithin}`
    replaces `egress` and `customEgress`, which were never implemented.
  - New `engine.site.trust.oidc`.
  - New `openbao.*`.
- **Docs to update:** the threat model, `credentials.md`, `sessions.md`, the
  site admin and operator guides, `chart-values.md`, `authz-matrix.md`, and
  `AGENTS.md`.
