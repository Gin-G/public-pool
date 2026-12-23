# Sessions

> Status: **First slice implemented**: each site's own templates, of the kinds code-server, web
> terminal (ttyd), desktop (XFCE through noVNC), JupyterLab, and `web` (any
> HTTP app);
> launch, open, and stop from the hub's **Launch** page (`/app`); sessions
> reached through the hub tunnel at `pool-sessions-<site>.<baseDomain>/s/<route>/`, opened only for the owner's hub
> login; work orders signed by the hub and carrying the owner's sign-in, which
> the site verifies; session networks closed to the cluster; pods run as the user's mapped
> account in a per-user namespace, and end at their time limits. Not built,
> **(design)**: home mounts, and the auth-proxy sidecar (direct ingress).

A session is **one pod** at one site, running one interface for one user.

## Interfaces

A site runs the kinds listed in `publicPool.sessions.interfaces`:

| Kind | Runs |
|---|---|
| `codeServer` | VS Code in the browser (code-server) |
| `terminal` | A shell in the browser (ttyd) |
| `desktop` | A Linux desktop (XFCE and Firefox through noVNC) |
| `jupyterlab` | JupyterLab |
| `web` | Any image that serves HTTP on the port its template names |

A site may also offer **machines** (`publicPool.machines`, kind `machine`,
[ADR-0041](adr/0041-machines.md)), which aren't session pods: the chart defines
each one whole, privileges included, and the agent switches it on for one
person at a time. The rest of this page is about sessions; a machine shares
their approvals, tunnel, sign-in, idle timeout and longest run.

Every image, `web` included, must work as an arbitrary non-root uid and hold
`/bin/sh` and `awk`: the init container runs them from the session's own image
to write the person's user and group names. Distroless images don't work.

If a session can't start (its image can't be pulled, or its setup fails), the
site reports why and removes the pod at once.

## Pod anatomy

The auth proxy, scratch PVC, home and LimitRange below are **(design)**. Today a pod is the identity init, a second
init for settings files when the person has any, and the interface container,
with emptyDir volumes, reached only by the agent.

```mermaid
flowchart LR
  subgraph pod[Session pod — namespace pp-s-…]
    direction TB
    i1[init: identity<br/>passwd/group overlay]
    AP[auth-proxy sidecar<br/>:8443 → interface]
    IF[interface container<br/>terminal / code-server]
  end
  S[(scratch: emptyDir or PVC)] --> IF
  H[(home: optional)] -.-> IF
  ING[site ingress or<br/>hub tunnel via agent] --> AP --> IF
```

