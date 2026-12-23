# Threat model

> Status: written before the code and kept current with it (ADR-0023 changed
> T-2, T-4, T-4a, T-5, T-10 and T-12). Every mitigation listed here must map to a design
> element or a test. Mitigations marked **(design)** are not implemented yet.

## 1. Scope

In scope: the hub, site agent, controllers, session pods, auth proxy, hub
tunnel, the chart and its values, enrollment, work orders, session tokens,
identity mapping, and the images we publish.

Out of scope: the security of the member clusters themselves (kube-apiserver,
nodes, CNI), the OIDC identity provider, the sites' storage systems, and what a
legitimately authorized user does with data they are allowed to read (that is
governed by the site's existing data policy, the same as for SSH users).

## 2. Assets

| ID | Asset | Why it matters |
|---|---|---|
| A1 | Site compute and network | What sites lend. Can be abused (cryptomining, attacks on third parties from the site's address). |
| A2 | Data in sessions | Confidentiality and integrity. |
| A3 | Hub work-order signing key | Whoever holds it can ask every site to run sessions. |
| A4 | Site credentials (agent private keys) | Can impersonate a site to the hub. |
| A5 | Invitations and device codes | With an operator's approval, can enroll a rogue site (ADR-0014). |
| A6 | Session tokens / cookies | Grant interactive shell access as a mapped user. |
| A7 | Identity maps | Decide which UID a person runs as. |
| A9 | Audit and usage records | Accountability, pilot evidence. |
| A10 | Login tokens (OIDC) | User impersonation at the hub. |

## 3. Trust boundaries

```mermaid
flowchart LR
  subgraph Internet
    B([Browser])
    IdP[OIDC identity provider]
    Reg[Image registries,<br/>git hosts]
  end
  subgraph Hub[Hub trust zone — pool operator]
    API[Public API + portal]
    SIGN[Signing key]
    DB[(DB + audit)]
    TUN[Tunnel endpoint]
  end
  subgraph Site[Site trust zone — site admin]
    AG[Agent]
    CTL[Controllers]
    POD[Session pod<br/>— user zone —]
  end
  B -- TB1 --> API
  B -- TB1 --> TUN
  API -- TB2 --> IdP
  AG -- TB3 outbound only --> API
  AG -- TB3 --> TUN
  CTL -- TB4 --> POD
  POD -- TB6 --> Reg
  POD -- TB6 egress --> Internet
```

- **TB1** browser ↔ hub / tunnel
- **TB2** hub ↔ IdP
- **TB3** site agent → hub (outbound only; the hub never calls a site apiserver)
- **TB4** site control plane ↔ user workload
- **TB6** user workload ↔ the outside world

Every boundary that leaves the cluster (TB1, TB2, TB3, and the hub's mail
and database when they're external) uses TLS; plain transport is allowed only
to a Service inside the cluster, and browsers are redirected to and pinned on
HTTPS (ADR-0027 §3).

## 4. Threats

Each threat lists the attacker's goal, the mitigations, and the residual risk.
IDs are referenced from ADRs and tests.

### T-1 Compromised hub

*Attacker controls hub pods, DB, or signing key (A3).*

| Goal | Mitigations |
|---|---|
| Run arbitrary workloads at sites | Work orders carry **intent, not pod specs**. Sites render pods from site-owned templates, and own the templates themselves (ADR-0034): an order names one of the site's templates, and for those in its chart values (`publicPool.sessions.templates`) the agent runs its own definition whatever kind or image the order carries. Templates its admins add in the hub console run only within the site's chart: `console.enabled`, `console.kinds`, `allowedRegistries` (`*`: any) and `requireDigest`; the hub checks the same and the agent re-checks. The hub signs only payloads it built (a stop names its session's route from the hub's records, ADR-0030). A site can pin its own version of any repository (`imagePins`), which runs whatever the template names, and with `pinnedOnly` run nothing else; the fence enforces images and pins (ADR-0032). Whatever runs is a Pod Security `restricted`, unprivileged pod with emptyDir volumes and no route into the cluster (ADR-0023, ADR-0028 §2). **Residual:** with the defaults (console on, `allowedRegistries: ["*"]`, no digests), a compromised hub can save a console template at every site and run **any image** there, using the site's sizes and GPUs (e.g. mining). A site closes this with `console.enabled: false` (only its chart's templates run) or narrows it with `console.kinds`, `allowedRegistries`, `requireDigest` or `pinnedOnly`. Operators' bans (ADR-0034) are a hub control and don't help against a compromised hub. |
| Read data a user can't | Site-side mapping and ACL (two-key model). The hub can't choose a UID; it can only name a pool `sub`. |
| Impersonate a specific user at a site | **Limited**: every launch carries the owner's ID token, which the site verifies with the identity provider itself (ADR-0023 §3), so a hub that can sign orders can launch only for people whose recent sign-in it holds. Each session namespace records the sub, username and uid at the site (annotations, site-held). Sites can also list who may launch (`engine.site.policy.allowUsers` / `denyUsers`, checked by the agent; ADR-0026), or require an entitlement the identity provider asserts (`requiredClaimValues`, e.g. a group), so the hub's access grants alone don't open the site (ADR-0030). **Residual:** at a site with neither, a compromised hub can launch for anyone whose recent sign-in it holds. What a site's admins approved each person for (template and size, ADR-0037) is checked at the hub only, so a compromised hub can also ignore that, within the templates and sizes the site offers. |
| Run something in a person's session through their settings files (ADR-0039) | Files are data: the agent checks paths and sizes, and writes them into the empty home as the person, with the session's own restrictions, so they reach nothing the session doesn't. **Residual:** a compromised hub can change someone's `.bashrc`, and it runs in their session. It could already open that session. |
| Learn mount details / internal topology | Mount specs never leave the site. |
| Read session traffic | **Residual in tunnel mode**: the hub terminates browser TLS. Direct mode: TLS terminates at the site. ADR-0003 must evaluate SNI passthrough with site-held certificates. |
| Steal the signing key | The key lives in OpenBao Transit, `exportable=false`, and rotates weekly by default (`openbao.keyRotationPeriod`). Sites trust a new hub key only when an already-trusted key endorses it (`getHubKeys`), and then only the newest 2 versions: older ones retire everywhere (ADR-0027). An agent with nothing pinned trusts nothing. A newly endorsed key is trusted only 7 days after each site first sees it, and dropped if the hub stops publishing it in that time; the hub signs each site's orders with the newest key that site trusts. Every announcement is logged at the site, counted in `public_pool_agent_hub_keys_pending`, and shown in the console, which flags any key the hub's OpenBao doesn't hold (ADR-0031). So a compromised hub that has OpenBao endorse a key of its own loses it when the operator recovers the hub within the week. **Residual:** after the window, revoking such a key needs the recovery key's statements **(design)**; a site that joins during a compromise can be given the attacker's key. |
| Persist after detection | Revoke the hub's OpenBao role, and have sites stop their agents and re-enroll (which pins the hub's keys afresh). Each site can also drain through a console maintenance window, or leave. **(design)** The operator's offline recovery key (pinned at enrollment) revoking compromised signing keys at every site, and `engine.site.hubTrust.distrust` (ADR-0012). |

Residual: a fully compromised hub can launch sessions as any mappable user at
sites that accept orders. **This is the single biggest risk in the design** and
is why site sovereignty controls (veto, allowlists, drain) are core.

### T-2 Compromised site

*Attacker controls a member cluster, or the site admin is malicious.*

| Goal | Mitigations |
|---|---|
| Attack the hub or other sites | Site credential scoped to its own site ID. API authz checks `site == credential.site` on every engine call (authz matrix). No site-to-site channel. |
| Steal users' session cookies and reuse them elsewhere | Session cookies are set by the hub for one route, only after the hub's console confirms the owner's login (ADR-0023); a site never sees them (the hub strips them before proxying). |
| Steal user OIDC tokens | Launch orders carry the owner's **ID token** (not access or refresh tokens) so the site can verify the sign-in itself (ADR-0023). Its audience is the hub's client, so it can't be used to sign in anywhere; a site that keeps it could present it to other sites in the pool until it expires, but only inside an order the hub signed for that site. |
| Read users' settings files (ADR-0039) | Inherent: each launch carries them. The Settings page and the user guide say not to keep secrets there, and a file with a private key in it is refused. |
| Offer a lure (a template that isn't what it says) | Templates are attributed to the site in the UI. Operator can hide/suspend a site. |
| Lie about status/capacity | Operator suspension; placement uses observed success rates (later). |
| Read user data from a session | Inherent: users trust the site they launch at, same as an SSH login. Portal shows which site and organization runs the session. |

### T-3 Rogue site enrollment

Design: [ADR-0014](../adr/0014-site-admin-sign-in.md). There is no bearer
invitation to steal: invitations belong to a person and wait in their console
account.

| Goal | Mitigations |
|---|---|
| Enroll a rogue site | A join request exists only when a **signed-in person** confirms a cluster's code with **their own** unused, unexpired invitation for that exact site name. Invitations are single use, short-lived (default 72h, max 7d), and revocable. Every join request still stays **pending until an operator approves it**, and the operator sees who confirmed it, the cluster's `kube-system` UID, the source address, and its preflight summary. Taking over an invited person's account is the remaining path; MFA is up to the identity provider: the hub doesn't check for it, but a site can require it on launches (`requiredClaimValues`, e.g. `acr`). |
| Claim someone else's email invitation | Invitations by email are claimed only with an email the identity provider marks **verified**. The operator sees who claimed it before approving. |
| Phish a site admin into confirming the attacker's cluster (device-code phishing) | The confirm page shows what is asking: site name, cluster ID, source address, versions, preflight. It tells people to enter only codes from agents they installed, and that the pool never sends codes. Codes last 10 minutes and are single use. The operator still approves, and sees the same details. |
| Guess a code | 8 letters from a 20-letter alphabet (about 34 bits), 10-minute lifetime, one per-person budget for looking codes up and confirming them (10, then one a minute), and a code only works with the guesser's own matching invitation; a mismatch gets the same answer as a wrong code, so it never reveals that a code is live or whose site it is (ADR-0028 §6). |
| Flood the hub with code requests | Anonymous, but each request must be signed by the key it registers. Requests are rate-limited per source network (an IPv4 address or an IPv6 /56); each network may hold at most 3 open codes, so one network can't fill the hub-wide cap; when the limiter's table is full, idle networks are forgotten and new ones wait, never a reset (ADR-0027). Unconfirmed codes create nothing an operator sees and are swept a day after expiry. |
| Pose as the hub's own cluster (ADR-0015) | The hub accepts a local join request only from the key whose fingerprint its own agent wrote to the local-site Secret it mounts, for its own site name; everything else gets 404. Planting a fingerprint needs write access to Secrets in the hub's namespace (which already means control of the hub), and an operator still approves the request. |
| Get a site credential without approval | A confirmed code only creates a pending join request. The credential is returned only after approval, only to the holder of the registered private key (DPoP), only while that key is still the site's, and only within an hour of the first pickup (ADR-0027). |
| Reuse a join | Confirming spends the invitation and the code. A key that is a site's, or whose join is waiting or approved, can't start another join (ADR-0027). |

### T-3a Strangers in the console

| Goal | Mitigations |
|---|---|
| Any account at the identity provider (e.g. any Google account) uses the hub console | `engine.hub.signIn: invited` (the default) admits only operators, people with an open invitation (by subject, or by an email the identity provider marks verified), site contacts, and people whose confirmed cluster awaits approval. The rule is re-checked on every request, so a revoked invitation ends the session. Exception: while the hub has no operators, anyone may sign in, but there is nothing to see or do except read one's own subject. |

| Use invitation emails | They hold no secret: they say where to sign in, and signing in (OIDC, and `signIn: invited`) is what admits someone. Recipient and subject are checked so they can't inject mail headers. The SMTP login lives in a Secret, STARTTLS is required unless the operator picks implicit TLS, and plain SMTP is refused when there is a login. |

### T-3b Compromised site-contact account

| Goal | Mitigations |
|---|---|
| Use a site admin's console account | Contacts see only their own invitations and sites; they can't approve anything or see other sites. Removing operator rights takes effect on the next request. MFA is up to the identity provider: the hub doesn't check for it, but a site can require it on launches (`requiredClaimValues`, e.g. `acr`). |

### T-4a Session hosts through the hub (ADR-0016)

| Goal | Mitigations |
|---|---|
| Use someone else's session | Each session is under `/s/<route>/` on its site's sessions host (ADR-0018, ADR-0029). A browser without the route's cookie is sent to the hub console, which mints a one-time, 60-second code **only for the signed-in owner**, bound to that console login and to a state cookie the proxy set in that browser (ADR-0023 §1). A link forwarded to someone else fails at the console (not the owner) or at the proxy (no matching state). The route cookie (`__Secure-pp_s_<route>`, `Path=/s/<route>/`) is checked against the owner **and a live console login** on every request: signing out of the hub, or the login idling out, ends it. The hub never forwards it to the session. |
| Script another of the owner's sessions from one session's page | Residual: one person's sessions share an origin, so a page in one of their sessions can make requests to another of theirs (it needs that session's route ID). Another person's sessions are not reachable this way, because their cookies are never in this browser. |
| Take over the sessions host from a hostile session (malicious site or image) | The hub drops `Service-Worker-Allowed` from session responses, so a service worker's scope can't reach above `/s/<route>/`; a host-wide worker would otherwise see every session the person opens later, at any site, and outlive this one. It drops `Clear-Site-Data`, removes `Domain` from every `Set-Cookie`, scopes each cookie under `/s/<route>/`, and drops cookies named `__Secure-pp_*` or `__Host-*`, so a session can't set cookies for sibling hosts, shadow another route's sign-in cookie, or fixate one (ADR-0026 §2). Paths the browser would read differently (escaped `/`, `\`, `.`, dot segments) are refused, and a service worker's script must come from its own session's path, so no worker's scope reaches above `/s/<route>/` (ADR-0028 §3). Each site has its own sessions host, and the hub serves a session only on its own site's host and accepts writes only from that very host, so a hostile site or image can't reach the person's sessions at other sites (ADR-0029). **Residual:** a person's sessions at the same site share an origin, so a hostile session can still read their other sessions there while they're open. |
| Point a name in the pool's DNS zone elsewhere with the hub's Kubernetes token (sessions records through ExternalDNS) | The hub may write DNSEndpoints only in its own namespace (Role), and an admission policy lets its ServiceAccount write only `<hub>-sessions-<site>`, with one endpoint naming that site's sessions host, of the configured type, targets, TTL and provider settings; it can't touch records it didn't label, so at worst it adds or removes a `pool-sessions-<name>` pointing at the hub's own ingress (ADR-0029 §6, `deploy/k3s-local/dns-fence.sh`). No wildcard record exists: the sessions Ingress's `*.<domain>` rule is hidden from ExternalDNS. |
| Drive a session from another site's page (same-site sibling hosts share cookies with `SameSite=Lax`) | The proxy refuses a WebSocket upgrade, or any request other than GET, HEAD or OPTIONS, whose `Origin` isn't `https://<sessionsHost>` (ADR-0026 §2). |
| Read console cookies from session content | Console cookies are `__Host-` (host-only), and sessions live on another host, so session JavaScript can't read or send them. |
| Reach a session pod from inside the site cluster | The session namespace's NetworkPolicy admits only the agent; JupyterLab and code-server run without their own passwords on that basis, so it must be enforced: if `PF-NETPOL-ENFORCED` fails, the site runs no sessions (ADR-0026). The auth-proxy sidecar is not built yet. |
| Reach sessions through the listener between hub replicas (ADR-0038) | It opens a session's stream without its login, so it takes only mutual TLS with a certificate whose fingerprint a live replica published in the hub's database; keys are made at start and never leave the process. It is in no Service or Ingress, and the NetworkPolicy admits only hub pods. **Residual:** someone who can write to the hub's database can add a fingerprint of their own; they could already add a sign-in. |
| Forge a work order | Every order is a JWS signed by the hub's key in OpenBao (never in the hub process or a Secret), addressed to one site, valid 5 minutes, used once (ADR-0023 §3). Launches also carry the owner's ID token, which the site verifies with the identity provider itself. The agent drops anything else and acts on the signed claims only. Someone with only database access can't make a valid order; a compromised hub can sign, but can launch only for people whose recent sign-in it holds. |

### T-4 Stolen session token

| Goal | Mitigations |
|---|---|
| Hijack an interactive session | The one-time code works once, for 60 seconds, only with the state cookie of the browser that asked, and is minted only for the owner's console login (T-4a). |
| Replay after logout/stop | The route cookie is valid only while the console login that opened it is: logout, expiry or idle ends it. Session stop and loss of access delete it. An open connection (a terminal's WebSocket) is authorized again every 10 seconds and closed once that's no longer true; only what the browser sends over it keeps the login in use. |
| CSRF/XSS across sessions | Each site's sessions have their own origin (ADR-0029); one person's sessions at the same site share it, see T-4a for what that leaves. Per-session hosts would need wildcard DNS, which is ruled out. The portal is on a different origin from sessions. |

### T-5 Malicious user

| Goal | Mitigations |
|---|---|
| Cryptomining / resource abuse | A pod-count `ResourceQuota` per person's namespace (`maxSessionsPerUser`); sizes capped by the site (requests = limits); GPU only if offered; hub-side limits (ADR-0022), checked under a database lock so concurrent launches, from any hub replica, can't overrun them (ADR-0030); images only from the site's allowlist (ADR-0026); usage visible in the console. Optional egress restrictions. Every session has an idle timeout and a longest run (the site's own, else the pool's, capped by the site's chart), enforced by the site's agent and, for wall time, by Kubernetes itself (ADR-0033). **(design)** `LimitRange`. |
| Escape the pod | Non-root, no privilege escalation, drop ALL capabilities, `RuntimeDefault` seccomp, no service account token, Pod Security `restricted` on session namespaces, enforced by the agent's admission fence (ADR-0026), which also fixes the rest of the pod's shape (ADR-0028 §2); preflight proves Pod Security refuses a privileged pod (`PF-POD-SECURITY`). TODO(verify) compatibility with the desktop interface (ADR-0007). |
| Reach the cluster control plane or internal services | Session namespaces get a NetworkPolicy (ADR-0023 §2): DNS only to the cluster DNS pods; the public internet (if `internet: true`) minus **every** private, shared, loopback, link-local (incl. metadata), multicast and reserved range, IPv4 and IPv6, plus `denyCIDRs`; and the site admin's `allowedNetworks` (e.g. HPC login nodes on 22/TCP). No allowed range may contain a cluster address. Preflight verifies NetworkPolicy is **enforced**, and `PF-SESSION-EGRESS` that the agent's pod IP, the kube-apiserver Service IP and node IPs are all denied; if either check fails the site runs no sessions (ADR-0026). The policy is updated on every launch. |
| Read other users' data | Runs as mapped UID; one namespace per person; no shared writable volumes across users (sessions get emptyDir home and scratch only). |
| Exfiltrate data they may read | Out of scope (same as SSH). |
| Attack other sessions over the network | NetworkPolicy denies session-to-session traffic. |

### T-6 Identity-mapping errors expose the wrong data

*No attacker needed, just a typo in a map.* Arguably the most likely real
incident.

| Failure | Mitigations |
|---|---|
| Wrong UID for a user | Unique `sub` and UID validation at load (`PF-IDMAP-LOAD`). Each session namespace is annotated with the sub, username and uid it runs as. **(design)** The map `version` in a site audit record per session, and a "dry-run resolve" command (`public-pool identity resolve` is a stub). |
| UID 0 / system UIDs | Rejected at load. |
| Mapping on mutable claims | Providers key on `sub` (or an explicitly configured immutable claim). Email is never a key. |
| Groups from the image | Every session pod sets `supplementalGroupsPolicy: Strict` (ADR-0026), so the process gets only the site's groups, never extra ones from the image's `/etc/group`. A node whose runtime can't honour it rejects the pod, and the launch fails saying so. |

See `docs/identity-mapping.md` §8 for the full failure-mode table.

### T-7 Image supply chain

| Goal | Mitigations |
|---|---|
| Ship malicious code in our images | Releases come only from tags on `main`, through a protected `release` environment (ADR-0027). Every image carries an SBOM and SLSA provenance attestation and is signed with cosign, keyless, as is the chart; sites can verify both against the release workflow's identity (docs/releasing.md). Everything is pinned and CI checks it: actions by commit SHA, base and third-party images by digest, Python dependencies by hash. **(design)** Independently reproducible builds, and verifying subchart tarballs. |
| Malicious user base image | Users don't bring images; the site chooses them. Console template images are limited by the site's `allowedRegistries` and optionally `requireDigest` (ADR-0026). `platform.policyEngine` is a stub. |
| Malicious dotfiles | Run as the user, inside the user's own session, with the user's own permissions. That is the intended trust model: the user chose them. Init runs with the same restrictions as the session. |
| Dependency confusion in the chart | Subcharts pinned by exact version in `Chart.yaml`/`Chart.lock`. The lock's digest covers the dependency list, not the downloaded tarballs; **(design)** verifying subchart provenance at release. |

### T-8 Misconfigured values file

| Mistake | Mitigations |
|---|---|
| Disabling NetworkPolicy by accident | `platform.networkPolicy.enabled: false` fails `PF-SESSION-EGRESS`, and a CNI that doesn't enforce policies fails `PF-NETPOL-ENFORCED`; either makes the site `Degraded`, and a site that isn't `Ready` runs no sessions: its agent refuses every launch, and the hub neither queues nor offers one there (ADR-0026). The failing checks show on the site's console page and in the agent's log. |
| Exposing something cluster-wide | The chart creates nothing outside its namespaces unless `*.install: true` or an explicit opt-in key is set. ClusterRoles are minimal and documented per role. |
| Wrong ingress/TLS settings | Preflight checks the IngressClass (`PF-INGRESS-CLASS`). **(design)** Gateway, issuer, DNS and an HTTPS round trip. |
| Secrets inline in values | Schema allows secrets only as references (`existingSecret`, `secretRef`). |

### T-9 Hub API abuse (unauthenticated / low-privilege)

Default-deny authorization; every OpenAPI operation listed in
`docs/security/authz-matrix.md`, and CI (`.github/scripts/check-api-authz.py`)
checks the specs against that table (not the handlers: the console's form
routes and the portal's `/app/*` are in no spec, and are reviewed by hand);
separate listeners (`public`, `agent`, `internal`, and `peers` between
replicas) so internal operations are never
reachable from outside and agent/user traffic is separated; inside the
cluster, NetworkPolicies let only the portal reach the internal listener,
only the ingress controller (`platform.networkPolicy.components.ingressController`)
the public and agent listeners, only Prometheus the metrics listener, and only
the hub the bundled database; the portal can reach nothing but the hub's
internal API (ADR-0028 §5). Leaving `ingressController` empty lets any pod
reach the public and agent listeners, and forge `X-Forwarded-For` past the
per-network enrollment limits; enrollment returns
the same 404 for every failure; rate limits on join-code requests (per source
network) and code lookups and confirmations (per person); enumerations filtered by caller
visibility. **(design)** Rate limits on login and launch: today launches are
bounded only by the hub's limits (ADR-0022) and the sites' per-person caps.

### T-10 Agent ↔ hub channel

Mutual authentication: the agent proves possession of its key on every request
with a DPoP proof signed **in OpenBao** (the key never leaves it), over HTTPS
only (the agent refuses a non-https hub URL). OpenBao rotates the key; the agent
registers each new version with proofs by both (`rotateSiteKey`), and the old
one works for 10 more minutes (ADR-0023 §4). Work orders are signed separately
from the transport, so they verify even if TLS ends at a proxy: `aud` (site),
`exp`, `nbf`, and the order ID, with a replay cache at the agent. The agent pins
the hub's signing keys at enrollment and trusts a new one only when a trusted
key endorses it (`getHubKeys`), keeping only the hub's newest 2 versions; with
nothing pinned it trusts nothing. Launches need a sign-in at most
`maxLoginAge` old (default 9h) (ADR-0027). Not built yet: two-holder detection, and
recovery statements signed by the recovery key.

### T-11 Quick-join path (ADR-0013)

| Goal | Mitigations |
|---|---|
| Use a leaked join link or QR code | Links carry no secret (ADR-0014): they point to the hub's sign-in, "host a site", or `/join` pages. Invitations belong to a person; see T-3. |
| Flood the operator with hosting requests | Requests need a login; each person may have at most 2 hosting requests and 2 join requests waiting, and make at most 5 of each a day (ADR-0027); they do nothing until approved. |
| Tamper with the installer | The bootstrap verifies the CLI's checksum and cosign signature before running it; the k3s version is pinned and its checksum verified. Quick-join is not offered until release signing works. |
| Expose the setup wizard | It listens on 127.0.0.1 only, needs a one-time token, and exits when finished. It is never published through Ingress. |

### T-12 Stolen agent ServiceAccount token

| Goal | Mitigations |
|---|---|
| Turn the agent's Kubernetes identity into control of the member cluster | No cluster-wide pod, secret, or RBAC-admin rights. Cluster-wide, the agent may only create namespaces, create RoleBindings, bind **one** ClusterRole (the session role), and read storage/ingress classes and its CRDs. Pod-level rights exist only through a RoleBinding to the session role inside namespaces it created. |
| Create namespaces or bindings outside the session prefix | A ValidatingAdmissionPolicy (`<release>-agent-fence`) lets the agent create or delete only namespaces named `namespaces.sessionPrefix*` **and** labelled as its own (`public-pool.io/sessions=true`, or `public-pool.io/component=preflight` for preflight's scratch namespaces), judged on the old object for deletes; a namespace someone else made with a matching name is out of reach. It allows RoleBindings only inside such a namespace, only to the session role, and only with one subject: the calling ServiceAccount itself (ADR-0026). The prefix must be at least 3 characters and end in `-`. |
| Hand session rights to other identities | The fence refuses a RoleBinding whose subjects are anything but the caller itself, so a stolen token can't bind the session role to `system:authenticated`, `system:serviceaccounts` or another ServiceAccount (ADR-0026). |
| Bind a more powerful role inside a session namespace | `bind` is granted for the session role only. Kubernetes RBAC escalation prevention rejects any other binding the agent doesn't already hold. |
| Make a privileged session namespace | The fence also requires every namespace the agent creates or updates to carry `pod-security.kubernetes.io/enforce: restricted`, with no `enforce-version` other than `latest` (ADR-0023, tightened by ADR-0026), so a stolen token can't create a `privileged` or `baseline` one for host pods, root pods or inline NFS volumes. Namespaces carry only our own labels and annotations, so none can match another team's NetworkPolicy or policy-engine exclusion (ADR-0028 §2). |
| Run something other than a session inside a session namespace | The fence judges every object the agent creates there (ADR-0028 §2). **Pods:** images only from `publicPool.sessions.allowedRegistries` (by digest with `requireDigest`); the mapped identity (UID at least `identityMapping.uidFloor`, never group 0, the same UID in every container); emptyDir volumes only (no PVC, CSI or other volume, so no existing PersistentVolume or NFS share); no ServiceAccount token, `nodeName`, runtime class, priority class, affinity, host aliases or other scheduler; tolerations only for the site's GPU resources; node selectors only on its allowed keys; `NVIDIA_VISIBLE_DEVICES=void` unless the pod asks for a GPU. **Services:** `ClusterIP` only, no `externalIPs` (CVE-2020-8554), so no NodePort, LoadBalancer or ExternalName. **NetworkPolicies:** only `sessions`, covering every pod, Ingress and Egress, in only from the agent, out only to the DNS pods, the internet with every always-denied range still excepted, and ranges inside `allowedNetworks` or `hubAllowedWithin`; never deleted. **Quotas:** only the pod count. **PVCs:** only preflight's test claim, never bound to an existing volume. RBAC no longer grants LimitRanges, quota updates or NetworkPolicy deletes at all. |
| Keep using a copied token | The agent, preflight and hub pods don't automount the default token (which some clusters extend to a year); they mount a projected, pod-bound token that lives 10 minutes and that the kubelet refreshes. A copy stops working within minutes, and as soon as its pod is gone (ADR-0028 §2). |

Verified by `PF-RBAC`, which reports `LeastPrivilege` only when the required rights are present **and** a list of forbidden ones is denied; by `PF-ADMISSION-FENCE` and `PF-POD-SECURITY`, which prove with server dry runs that the fence and Pod Security actually refuse out-of-bounds requests (or the site runs no sessions); by `deploy/k3s-local/scenarios.sh` S3; and by `deploy/k3s-local/fence.sh`, which on Kubernetes 1.31 and a current version admits exactly what the agent creates and refuses 50 escapes.

Residual risk: a stolen agent token can still start session-shaped pods (an allowed image, as a mapped UID, emptyDir only) in session namespaces, and delete sessions. **(design)** Home mounts will widen what a mapped UID reaches; the fence must be widened for them in the same release, and no further.

### T-13 A machine is taken over (ADR-0041)

*Only at sites that list one in `publicPool.machines`; none do by default.*
A privileged container is not a security boundary.

| Goal | Mitigations |
|---|---|
| Take over the node a machine runs on, and from there whatever that node can reach (its other pods, their Secrets, the site's network) | **None that hold** with `privileged: true`: the person has root in a container that can control its node. The site's admins decide who gets it, approving each person for that template. The guides say to offer it only to people you'd trust with the computer, and to give it a node that runs nothing else. |
| Turn the agent, or its stolen token, into privileged code | The agent can't create or change a machine. In the machines' namespace it may only scale the StatefulSets the chart names, write their claims, and read pods. Its fence still refuses it any pod outside session namespaces, and any privileged one inside. Verified by `deploy/k3s-local/machines.sh`. A stolen token can switch machines on and off and say who has one. |
| Have the hub run something of its own on a machine | An order gives a template's name; the site's chart defines the rest. A console template can't be a machine. A hub that is itself compromised can still launch one for anyone whose sign-in it holds, as with sessions (T-1). |
| Read the last person's desktop or Steam sign-in | A machine is one person's at a time, and the next gets a new pod with an empty home, never the old one: the launch waits for it to go. Someone who took over the machine could have left something behind on its node or in its shared storage. |
| Tamper with what others run | **Not prevented:** a machine's `storage` (installed games) is writable by everyone who uses it. |
| Keep a machine for good | The session's idle timeout and longest run, enforced by the agent. Unlike a session's, Kubernetes doesn't enforce the longest run: while the agent is down, a machine stays on. |

## 5. Security defaults (non-negotiable for v1)

- Default-deny API authorization.
- Session pods: non-root, no SA token, Pod Security `restricted`. Machines (ADR-0041) are the exception, and off unless a site defines one.
- NetworkPolicy on and verified, or the site is `Degraded` and runs no sessions (ADR-0026).
- Work orders = intent; pod specs rendered from site templates.
- Mount details and POSIX identities never leave the site.
- Secrets only by reference in values.
- All images and charts pinned; no `:latest`.

## 6. Open questions

1. Can sites verify a user-attested token, not just the hub's signature, so a
   compromised hub can't impersonate users (T-1)? Spike alongside ADR-0005.
2. Tunnel mode TLS: terminate at the hub (simple, hub sees traffic) or SNI
   passthrough to the site (site needs a cert without inbound ACME)? ADR-0003.
3. Egress policy default for sessions: open internet (usable) vs. allowlist
   (safer)? Proposed default: internet allowed, cluster-internal denied;
   sites may tighten.
4. Image signing tooling and whether the chart can require verified signatures
   without a policy engine (ValidatingAdmissionPolicy cannot verify signatures
   on its own. TODO(verify)).
