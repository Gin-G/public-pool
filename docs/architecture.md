# Architecture

> Status: describes what the code does now. Parts that are designed but not
> built are marked **(design)**; [`AGENTS.md`](../AGENTS.md) keeps the full
> list.

Public Pool connects Kubernetes clusters in different places into one pool
and runs remote workloads on them. People sign in once with OIDC; the hub and
each site decide together who can use what.

```text
sign in (OIDC) → pick an app, a site and a size → the site checks and launches →
work in the browser → stop, or let it time out
```

The only workload today is an interactive **session**: VS Code, a terminal, a
Linux desktop, JupyterLab, or any web app a site hosts.

## 1. Big picture

One Helm chart installs either part:

- **Hub** (`role: hub`): sign-in, the consoles, who may use what, the signed
  work orders, and the endpoint sessions are reached through. One per pool.
- **Site** (`role: site`): an agent on a cluster someone already runs. Many
  per pool.
- `role: hub+site` installs both in one cluster.

A site's kube-apiserver is never exposed to the hub. **Every hub↔site
interaction begins with the agent's outbound connection.**

```mermaid
flowchart LR
  U([User's browser])
  IDP[OIDC identity provider]
  subgraph HUB[Hub cluster]
    C[Console<br/>sign-in, people, sites]
    P[Launch pages and sessions API]
    E[Engine<br/>roles, limits, work orders]
    T[Sessions host<br/>tunnel endpoint]
    DB[(Postgres<br/>state and audit log)]
    KH[OpenBao<br/>hub signing key]
  end
  subgraph SITE_A[Site A]
    AG_A[Agent]
    KA[OpenBao<br/>site key]
    S_A[Session pod]
  end
  subgraph SITE_B[Site B, behind NAT]
    AG_B[Agent]
    S_B[Session pod]
  end

  U -- sign in --> C
  C <-- OIDC --> IDP
  U --> P -- internal API --> E
  U -- open a session --> T
  C & E & T --> DB
  E -- sign orders --> KH
  AG_A -- outbound: offers, orders, status, tunnel --> HUB
  AG_B -- outbound: the same --> HUB
  AG_A -- check the person's sign-in --> IDP
  AG_A --> KA
  AG_A --> S_A
  AG_B --> S_B
  T -. through the agent's tunnel .-> S_A
```

## 2. Engine vs. product

The machinery for a pool of clusters is kept apart from what the pool is used
for, so others can reuse it. Both halves are "Public Pool"; there is no
separate engine brand. **`engine/` never imports `product/`.** `cmd/` wires
them together. *(ADR-0001)*

| Concern | `engine/` (generic) | `product/` |
|---|---|---|
| Sites | enrollment, keys and rotation, maintenance, removal | — |
| People | sign-in, roles, site access, approvals per template, limits, the console | — |
| What a site offers | the offer: templates, sizes, health | the kinds a site can run, and their defaults |
| Work | signed orders with an opaque payload, pulled by the agent; status back | payloads `session.v1`, `session-stop.v1` |
| Reaching a workload | the tunnel, one host per site, login-bound access | — |
| At the site | order checks, preflight, network rules | the session backend, pool identity → site account |
| **(design)** | placement framework, CRD controllers | — |

## 3. Hub components

| Component | Responsibility |
|---|---|
| **Console** (`engine/hub/console`) | Server-rendered pages: OIDC sign-in, hosting requests, invitations, `/join`, approvals, people and roles, each site's page (apps, sizes, networks, limits, access, maintenance), bans, audit, and everyone's own settings files *(ADR-0039)*. |
| **Launch pages and sessions API** (`product/services`) | `/app` and `/api/v1/sessions*`: pick an app, a site and a size; list and stop sessions. Python (FastAPI). Decides nothing itself: it calls the engine's internal API. |
| **Engine** | Checks roles, what the site's admins approved for the person *(ADR-0037)*, and limits; signs and queues work orders per site, tracks their state. |
| **Sessions host** (`engine/hub/tunnel`) | Accepts the agents' tunnels, and serves each session on its own site's host, only to the login that owns it. *(ADR-0003, ADR-0023, ADR-0029)* |
| **Database** | Postgres, external by default, bundled as an option. *(ADR-0011)* |
| **OpenBao** | Holds the signing key and never lets it out. *(ADR-0023)* |