| Part | Detail |
|---|---|
| Namespace | Per user (or per project later), `namespaces.sessionPrefix` + the person's username at the site, e.g. `pp-s-jdoe`; labelled `public-pool.io/user`, annotated with their email, subject and uid. Find one with `kubectl get ns -l public-pool.io/user=<name>`. ResourceQuota, LimitRange, default-deny NetworkPolicy, Pod Security label `sessions.podSecurityLevel`. Or a Capsule tenant (`platform.tenancy`). |
| Identity init | Writes the passwd/group overlay for the mapped identity ([identity-mapping.md §6.4](identity-mapping.md)). |
| Settings init | Only if the person keeps settings files at the hub: writes them into the empty home, mode 0600. The session's own image and restrictions, the home volume only. The agent checks paths and sizes again and refuses the launch (`SettingsInvalid`) if they're wrong. |
| Interface container | The template's image. Runs as the mapped UID/GID/groups. |
| Auth proxy | `public-pool-auth-proxy`. The only port the Service exposes. |
| Scratch | `platform.storage.sessionScratch`. Ephemeral unless the site offers persistence (later). |
| Home | Only if `sessions.homeMount.enabled`. |
| Kubernetes API | **None.** `automountServiceAccountToken: false`, and the namespace has no RoleBindings for the session's ServiceAccount. |
| Security context | Non-root, mapped IDs, `allowPrivilegeEscalation: false`, drop ALL capabilities, `RuntimeDefault` seccomp, `supplementalGroupsPolicy: Strict` (always; a node whose runtime can't honour it rejects the pod). |
| Resources | From the chosen flavor (request = limit). |

The pod spec is rendered **at the site** from site-owned templates.
The work order carries only intent.

## Reaching a session

Through the hub tunnel, every session is served under **its own path on its
site's sessions host**, `https://pool-sessions-<site>.<baseDomain>/s/<route>/`.
A sessions host is never the hub's own host, so code running in a session
can't act on the console, and each site has its own, so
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

Whatever a session sends stays inside its own path. The hub
drops `Service-Worker-Allowed`, so a session's service worker can only control
`/s/<route>/`, never the whole sessions host. It also drops `Clear-Site-Data`.
Every `Set-Cookie` loses its `Domain` and is scoped under `/s/<route>/`, and
cookies named `__Secure-pp_*` or `__Host-*` are dropped. A WebSocket, or any
request other than GET, HEAD or OPTIONS, whose `Origin` isn't the sessions
host is refused.

The path must mean the same to the browser as to the hub: the
sessions host refuses an escaped `/`, `\` or `.` (`%2F`, `%5C`, `%2E`), `.`
and `..` segments, `//` and backslashes, with 400. Otherwise
`/s/<route>%2Fsw.js` would reach a session while the browser saw a script in
`/s/`, whose service worker could cover every session. A service worker's
script (`Service-Worker: script`) must come from its own session's path.

Within one site, a person's sessions still share an origin, so script in one
of them can read their others at that site; path confinement can't stop that.
Across sites it can't.

Direct mode (`platform.ingress.sessionHostTemplate`, one host per session) is
not implemented yet.

| Mode | Path |
|---|---|
| `ingress` / `gatewayAPI` | Browser → site ingress (TLS at the site) → auth proxy → interface |
| `hubTunnel` | Browser → hub tunnel endpoint (TLS at the hub) → agent's outbound tunnel → auth proxy → interface |

### Opening a session: only for the owner's hub login

```mermaid
sequenceDiagram
  autonumber
  actor U as Browser
  participant P as Sessions host (hub proxy)
  participant C as Hub console
  U->>P: GET /s/<route>/ (no session cookie)
  P-->>U: Set-Cookie __Secure-pp_st_<route>=state (Path=/s/<route>/, 10m) + redirect to C /sessions/authorize?route&state
  U->>C: GET /sessions/authorize (console login cookie)
  C->>C: signed in? the route's owner? still allowed at the site?
  C-->>U: redirect to P /s/<route>/_pp/auth?code=…&state=… (code: 60s, once, bound to this login + hash(state))
  U->>P: GET /_pp/auth?code&state (state cookie)
  P->>P: state == cookie; spend the code
  P-->>U: Set-Cookie __Secure-pp_s_<route> (HttpOnly, Secure, Lax, Path=/s/<route>/) + redirect to /s/<route>/
  U->>P: traffic with the cookie: checked against the owner AND a live console login, every request
```

- A link to someone else's session fails at the console: the person signed in
  isn't its owner. The attempt is audited as an alert (`sessions.open-denied`).
- A forwarded `_pp/auth` link fails at the proxy: the other browser has no
  matching state cookie.
- Signing out of the hub, or the console login expiring or idling out (1h),
  ends access to every session it opened. Using a session counts as activity
  on that login.
- Residual: one person's sessions at the same site share an origin, so a
  page in one of them can reach another of theirs there (sessions at other
  sites are in other origins).
- An open connection (a terminal's WebSocket, a stream) is authorized again
  every 10 seconds and closed once its owner's console login no longer opens
  the session: signed out, idled out, expired, suspended, or the session
  stopped. Only what the browser sends over it counts as using the login, so
  a tab left open untouched lets the login idle out.

## Session networks

Each session namespace gets a NetworkPolicy. Egress:

- **DNS:** only to the cluster DNS pods (`platform.networkPolicy.sessions.dns`),
  on port 53.
- **Public internet:** if `internet: true`, minus every private, shared,
  loopback, link-local (incl. cloud metadata), multicast and reserved range,
  IPv4 and IPv6, plus `denyCIDRs`. Sessions never reach the cluster.
- **Allowed networks:** what the site admin lists in `allowedNetworks`
  (e.g. a build server on 22/TCP), plus what the site's admins add in the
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
| Idle | The site's idle timeout: its own in the console, else the pool's, capped by its chart | The agent sees what the browser sends through the tunnel and stops a session that has had nothing for that long (reason `IdleTimeout`). A computation in a closed tab counts as idle. |
| Max lifetime | The site's longest run, set the same way | The pod's `activeDeadlineSeconds`: Kubernetes ends it; the agent reports it (`MaxLifetime`). |
| Interface exits | The pod ends on its own | The agent reports it (`Exited`) and cleans up. |
| Signed out of the hub | Logout, login idle or expiry | Open connections are closed within 10s; the session keeps running for when its owner signs in again. |
| Maintenance cordon | A cordon window in the console | No new sessions at the site; running ones continue until they reach their own limits. |
| Maintenance drain | A drain window in the console | At its start the hub sends every live session at the site a `session-stop.v1` order (reason `Maintenance`). |
| Site drain | `policy.drain` **(design)** | Running sessions continue until they reach their own limits. |
| Site removed | Console Remove | Refused while sessions are live unless forced; forced, the hub marks them stopped and uninstalling the release removes them. |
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
  Provisioning --> Starting: pod created
  Provisioning --> Failed: mapping / quota error
  Starting --> Running: pod Ready + route Ready
  Starting --> Failed: image pull / mount / init error
  Running --> Stopping: stop · idle · maxLifetime · revoke
  Stopping --> Stopped
  Failed --> [*]
  Stopped --> [*]
```

Each failure sets `status.reason` to a **reason code** (`unmapped`,
`idmap-mismatch`, `image-pull`, `mount-failed`,
`quota-exceeded`, `provider-unavailable`, …), which is reported to the hub
(`reportWorkOrderStatus`) and counted in the hub's [metrics](metrics.md).

Sketch of the spec (the authoritative schema is in
[`charts/public-pool/files/crds/`](../charts/public-pool/files/crds/)):

```yaml
apiVersion: public-pool.io/v1alpha1
kind: Session
metadata: { name: s-7f3a…, namespace: pp-s-… }
spec:
  workOrderRef: wo-…
  owner: { sub: "…" }                       # pool identity; site identity resolved by controller
  interface: codeServer
  flavor: small
  limits: { idleTimeout: 2h, maxLifetime: 24h }
status:
  phase: Running
  route: { host: "…sessions.example.org", mode: ingress }
  startedAt: …
  lastActivity: …
  reason: ""
```
