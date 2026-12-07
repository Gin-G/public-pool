# Architecture

> Status: partly implemented. Enrollment, the console, signed work orders,
> the hub tunnel, sessions and keys in OpenBao exist; datasets, environment
> profiles and placement are still design. [`AGENTS.md`](../AGENTS.md) lists
> what's designed but not built. Decisions marked *(ADR-nnnn)* are final only
> once that ADR is accepted.

public-pool does one job first: **give researchers one central place to launch
a terminal or a UI (code-server, a Linux desktop, any web app a site hosts) right next to large
datasets that would be painful to move.**

```text
log in once (CILogon/ACCESS) → find a dataset or a site → see eligible sites →
launch a session there, with the data mounted and the user's environment applied →
work → stop, or let it idle out
```

## 1. Big picture

There are two kinds of installation of one Helm chart:

- **Hub** (`role: hub`): the portal, the only public API, enrollment, registries,
  placement, the session tunnel endpoint, the audit log. One per pool.
- **Site** (`role: site`): the site agent and its controllers, running on a
  cluster an institution already operates. Many per pool.
- `role: hub+site` installs both in one cluster (homelab PoC, CI).

A member cluster's kube-apiserver is never exposed to the hub. **Every
hub↔site interaction begins with the agent's outbound connection.**

```mermaid
flowchart LR
  R([Researcher browser])
  subgraph IdP[External identity]
    CIL[CILogon<br/>ACCESS IdP]
  end
  subgraph HUB[Hub cluster — role: hub]
    P[Portal]
    API[Public API<br/>default-deny]
    ENR[Enrollment]
    REG[(Registries<br/>sites · offers · datasets · env profiles)]
    PL[Placement]
    WO[Work-order<br/>signer + queue]
    TUN[Tunnel endpoint]
    AUD[(Audit log +<br/>usage records)]
  end
  subgraph SITE_A[Site A cluster — role: site]
    AG_A[Site agent]
    CTL_A[Controllers<br/>Session · DatasetMount ·<br/>UserEnvironment · SiteOffer]
    S_A[Session pod<br/>auth proxy + terminal/code-server]
    D_A[(Dataset<br/>NFS · CephFS · S3 · hostPath)]
    ING_A[Site ingress]
  end
  subgraph SITE_B[Site B — behind NAT, no inbound]
    AG_B[Site agent]
    S_B[Session pod]
  end

  R -- OIDC login --> CIL
  R -- HTTPS --> P --> API
  API --> ENR & REG & PL & WO
  API --> AUD
  AG_A -- outbound: pull signed work orders,<br/>push offers/catalog/status --> API
  AG_B -- outbound: same + tunnel --> TUN
  AG_A --> CTL_A --> S_A
  S_A -- mount as mapped UID/GID --> D_A
  R -- direct mode --> ING_A --> S_A
  R -- tunnel mode --> TUN -. via agent's<br/>outbound tunnel .-> S_B
```

## 2. Engine vs. product

The generic "pool of Kubernetes clusters" machinery is kept apart from the
research-specific features so others can reuse it. Both halves are "Research
Pool"; there is no separate engine brand. **`engine/` never imports
`product/`.** Product code plugs into engine extension points. *(ADR-0001)*

| Concern | `engine/` (generic) | `product/` (public-pool) |
|---|---|---|
| Site lifecycle | enrollment (hosting requests, person-bound invitations, device confirmation), site credentials, rotation, revocation, drain/leave | — |
| Capacity | `SiteOffer` (flavors, labels, health) | capability labels from preflight (e.g. `interface/codeServer`) |
| Work delivery | signed `WorkOrder` envelope with a typed, opaque payload; pull over outbound connection; ack/status | payload types: `session.v1`, `session-stop.v1` |
| Placement | filter/score framework over offers | data-locality filter, identity-mapping eligibility filter |
| Ingress to workloads | hub tunnel (generic L7 reverse tunnel keyed by route ID) | session routes, auth proxy, session tokens |
| Identity | site principal (keypair), hub signing key | CILogon/ACCESS login, pool identity → POSIX identity mapping |
| Catalogs | generic "published resources" channel from site to hub | dataset catalog, user environment profiles |
| Records | audit log interface | pilot metrics (see `docs/pilot-log.md`) |

