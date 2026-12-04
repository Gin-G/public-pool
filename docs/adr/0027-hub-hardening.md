# ADR-0027: Hub hardening: short-lived ID tokens, strict order lookups, HTTPS only, enrollment quotas

- **Status:** Accepted (2026-11-24)
- **Date:** 2026-11-24
- **Deciders:** project lead
- **Related:** ADR-0014, ADR-0023, ADR-0026,
  [threat model](../security/threat-model.md) T-1, T-3, T-9, T-10,
  [credentials](../security/credentials.md) C1a, C19

## Context

The 2026-11-24 review (ADR-0026) also found weaknesses at the hub:

1. Every signed launch order kept the owner's ID token in
   `engine.work_orders.signed` for good, logout didn't clear it, and the
   internal API returned it (the portal passed it on to the browser).
2. The portal put an order ID into the hub URL as given. An ID of `.` made
   it fetch `/internal/v1/work-orders`, which with no owner listed
   **everyone's** orders, signed copies included; `..` reached
   `/internal/v1`. Only an accidental type error stopped the leak. The hub's
   internal reads also took the owner as a plain parameter, so a compromised
   portal could read anyone's orders.
3. Plain transport could leave the cluster: OpenBao's `http://` check
   accepted any host containing `.svc.` (`x.svc.evil.example`), SMTP
   `tls: none` worked to any server without a login, an external database
   could be reached in plain text (pgx's default `sslmode=prefer` falls back),
   the hub's Ingress could render without a certificate (the cert-manager
   option was a TODO), and nothing turned plain-HTTP browser requests away.
4. Anyone could stop new sites joining: join codes were limited per source
   address, so about 100 IPv4 addresses or one IPv6 /64 could fill the
   hub-wide cap of 10,000 open codes, and the limiter forgot everyone when it
   reached 10,000 sources. People could have 3 hosting requests waiting and
   any number of join requests.
5. The join and the hub's keys:
   - a key that had already joined could ask for new codes and join again;
   - the approved join handed the site credential to its key on every status
     check, for good, even after the site's key rotated;
   - an agent with no pinned hub keys pinned whatever the hub sent;
   - every hub key version ever made stayed trusted at every site;
   - keys rotated every 30 days, and with no `maxLoginAge` a site accepted any
     unexpired ID token (Dex: 24 h).
6. Releases couldn't be verified: actions were pinned by tag in a job that
   held the Harbor secret, nothing was signed, there was no SBOM or
   provenance, base images and third-party images were pinned by tag,
   Python's transitive dependencies floated, any `v*` tag on any commit
   released, and every checkout left its token on disk.

## Decision

### 1. ID tokens live only as long as they're needed

- A database trigger wipes `signed` whenever an order leaves `queued`
  (delivered, failed, stopped), whatever code changes it. A queued order's
  signature is valid for 5 minutes; the hub's sweep fails orders no site
  picked up in that time, at every site, so their copy goes too.
- The sweep also deletes console logins that idled out (not only those past
  their absolute expiry) and blanks an ID token once it has expired.
- The internal API never returns `signed`, and the portal drops it too.
- Logout deletes the login, and with it the only other copy.

So an ID token is at the hub while its console login is alive and the token
unexpired, plus at most the few minutes a launch order waits for its site.

### 2. Reads are the signed-in person's own

- `listWorkOrders`, `getWorkOrder`, `getUsage` and `listFavorites` take the
  browser's console cookie in an `X-RP-Session` header, like writes take it
  in the body. The hub answers for that person only: no owner parameter, no
  list of everyone's (`ListSessions` refuses an empty owner), and someone
  else's order is 404. A compromised portal can read only the data of people
  whose cookies reach it.
