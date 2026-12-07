# Sessions

> Status: **First slice implemented** ([ADR-0016](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0016-first-session-slice.md)):
> each site's own templates
> ([ADR-0034](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0034-sites-own-templates.md)), of the kinds code-server, web
> terminal (ttyd), desktop (XFCE through noVNC), JupyterLab, and `web` (any
> HTTP app);
> launch, open, and stop from the hub's **Launch** page (`/app`); sessions
> reached through the hub tunnel at `pool-sessions-<site>.<baseDomain>/s/<route>/`
> ([ADR-0018](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0018-session-paths.md), [ADR-0029](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0029-sessions-host-per-site.md)), opened only for the owner's hub
> login; work orders signed by the hub and carrying the owner's sign-in, which
> the site verifies; session networks closed to the cluster
> ([ADR-0023](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0023-security-hardening.md)); pods run as the user's mapped
> account in a per-user namespace. Not yet: datasets, environment profiles,
> idle/max-lifetime enforcement, the auth-proxy sidecar (direct ingress).
>
> Interface technology: [ADR-0007](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0007-web-terminal-and-desktop.md).
> Ingress: [ADR-0003](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0003-session-ingress.md). Future backends:
> [ADR-0009](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0009-future-launch-backends.md).

A session is **one pod** at one site, running one interface for one user, next
to the datasets they asked for.

## Interfaces

| Interface | Phase | Notes |
|---|---|---|
| `terminal` | 1 | Web terminal. Technology in ADR-0007. |
| `codeServer` | 1 | code-server (VS Code in the browser). |
| `jupyterlab` | 3 | Same pattern: one port behind the auth proxy. |
| `desktop` | 3 | KasmVNC or noVNC, in ADR-0007. Must be checked against Pod Security `restricted`. |

An interface appears in the site's offer only if listed in
`publicPool.sessions.interfaces` **and** `PF-INTERFACE/<name>` passed.

## Pod anatomy

```mermaid
flowchart LR
  subgraph pod[Session pod — namespace rp-s-…]
    direction TB
    i1[init: identity<br/>passwd/group overlay]
    i2[init: environment<br/>apply UserEnvironment render]
    AP[auth-proxy sidecar<br/>:8443 → interface]
    IF[interface container<br/>terminal / code-server]
  end
  D1[(dataset A ro)] --> IF
  D2[(dataset B ro)] --> IF
  S[(scratch: emptyDir or PVC)] --> IF
  H[(home: optional)] -.-> IF
  ING[site ingress or<br/>hub tunnel via agent] --> AP --> IF
```