```mermaid
flowchart TB
  subgraph product[product/]
    portal[portal]
    auth[auth: CILogon/OIDC]
    ds[datasets service]
    env[environments service]
    idm[identity providers<br/>static · ldap · accountAPI]
    sess[sessions/native<br/>pod template + auth proxy]
  end
  subgraph engine[engine/]
    enr[enrollment]
    reg[registry]
    plc[placement framework]
    wo[workorders]
    tun[tunnel]
    agent[agent runtime<br/>join · preflight · controllers]
  end
  product -->|implements plugins:<br/>payload handlers, placement filters,<br/>preflight checks, published-resource kinds| engine
  engine -.->|never imports| product
```

## 3. Hub components

| Component | Responsibility |
|---|---|
| **Portal** | Web UI: login, dataset search, site list with status, launch form, "my sessions". Talks only to the public API. |
| **Public API** | Two OpenAPI specs: `engine/api/openapi.yaml` (enrollment, sites, offers, work orders, placement) and `product/api/openapi.yaml` (auth, datasets, sessions, environments). Default-deny; see `docs/security/authz-matrix.md`. Served on **three listeners**: `public` (portal + product API, for users), `agent` (enrollment, tokens, work orders, tunnel, for site agents), and `internal` (hub-internal only, never exposed). Every operation declares its listener and CI checks it. *(ADR-0012)* |
| **Enrollment** | Hosting requests and invitations issued to a signed-in person, device codes the site admin confirms at `/join`, records the site's public key, operator approval, returns site credential. See `docs/site-enrollment.md` and ADR-0014. |
| **Registries** | Sites + offers; dataset catalog (aggregated metadata only, never mount details); user environment profile pointers and validated renders. |
| **Placement** | Given (user, dataset?, interface, flavor), return eligible sites ranked, or pick one. Eligibility = site healthy ∧ offers interface+flavor ∧ hosts dataset ∧ site reports the user is mappable and allowed. |
| **Work orders** | Signs and queues work orders per site; tracks ack and status. |
| **Tunnel endpoint** | Accepts agent-initiated tunnels and routes session traffic for sites that cannot (or choose not to) serve sessions through their own ingress. *(ADR-0003)* |
| **Audit log + usage** | Every API decision and every work order; session start/stop/duration; preflight and mapping failures (feeds `docs/pilot-log.md`). |
| **Database** | Postgres, external by default, optional bundled operator. *(ADR-0011)* |

## 4. Site agent and controllers

The agent is the only component with a hub credential. It:

1. **Joins**: generates its own keypair, asks the hub for a short join code and logs it, waits for the invited site admin to sign in and confirm that code at the hub's `/join` page and for explicit operator approval, then stores the returned site credential. There is no auto-enrollment in any mode. *(ADR-0002, ADR-0014)*
2. **Runs preflight** at start and periodically (`docs/preflight.md`). While any blocking or gating check fails, the site runs **no** sessions (ADR-0026).
3. **Publishes** its offer to the hub (its own templates, sizes, kinds, what its admins may add in the console, health and failing checks; ADR-0034). **(design)** A dataset catalog, and a `SiteOffer` object in the cluster.
4. **Pulls work orders** over its outbound connection, verifies the hub signature and the owner's ID token, checks local policy (the second key of the two-key model: user lists, kinds, images, sizes, networks, identity map), and creates the session's namespace, NetworkPolicy, pod and Service directly. **(design)** Materializing orders as `WorkOrder` objects.
5. **(design)** Reconciles the product CRDs (`Session`, `UserEnvironment`, `DatasetMount`); today the agent renders session pods itself.
6. **Reports** status back to the hub.
7. **Holds the tunnel** (in `hubTunnel` ingress mode).

Custom resources on the site cluster (schemas only in Phase 0):

| CRD | Owner | Purpose |
|---|---|---|
| `SiteOffer` | engine | What this site offers right now: flavors, interfaces, health, drain state. Hub sees a projection. |
| `WorkOrder` | engine | A verified, locally accepted order from the hub. Immutable spec, status mirrors back. |
| `Session` | product | One interactive session: user, interface, flavor, datasets, environment ref, timeouts. |
| `UserEnvironment` | product | Validated render of a user's environment profile, cached per site. |
| `DatasetMount` | product | Binding of a catalog dataset into a session, with the mapped identity and resolved volume source. |

Tenancy today: one namespace per person with a pod-count `ResourceQuota` and a `NetworkPolicy`, under Pod Security `restricted`. **(design)** `LimitRange`, and Capsule tenants (`platform.tenancy`).

## 5. Flows

### 5.0 How a launch from the portal works (the pull model)

Nothing on a member cluster listens for calls from the hub. The hub can't reach
into a site; it can only leave signed instructions that the site's agent picks
up, checks, and carries out with the site's own templates.