- The portal accepts only canonical UUID order IDs (anything else is "not
  found" before any hub call) and escapes the path segment.
- Tested against the exploit: on the old code `.` and `..` reached other hub
  paths; now they never leave the portal, and the hub test tries owner
  parameters, empty owners, forged and missing cookies, another person's
  order and path tricks.

### 3. Nothing leaves the cluster unencrypted

Inside the cluster, plain transport to a Service is fine: only admins reach
it. Everything else uses TLS.

- `engine/incluster` decides what is in-cluster:
  `<service>.<namespace>.svc[.cluster.local]` only (and
  `<service>.<namespace>` for the hub's own namespace, as CloudNativePG
  writes it). Look-alikes are refused.
- **OpenBao:** `http://` only to such a Service (Go and chart).
- **SMTP:** `tls: none` only to such a Service.
- **Hub database:** a server outside the cluster needs verified TLS
  (`sslmode=verify-full` or `verify-ca`), with no plain or unverified
  fallback; the hub refuses to start otherwise.
- **Portal:** `RP_PUBLIC_URL` must be https, and the hub internal URL https
  or http to such a Service.
- **Browsers:** the hub (console and sessions host) and the portal redirect
  a page load that reached the ingress over plain HTTP (`X-Forwarded-Proto:
  http`) to https on their own host (308), refuse anything else over plain
  HTTP, and send `Strict-Transport-Security`.
- **Chart:** a hub needs `platform.ingress.tls.existingSecret` or
  cert-manager with an issuer; cert-manager now works (ingress-shim
  annotation, Secrets `<hub>-tls`, `<hub>-sessions-tls`).
- Already https-only: the hub's public URL, agent URL and OIDC issuer; the
  agent's hub URL and trusted issuers.

### 4. Enrollment quotas

A site admin typically connects one cluster, so limits are tight:

- Join-code requests are grouped by source network (an IPv4 address or an
  IPv6 /56): rate-limited per network, and at most 3 open codes per network
  (429). A key asking again doesn't count against itself. The hub-wide cap
  stays as a last resort.
- When the limiter tracks 10,000 networks, idle ones are forgotten; if none
  are idle, new networks wait. A flood never resets everyone's limits.
- Per person: at most 2 join requests and 2 hosting requests waiting for an
  operator, and at most 5 of each in any 24 hours.

### 5. One-shot joins, retiring keys

- **A join is spent once used.** Confirming uses up the invitation and the
  code. A key that is a site's (current or previous), or whose join is
  waiting or approved, can't start another join; a restarted agent resumes
  its own by ID, and joining again means reinstalling (a new key). The site
  credential is handed to the joining key only while it is still the site's
  key, and only within an hour of the first pickup.
- **No trust on first use.** An agent with no pinned hub keys accepts no
  orders and says to join again.
- **Hub keys retire.** The hub publishes its newest 2 versions and
  endorsements along the newest 8; sites trust only the published 2, so
  older versions drop out everywhere. Both keys rotate weekly by default
  (`openbao.keyRotationPeriod: 168h`; set on existing OpenBao keys by hand).
- **Login age.** A site refuses a launch whose sign-in is older than
  `engine.site.trust.oidc.maxLoginAge`, by default 9 h (just over the
  console's 8 h sign-in), so a compromised hub can't replay an old one.

### 6. Release integrity

- Every action is pinned by commit SHA; checkouts don't keep the token.
- Base images, OpenBao, CloudNativePG Postgres and the preflight test image
  are pinned by digest; Python dependencies, transitive ones included, by
  hash (`product/requirements.lock`, installed with `--require-hashes`; the
  services package is copied, not built, so no build backend is fetched).
- `.github/scripts/check-pins.py` (CI) fails on any of these slipping.
- Images carry BuildKit SBOM and SLSA provenance attestations and are signed
  with cosign, keyless (GitHub OIDC; Sigstore). Releases sign the chart too,
  verify every signature, and say how to verify in the release notes.
- A release needs a tag on `main` and runs its build in the protected
  `release` environment (required reviewers, set in repository settings);
  the job that writes to the repository has no registry secret.

Not done here (still design): announcing a new hub key ahead of use, and
the offline recovery key's statements. Endorsement is immediate, so a
compromised hub can still endorse a key of its own (threat model T-1).

## Consequences

- A database copy holds ID tokens only for live sign-ins and orders queued
  in the last few minutes.
- Sites that joined before orders were signed stop accepting orders until
  they join again. Agents offline for more than 7 weekly rotations (about 7
  weeks) must join again.
- Existing bundled OpenBao installs keep their keys' 30-day rotation until
  an admin sets `auto_rotate_period=168h` on them.