| Part | Detail |
|---|---|
| Namespace | Per user (or per project later), `namespaces.sessionPrefix` + the person's username at the site, e.g. `rp-s-jdoe` ([ADR-0020](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0020-readable-namespaces-owner-email.md)); labelled `public-pool.io/user`, annotated with their email, subject and uid. Find one with `kubectl get ns -l public-pool.io/user=<name>`. ResourceQuota, LimitRange, default-deny NetworkPolicy, Pod Security label `sessions.podSecurityLevel`. Or a Capsule tenant (`platform.tenancy`). |
| Identity init | Writes the passwd/group overlay for the mapped identity ([identity-mapping.md §6.4](identity-mapping.md)). |
| Environment init | Applies the `UserEnvironment` render: dotfiles clone and install, shell, package env files ([user-environment-profile.md](user-environment-profile.md)). Runs as the mapped user with the same restrictions as the session. |
| Interface container | The user's base image (if allowed and by digest) or the site's interface image. Runs as the mapped UID/GID/groups. |
| Auth proxy | `public-pool-auth-proxy`. The only port the Service exposes. |
| Dataset mounts | One `DatasetMount` per requested dataset. Read-only by default, at `/data/<id>` unless `mountPath` is set. No `fsGroup` ([identity-mapping §6.2](identity-mapping.md)). |
| Scratch | `platform.storage.sessionScratch`. Ephemeral unless the site offers persistence (later). |
| Home | Only if `sessions.homeMount.enabled`. |
| Kubernetes API | **None.** `automountServiceAccountToken: false`, and the namespace has no RoleBindings for the session's ServiceAccount. |
| Security context | Non-root, mapped IDs, `allowPrivilegeEscalation: false`, drop ALL capabilities, `RuntimeDefault` seccomp, `supplementalGroupsPolicy: Strict` (always; a node whose runtime can't honour it rejects the pod, ADR-0026). |
| Resources | From the chosen flavor (request = limit). |

The pod spec is rendered **at the site** from site-owned templates
(`product/sessions/native/`). The work order carries only intent
([architecture §6](https://github.com/Gin-G/public-pool-src/blob/main/docs/architecture.md)).

## Reaching a session

Through the hub tunnel, every session is served under **its own path on its
site's sessions host**, `https://pool-sessions-<site>.<baseDomain>/s/<route>/`
([ADR-0018](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0018-session-paths.md), [ADR-0029](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0029-sessions-host-per-site.md)).
A sessions host is never the hub's own host, so code running in a session
can't act on the console (threat model T-4), and each site has its own, so
a session at one site can't reach the same person's sessions at another: the
hub serves a route only on its own site's host. The route is an unguessable
ID, not the user's name. Each session's sign-in cookie is scoped to its path.
Each site's sessions host needs a DNS record, added when the site is
approved, by the operator or by the hub through ExternalDNS
(`platform.dns.externalDNS.sessionRecords`); the Ingress routes
`*.<domain>` to the hub (no wildcard DNS).

Interfaces either serve under their prefix (JupyterLab `base_url`, ttyd
`-b`) or ask the hub to strip it (code-server and the desktop, which use
relative URLs; a `web` template says which with its `stripPrefix`); the site
reports which with `stripPrefix` when the session is running. The desktop's
noVNC page finds its WebSocket under the session's path.

Whatever a session sends stays inside its own path (ADR-0026 §2). The hub
drops `Service-Worker-Allowed`, so a session's service worker can only control
`/s/<route>/`, never the whole sessions host. It also drops `Clear-Site-Data`.
Every `Set-Cookie` loses its `Domain` and is scoped under `/s/<route>/`, and
cookies named `__Secure-rp_*` or `__Host-*` are dropped. A WebSocket, or any
request other than GET, HEAD or OPTIONS, whose `Origin` isn't the sessions
host is refused.

The path must mean the same to the browser as to the hub (ADR-0028 §3): the
sessions host refuses an escaped `/`, `\` or `.` (`%2F`, `%5C`, `%2E`), `.`
and `..` segments, `//` and backslashes, with 400. Otherwise
`/s/<route>%2Fsw.js` would reach a session while the browser saw a script in
`/s/`, whose service worker could cover every session. A service worker's
script (`Service-Worker: script`) must come from its own session's path.

Within one site, a person's sessions still share an origin, so script in one
of them can read their others at that site; path confinement can't stop that.
Across sites it can't (ADR-0029).

Direct mode (`platform.ingress.sessionHostTemplate`, one host per session) is
not implemented yet.

| Mode | Path |
|---|---|
| `ingress` / `gatewayAPI` | Browser → site ingress (TLS at the site) → auth proxy → interface |
| `hubTunnel` | Browser → hub tunnel endpoint (TLS at the hub) → agent's outbound tunnel → auth proxy → interface |

### Opening a session: only for the owner's hub login (ADR-0023)

```mermaid
sequenceDiagram
  autonumber
  actor U as Browser
  participant P as Sessions host (hub proxy)
  participant C as Hub console
  U->>P: GET /s/<route>/ (no session cookie)
  P-->>U: Set-Cookie __Secure-rp_st_<route>=state (Path=/s/<route>/, 10m) + redirect to C /sessions/authorize?route&state
  U->>C: GET /sessions/authorize (console login cookie)
  C->>C: signed in? the route's owner? still allowed at the site?
  C-->>U: redirect to P /s/<route>/_rp/auth?code=…&state=… (code: 60s, once, bound to this login + hash(state))
  U->>P: GET /_rp/auth?code&state (state cookie)
  P->>P: state == cookie; spend the code
  P-->>U: Set-Cookie __Secure-rp_s_<route> (HttpOnly, Secure, Lax, Path=/s/<route>/) + redirect to /s/<route>/
  U->>P: traffic with the cookie: checked against the owner AND a live console login, every request
```

- A link to someone else's session fails at the console: the person signed in
  isn't its owner. The attempt is audited as an alert (`sessions.open-denied`).
- A forwarded `_rp/auth` link fails at the proxy: the other browser has no
  matching state cookie.
- Signing out of the hub, or the console login expiring or idling out (1h),
  ends access to every session it opened. Using a session counts as activity
  on that login.
- Residual: one person's sessions at the same site share an origin, so a
  page in one of them can reach another of theirs there (sessions at other
  sites are in other origins, ADR-0029).
- An open connection (a terminal's WebSocket, a stream) is authorized again
  every 10 seconds and closed once its owner's console login no longer opens
  the session: signed out, idled out, expired, suspended, or the session
  stopped. Only what the browser sends over it counts as using the login, so
  a tab left open untouched lets the login idle out.

## Session networks (ADR-0023)

Each session namespace gets a NetworkPolicy. Egress:

- **DNS:** only to the cluster DNS pods (`platform.networkPolicy.sessions.dns`),
  on port 53.
- **Public internet:** if `internet: true`, minus every private, shared,
  loopback, link-local (incl. cloud metadata), multicast and reserved range,
  IPv4 and IPv6, plus `denyCIDRs`. Sessions never reach the cluster.
- **Allowed networks:** what the site admin lists in `allowedNetworks`
  (e.g. HPC login nodes on 22/TCP), plus what the site's admins add in the
  hub console, inside the chart's `hubAllowedWithin`. No range may contain a
  cluster address, loopback, link-local or multicast. The agent re-checks
  every entry.

Ingress is allowed only from the agent (the tunnel). The policy is updated at
every launch. `PF-SESSION-EGRESS` fails if the agent's pod IP, the
kube-apiserver Service IP, or a node IP isn't denied.

## Lifetime

| Trigger | Source | Behavior |
|---|---|---|
| User stop | `stopSession` | Hub sends a `session-stop.v1` work order. The pod is deleted. Scratch is removed. |
| Idle | The site's idle timeout: its own in the console, else the pool's, capped by its chart (ADR-0033) | The agent sees what the browser sends through the tunnel and stops a session that has had nothing for that long (reason `IdleTimeout`). A computation in a closed tab counts as idle. |
| Max lifetime | The site's longest run, set the same way (ADR-0033) | The pod's `activeDeadlineSeconds`: Kubernetes ends it; the agent reports it (`MaxLifetime`). |
| Interface exits | The pod ends on its own | The agent reports it (`Exited`) and cleans up. |
| Signed out of the hub | Logout, login idle or expiry | Open connections are closed within 10s; the session keeps running for when its owner signs in again. |
| Maintenance cordon | A cordon window in the console (ADR-0024) | No new sessions at the site; running ones continue until they reach their own limits. |
| Maintenance drain | A drain window in the console (ADR-0024) | At its start the hub sends every live session at the site a `session-stop.v1` order (reason `Maintenance`). |
| Site drain | `policy.drain` **(design)** | Running sessions continue until they reach their own limits. |
| Site removed | Console Remove (ADR-0024) | Refused while sessions are live unless forced; forced, the hub marks them stopped and uninstalling the release removes them. |
| Site lost | `engine.hub.siteLostAfter` | Hub marks the session `Lost`. The site keeps enforcing its own limits. |

Limits are **site policy**. A user can ask for less but never for more.

## `Session` CRD lifecycle

**(design)** The agent doesn't create `Session` objects yet; it renders the
pod directly (above).

`public-pool.io/v1alpha1, Kind=Session`, created by the agent from an
accepted `WorkOrder` (payload `session.v1`).

```mermaid
stateDiagram-v2
  [*] --> Pending: WorkOrder accepted
  Pending --> Provisioning: namespace, quota, netpol ready
  Provisioning --> Starting: DatasetMounts bound, UserEnvironment resolved, pod created
  Provisioning --> Failed: mapping / dataset / quota error
  Starting --> Running: pod Ready + route Ready
  Starting --> Failed: image pull / mount / init error
  Running --> Stopping: stop · idle · maxLifetime · revoke
  Stopping --> Stopped
  Failed --> [*]
  Stopped --> [*]
```

Each failure sets `status.reason` to a **reason code** (`unmapped`,
`dataset-denied`, `idmap-mismatch`, `image-pull`, `mount-failed`,
`quota-exceeded`, `provider-unavailable`, …), which is reported to the hub
(`reportWorkOrderStatus`) and counted in [pilot metrics](https://github.com/Gin-G/public-pool-src/blob/main/docs/pilot-log.md).

Sketch of the spec (the authoritative schema is in `product/crds/`):

```yaml
apiVersion: public-pool.io/v1alpha1
kind: Session
metadata: { name: s-7f3a…, namespace: rp-s-… }
spec:
  workOrderRef: wo-…
  owner: { sub: "…" }                       # pool identity; site identity resolved by controller
  interface: codeServer
  flavor: small
  datasets: [sample-era5-subset]
  environmentRef: { name: ue-…, digest: "sha256:…" }
  limits: { idleTimeout: 2h, maxLifetime: 24h }
status:
  phase: Running
  route: { host: "…sessions.example.org", mode: ingress }
  startedAt: …
  lastActivity: …
  reason: ""
```

## Launch backends

Sessions sit behind one adapter interface so other backends can be added later
([ADR-0009](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0009-future-launch-backends.md)). Only `native` is scaffolded.

```text
type Backend interface {
    Name() string                                      // "native"
    Capabilities(ctx) (interfaces []string, err)       // feeds SiteOffer
    Launch(ctx, SessionSpec, SiteIdentity) (Handle, error)
    Status(ctx, Handle) (Phase, Route, Activity, error)
    Stop(ctx, Handle, reason string) error
}
```

`native` implements this with the pod described above. Coder and Open OnDemand
would map the same calls onto their own APIs. TODO(verify) the feasibility of
each in ADR-0009.