```mermaid
flowchart TB
  U([Researcher clicks<br/>Launch code-server on ERA5]) --> H1
  subgraph HUB[Hub]
    H1[Check login and role<br/>authz matrix] --> H2[Placement: which sites<br/>host ERA5, offer code-server,<br/>and can map this user?]
    H2 --> H3[Write work order — intent only:<br/>session · codeServer · flavor small ·<br/>dataset era5-sample · user sub]
    H3 --> H4[Sign it · address it to one site ·<br/>expires in 5 min · unique ID]
    H4 --> Q[(Queue for site A)]
  end
  subgraph SITE[Site A — nothing exposed]
    A1[Agent: outbound HTTPS<br/>'any work for me?'] -->|long-poll| Q
    Q -->|signed order| A2
    A2{Signature valid? For me?<br/>Unexpired? Not seen before?}
    A2 -- no --> X[Reject + report reason]
    A2 -- yes --> A3{Local policy:<br/>user maps to a UID?<br/>dataset allowed?<br/>quota, allocation, drain?}
    A3 -- no --> X
    A3 -- yes --> A4[Create Session object<br/>in the site's own cluster]
    A4 --> A5[Controller renders the pod from<br/>the site's prebaked template:<br/>image, securityContext, mounts, limits]
    A5 --> A6[Pod running → agent reports<br/>status + session URL]
  end
  A6 -->|outbound| H5[Hub shows the link in<br/>My sessions]
  H5 --> U2([Researcher opens session<br/>with a one-time token])
```

What a work order can and can't say:

```yaml
# Everything a work order can say (product/api/openapi.yaml, session.v1):
# (product/api/openapi.yaml, SessionWorkOrderPayload; additionalProperties: false)
payloadType: session.v1
payload:
  sessionId: s-7f3a
  subject: { sub: "http://cilogon.org/serverA/users/0000000" }   # never a UID
  interface: codeServer          # must be one the site offers
  flavor: small                  # must be one the site offers
  datasets: [era5-sample]        # must be in the site's own catalog
  environment: { ref: "...", renderDigest: "sha256:...", image: "...@sha256:..." }  # image must pass the site allowlist
  timeouts: { idle: 2h, maxLifetime: 24h }                        # capped by site policy
  route: { host: s-7f3a.sessions.pool.example.org }
# There is no field for: privileged mode, hostPath, capabilities, UIDs,
# service accounts, node selection, or raw pod specs.
```

**Why pull instead of an API on every cluster:**

| | Hub calls an API on each cluster | Agent pulls from the hub (this design) |
|---|---|---|
| Endpoints exposed on member clusters | One per cluster | **None** |
| Works behind NAT (Codespaces, many campuses) | No | Yes |
| Firewall change at each institution | Inbound rule | Outbound HTTPS only |
| Who decides what actually runs | Whoever can call the API | The site, from its own templates, on every order |
| What a stolen hub-side credential can do at a site | Whatever the site API allows | Ask for a prebaked session the site still checks |

Credentials on this path are short-lived and key-bound: work orders last 5
minutes and are single-use, agent tokens last 15 minutes and need the agent's
private key, and keys rotate automatically. See
[ADR-0012](adr/0012-credential-lifecycle.md) and
[security/credentials.md](security/credentials.md).

### 5.1 Site enrollment

```mermaid
sequenceDiagram
  autonumber
  actor Op as Pool operator
  participant Hub
  actor Adm as Site admin
  participant Ag as Site agent
  Adm->>Hub: sign in (OIDC), ask to host a site (hosting request)
  Op->>Hub: sign in, approve the hosting request, or invite the person directly
  Hub-->>Adm: invitation under My sites (site name, hub URL, recovery key pin)
  Adm->>Ag: install chart (role: site) with those values, nothing secret
  Ag->>Ag: preflight (fail fast)
  Ag->>Ag: generate keypair (private key never leaves the cluster)
  Ag->>Hub: startDeviceEnrollment(site name, versions, preflight summary), DPoP-signed
  Hub-->>Ag: user code (e.g. WDJB-MJHT, 10 min), /join URL
  Ag->>Ag: log the code
  Adm->>Hub: /join: enter code, check cluster details (kube-system UID), confirm
  Hub->>Hub: join request (bound to key, invitation, person)
  Op->>Hub: approve site (sees who confirmed, fresh login)
  Ag->>Hub: poll (getDeviceEnrollment, then getEnrollmentStatus, DPoP-signed)
  Hub-->>Ag: site credential, hub signing public key(s)
  Ag->>Hub: publish SiteOffer + dataset catalog metadata
```

