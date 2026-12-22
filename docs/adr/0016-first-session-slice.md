# ADR-0016: First session slice: site templates, offers, work orders, hub tunnel

- **Status:** Accepted (2026-11-18). Choices by the project lead: product
  services in Python/FastAPI (ADR-0006 as written); sessions reached through
  the hub; operators and site contacts may launch for now; templates
  JupyterLab, web terminal, and code-server.
- **Date:** 2026-11-18
- **Deciders:** project lead
- **Related:** ADR-0001, ADR-0003, ADR-0006, ADR-0007, ADR-0012, docs/sessions.md, threat model T-1, T-4

## Context

Sites can join (ADR-0014/0015), but nothing runs on them yet. To test Research
Pool as a user, the smallest useful path is: sign in, pick a template a site
offers, launch it, open it in the browser, stop it. That needs pieces in the
engine (offers, work orders, a tunnel), at the site (templates, rendering the
session), and in the product (the sessions API and a launch page).

## Decision

### Templates are site-owned

A site enables interfaces in `publicPool.sessions.interfaces`
(`jupyterlab`, `terminal`, `codeServer`) and pins each image in
`publicPool.sessions.images`. The agent knows how to run each interface
(command, port, environment); the site chooses the image and the sizes
(`engine.site.capacity.flavors`). The hub never sends a pod spec (T-1).

Defaults (pinned; sites may replace them with compatible images):
`quay.io/jupyter/minimal-notebook:lab-4.6.6`, `docker.io/tsl0922/ttyd:1.7.8`,
`docker.io/codercom/code-server:4.145.2`.

### Offers and heartbeat (engine)

Every minute the agent publishes its offer (`publishOffer`, DPoP-signed with
the site key): interfaces, flavors, capacity, preflight summary, versions.
The hub stores it with the time, which also gives each site a health state
(Ready / Degraded / NotReady from preflight; Unreachable after 3 missed
heartbeats). The console shows it.

### Work orders (engine)

Generic and intent-only: `{type: session.v1 | session-stop.v1, owner, payload}`
for one site. Product services create them on the internal API; the agent
pulls its own (`pullWorkOrders`, DPoP) and reports status (`reportWorkOrderStatus`).
**Signing work orders with a hub key (ADR-0012) is not in this slice**: orders
travel over TLS to an authenticated agent, and the site renders pods from its
own templates, so a forged order can only ask for a session the site already
offers, as a user in its identity map. Tracked as a TODO in the threat model.

### Reaching sessions: the hub tunnel (engine)

- The agent keeps one outbound WebSocket to the hub's agent listener
  (`openTunnel`, DPoP), multiplexed with yamux.
- Each session gets an unguessable route ID and its own host, one level under
  the base domain so a single `*.<baseDomain>` certificate covers it:
  `engine.hub.tunnel.sessionHostTemplate`, default
  `s-{{ .session }}.{{ .Values.global.baseDomain }}`. The chart routes
  `*.<baseDomain>` to the hub (explicit hosts keep precedence).
- The hub authenticates the browser on the session host: the product issues a
  one-time, 60-second token for the session's owner
  (`issueSessionToken`); the hub exchanges it at `/_rp/auth` for a host-only
  session cookie (`__Host-rp_s`) and then proxies every request (WebSockets
  included) through the tunnel to the session's Service. Only the owner gets
  in. Console cookies are host-only too, so a session can't read them (T-4).
- The session's NetworkPolicy admits traffic only from the agent.
- The planned auth-proxy sidecar (docs/sessions.md) stays for direct site
  ingress, later; in tunnel mode TLS and auth are at the hub.

### Site side (product, Go, linked into the agent)

For a `session.v1` order the agent: resolves the owner through the site's
identity provider (unmapped users are refused), creates the user's namespace
(`namespaces.sessionPrefix` + hash) with a quota, a default-deny
NetworkPolicy and the Pod Security label, then the pod (mapped UID/GID,
restricted security context, flavor resources, scratch home) and a Service.
`session-stop.v1` deletes them. Idle/max-lifetime enforcement comes later.

### Product services (Python/FastAPI)

`public-pool-services` serves the product API (`launchSession`,
`listMySessions`, `getSession`, `stopSession`, `issueSessionToken`) and
server-rendered pages under `/app` on the hub host (Jinja2, no JavaScript
required). It shares the console's sign-in: it resolves the console session
cookie through the engine's internal API, so there is one login. Who may
launch: pool operators and site contacts (this slice).

It calls the engine's internal listener (ClusterIP only) with a projected
ServiceAccount token (audience `public-pool-hub`); the hub verifies it with
a TokenReview (its ServiceAccount gets `system:auth-delegator`, nothing else)
and accepts only the services' ServiceAccount.

## Consequences

- New engine operations on the agent listener: `publishOffer`,
  `pullWorkOrders`, `reportWorkOrderStatus`, `openTunnel`; on the internal
  listener: resolve a console session, list offers, create/stop/get work
  orders, issue a session token.
- New image `public-pool-services`; the images and release workflows build it.
- The hub needs wildcard DNS and TLS for `*.<baseDomain>`.
- Datasets, environment profiles, idle timeouts, signed work orders, direct
  ingress, and researcher access beyond operators/contacts are later slices.