The hub has separate listeners: `public` (people), `agent` (sites) and
`internal` (the hub's own services, never exposed), plus metrics. Every
operation in the two OpenAPI specs (`engine/api/openapi.yaml`,
`product/api/openapi.yaml`) declares its listener and roles, and CI checks
them against [the authorization matrix](security/authz-matrix.md). *(ADR-0012)*

The hub can run several replicas. A site's agent keeps its tunnel to one of
them; the database says which, and the others open their streams through it on
a `peers` listener that takes only mutual TLS between live replicas. All other
state is in Postgres. *(ADR-0038)*

## 4. Site agent

The agent is the only component with a hub credential. It:

1. **Joins**: asks for a short code and logs it, waits for the invited site
   admin to confirm it at `/join`, and for an operator's approval. There is
   no auto-enrollment. *(ADR-0014)*
2. **Runs preflight** at start and periodically. While any blocking or gating
   check fails, the site runs **no** sessions. *(ADR-0026)*
3. **Publishes its offer**: its templates, sizes, kinds, health and failing
   checks. *(ADR-0034)*
4. **Pulls work orders** and checks each one: the hub's signature, that it is
   for this site, fresh and not seen before, and the owner's ID token with
   the identity provider. Then the site's own policy: who, which kinds,
   images, sizes and networks.
5. **Maps the person** to an account at the site: one from the site's own map
   (`static`), or a uid of their own (`allocate`). *(ADR-0004)*
6. **Creates the session**: the person's namespace, quota and NetworkPolicy,
   then the pod and Service, from the site's templates. The person's settings
   files, if any, go into the pod's empty home. *(ADR-0039)*
7. **Holds the tunnel**, reports status, and ends sessions that sat idle or
   ran too long. *(ADR-0033)*

What the agent may create is fenced by a ValidatingAdmissionPolicy in the
chart, which holds even against its own stolen token. *(ADR-0028 §2)*

**Tenancy:** one namespace per person, with a pod-count quota and a
NetworkPolicy, under Pod Security `restricted`. **(design)** `LimitRange`, and
Capsule tenants.

**Custom resources (design).** The chart installs CRDs for `SiteOffer`,
`WorkOrder` and `Session`, but nothing
writes them: the agent creates pods directly.

## 5. Flows

### 5.0 How a launch works (the pull model)

Nothing on a member cluster listens for calls from the hub. The hub can only
leave signed instructions that the site's agent picks up, checks, and carries
out with the site's own templates.

```mermaid
flowchart TB
  U([User clicks Launch:<br/>an app, a site, a size]) --> H1
  subgraph HUB[Hub]
    H1{Signed in? May use this site?<br/>Site Ready? Within limits?<br/>App not banned?}
    H1 -- yes --> H3[Write a work order:<br/>which template, which size, for whom]
    H3 --> H4[Sign it for one site ·<br/>expires in 5 min · unique ID ·<br/>carries the person's ID token]
    H4 --> Q[(Queue for the site)]
  end
  subgraph SITE[Site: nothing exposed]
    A1[Agent asks over outbound HTTPS:<br/>any work for me?] --> Q
    Q -->|signed order| A2
    A2{Signature valid? For me?<br/>Unexpired? Not seen before?<br/>ID token valid?}
    A2 -- no --> X[Refuse and report why]
    A2 -- yes --> A3{Site policy: person allowed?<br/>Has an account here?<br/>Kind, image and size allowed?}
    A3 -- no --> X
    A3 -- yes --> A5[Create the pod from the<br/>site's own template]
    A5 --> A6[Ready: report running]
  end
  A6 -->|outbound| H5[Launch page shows Open]
  H5 --> U2([Session opens in the browser,<br/>through the tunnel])
```

What an order can say, inside the signed envelope (issuer, site, expiry,
unique ID, owner's subject, route, the owner's ID token):

```yaml
# session.v1 (SessionPayload in product/sessions/native)
template: { name: code-server, kind: codeServer, image: "…", title: VS Code }
flavor: small
size: { … }          # only if the site's admins set sizes in the console
owner: { email: jane@example.org }
networks: [ … ]      # only ranges the site's chart lets its admins open
timeouts: { idleSeconds: 7200, maxLifetimeSeconds: 604800 }
```

For a template in the site's chart, the site runs its own definition whatever
the order says about it. A console template must fit the site's `console`,
`allowedRegistries` and `requireDigest`. Sizes, networks and timeouts can only
be narrower than the chart allows. There is no field for privileged mode,
host paths, capabilities, UIDs, service accounts, node selection, or raw pod
specs. That holds for machines too (ADR-0041): the order gives only the name of
one the site's chart defines.

**Why pull instead of an API on every cluster:**

| | Hub calls an API on each cluster | Agent pulls from the hub (this design) |
|---|---|---|
| Endpoints exposed on member clusters | One per cluster | **None** |
| Works behind NAT (homes, Codespaces, many offices) | No | Yes |
| Firewall change at each site | Inbound rule | Outbound HTTPS only |
| Who decides what actually runs | Whoever can call the API | The site, from its own templates, on every order |
| What a stolen hub-side credential can do at a site | Whatever the site API allows | Ask for a session the site still checks |

Every agent request carries a proof signed with the site's key, so there is
no token to steal. See [security/credentials.md](security/credentials.md).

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
  Ag->>Hub: publish the offer (templates, sizes, health)
```

With `role: hub+site`, the hub's own cluster skips the invitation and the
code: the hub recognizes the agent's key from a Secret beside it, and an
operator still approves it (ADR-0015).

### 5.2 Launching a session

```mermaid
sequenceDiagram
  autonumber
  actor U as User
  participant Hub
  participant Ag as Site agent
  participant K as Site cluster
  U->>Hub: launch(app, site, size)
  Hub->>Hub: check roles, approvals, limits, bans, site Ready
  Hub->>Hub: sign session.v1 with the person's ID token inside
  Ag->>Hub: any work? (every 5 s)
  Hub-->>Ag: signed order
  Ag->>Ag: verify signature, site, expiry, ID, ID token
  Ag->>Ag: site policy, account mapping
  alt refused
    Ag->>Hub: failed(reason)
  else accepted
    Ag->>K: namespace, quota, NetworkPolicy, pod, Service
    K-->>Ag: pod ready
    Ag->>Hub: running
    U->>Hub: open the session
    Hub->>Hub: signed in, and the owner?
    Hub-->>U: the session, through the agent's tunnel
  end
```

### 5.3 How a session is reached *(ADR-0003, ADR-0018, ADR-0029)*

The browser goes to the site's own host at the hub,
`pool-sessions-<site>.<domain>/s/<route>/`. The hub checks that the login owns
the session, then sends the traffic down the tunnel the agent opened. A
connection that stays open is checked again every 10 seconds.

The hub ends the browser's TLS, so it can see session traffic. The threat
model treats that as a residual risk (T-1). **(design)** Direct mode, where the
browser goes to the site's own ingress and an auth proxy in the pod.

### 5.4 Order states

An order only moves forward, and an ended one never changes; the database
enforces it. *(ADR-0028 §4)*

```mermaid
stateDiagram-v2
  [*] --> queued: signed by the hub
  queued --> delivered: the agent picked it up
  queued --> failed: not picked up in 5 min
  delivered --> running: pod ready
  delivered --> failed: refused, or didn't start
  running --> stopped: stopped by the user, idle, longest run, maintenance
  running --> failed: the session exited
  failed --> [*]
  stopped --> [*]
```

## 6. Trust and the two-key model

1. **The hub authorizes**: the person is signed in, holds a role at that site,
   and is within their limits.
2. **The site enforces**: the agent checks for itself that the order is
   signed by a hub key it trusts, is for it, fresh and unreplayed, and that
   the person really signed in, with a token the identity provider signed.
   Then local policy decides: allow and deny lists, required claims, and
   whether the person has an account there.

Orders carry **intent, not pod specs**. The hub can say "a session of your
`code-server` template, size `small`, for this person". It can't say
"privileged pod with hostPath /". That limits what a compromised hub can do
([threat model T-1](security/threat-model.md)).

Signing keys rotate automatically, and a site waits 7 days before trusting a
new hub key (ADR-0031). **(design)** An offline recovery key, pinned by every
site when it joins, to revoke the hub's keys (ADR-0012).

## 7. Where things live

| Data | Hub | Site |
|---|---|---|
| Identity (OIDC subject, email) and roles | ✓ | what the order carries, and annotations on the person's namespace |
| The person's ID token | with their login and queued launches, for as long as needed (ADR-0027) | in the order, until it expires |
| The person's account at the site (username, UID, GIDs) | the username only | ✓ |
| Templates and sizes | what the site offers, and what its admins added in the console | ✓ the chart's, which always win |
| Session traffic | passes through | ✓ |
| Session files | ✗ | in the pod; gone when it stops |

## 8. Packaging

One chart, `charts/public-pool`, `role: hub | site | hub+site`. It creates
nothing outside its own namespaces unless an admin opts in, bundled
dependencies are off by default, and nothing is auto-detected with Helm
`lookup`: explicit values plus runtime preflight replace detection. See
`charts/public-pool/values.yaml` and `docs/chart-values.md`.