### 5.2 Launching a session

```mermaid
sequenceDiagram
  autonumber
  actor U as Researcher
  participant Hub
  participant Ag as Site agent
  participant K as Site cluster
  U->>Hub: search datasets / pick site
  Hub-->>U: eligible sites (placement)
  U->>Hub: launch(interface, flavor, dataset, site?)
  Hub->>Hub: authorize (authz matrix) + choose site
  Hub->>Hub: sign WorkOrder{session.v1, pool sub, claims, datasets, env ref}
  Ag->>Hub: pull work orders (long-poll/stream)
  Hub-->>Ag: signed WorkOrder
  Ag->>Ag: verify signature, expiry, audience = this site
  Ag->>Ag: local policy: user allowed? mappable? dataset allowed? quota?
  alt rejected locally
    Ag->>Hub: status: rejected(reason)
  else accepted
    Ag->>K: create WorkOrder → Session → namespace, DatasetMounts, pod
    K-->>Ag: pod ready
    Ag->>Hub: status: running, route
    Hub-->>U: session URL + short-lived session token
    U->>K: open URL (site ingress, or via hub tunnel)
    Note over U,K: auth proxy in the pod validates the hub-issued token
  end
```

### 5.3 Session data path: direct vs tunnel *(ADR-0003)*

```mermaid
flowchart LR
  B([Browser])
  subgraph direct[ingress.mode: ingress / gatewayAPI]
    I[Site ingress<br/>TLS at site] --> AP1[Auth proxy] --> IF1[terminal / code-server]
  end
  subgraph tunnel[ingress.mode: hubTunnel]
    T[Hub tunnel endpoint<br/>TLS at hub] == agent-initiated<br/>outbound connection ==> AG[Site agent] --> AP2[Auth proxy] --> IF2[terminal / code-server]
  end
  B --> I
  B --> T
```

Tunnel mode is **core**, not optional: Phase 2 sites (k3s in GitHub
Codespaces) are behind NAT with no inbound access. In tunnel mode the hub
terminates browser TLS and can see session traffic; the threat model treats this
as a residual risk (`docs/security/threat-model.md`, T-1).

### 5.4 Session lifecycle

```mermaid
stateDiagram-v2
  [*] --> Requested
  Requested --> Rejected: hub authz or site policy
  Requested --> Scheduling: site accepted
  Scheduling --> Starting: namespace + mounts + pod created
  Starting --> Failed: mount / image / mapping error
  Starting --> Running: readiness OK
  Running --> Stopping: user stop · idle timeout · max lifetime · site drain · hub revoke
  Stopping --> Stopped
  Rejected --> [*]
  Failed --> [*]
  Stopped --> [*]
```

## 6. Trust and the two-key model

1. **The hub authorizes**: the user is authenticated, holds the right role, and the requested dataset is visible to them in the catalog.
2. **The site enforces**: the agent independently checks that the order is validly signed, addressed to it, unexpired, unreplayed, that the user maps to a local POSIX identity, that the identity may mount each requested dataset, and that local policy (allow/deny lists, quotas, drain state) permits it.

The hub's signing keys rotate automatically. An **offline recovery key**, held by
the pool operator and pinned by every site at enrollment, can revoke them if the
hub is compromised (ADR-0012).

Work orders carry **intent, not pod specs**. The hub can say "session, interface
`codeServer`, flavor `small`, dataset `era5-sample`, environment digest X". It
cannot say "privileged pod with hostPath /". Pod specs are rendered at the site
from site-controlled templates. This limits what a compromised hub can do.

## 7. Where things live

| Data | Hub | Site |
|---|---|---|
| Pool identity (`sub`) and login claims | ✓ | only what the work order carries |
| POSIX identity (username, UID, GIDs) | ✗ (only a boolean "mappable" and failure counts) | ✓ |
| Dataset metadata (id, title, size, access rule) | ✓ | ✓ |
| Dataset mount details (server, path, bucket, credentials) | **✗ never** | ✓ |
| Env profile | pointer + validated render | rendered `UserEnvironment` cache |
| Session traffic | only in tunnel mode | ✓ |

## 8. Packaging

One chart, `charts/public-pool`, `role: hub | site | hub+site`. Brownfield-safe:
it creates nothing outside its own namespaces unless an admin opts in, bundled
dependencies are off by default, and nothing is auto-detected with Helm `lookup`.
Explicit values plus runtime preflight replace detection. See
`charts/public-pool/values.yaml` and `docs/chart-values.md`.
