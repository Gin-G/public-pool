# ADR-0003: Session ingress: per-site wildcard DNS vs. hub-proxied tunnel

- **Status:** Proposed (the tunnel being **core** is a fixed requirement)
- **Date:** 2026-11-16
- **Related:** docs/architecture.md §5.3, docs/sessions.md, docs/quickstart.md §2, threat model T-1, T-4

## Context

Browsers need to reach interactive sessions (terminal, code-server, later
JupyterLab and desktop) that run on site clusters.

- Some sites have ingress controllers, wildcard DNS, and certificates.
- Phase 2 sites (minikube inside GitHub Codespaces) sit behind NAT with **no
  inbound access** and come and go.
- Member clusters must never expose their kube-apiserver, and all hub↔site
  traffic starts outbound from the agent.

So a hub-proxied tunnel is **required**, not optional.

Security requirement (T-4): **one host name per session.** Cookies and origins
are then never shared across users or sessions. This forces wildcard DNS and
TLS somewhere: at the site in direct mode, at the hub in tunnel mode.

Chart value: `platform.ingress.mode: ingress | gatewayAPI | hubTunnel`. Session
host templates: `platform.ingress.sessionHostTemplate` (direct) and
`engine.hub.tunnel.sessionHostTemplate` (tunnel).

## Decision drivers

- Works behind NAT without inbound ports (Codespaces, homelab behind consumer routers).
- Per-session origins (T-4).
- How much traffic the hub can see if compromised (T-1).
- Operational cost for site admins (DNS, certificates).
- Uses the site's own ingress where it exists (sovereignty, bandwidth, latency).
- Supports WebSockets (terminal, code-server, Jupyter kernels, VNC).

## Options

### Option A: per-site wildcard DNS + site ingress only

- **Pros:** TLS ends at the site, so the hub never sees session traffic; no hub bandwidth cost.
- **Cons:** fails the Codespaces/NAT requirement; each site needs wildcard DNS and a certificate.

### Option B: hub-proxied tunnel only

The agent holds an outbound connection to the hub (`openTunnel`, WebSocket
upgrade, multiplexed streams). The hub routes `<session>.sessions.<hub domain>`
over that connection to the session's auth proxy.

- **Pros:** works anywhere with outbound HTTPS; the hub owns the only wildcard DNS and certificate.
- **Cons:** all session traffic goes through the hub (bandwidth, latency, a single point of failure); with TLS terminated at the hub, a compromised hub can read and modify session traffic (T-1 residual).

### Option C: both, chosen per site (recommended)

Direct mode where a site can serve HTTPS. Tunnel mode where it can't. The
portal hands out whichever URL the site's offer says.

- **Pros:** meets every phase; sites with good ingress keep traffic local.
- **Cons:** two data paths to test (CI covers both: hub+site direct, one site tunneled).

### TLS for tunnel mode (sub-decision)

- **C1. TLS ends at the hub** (hub wildcard certificate; hub→site inside the authenticated agent tunnel).
  - Pros: simple; standard ACME.
  - Cons: hub sees plaintext session traffic. That's residual risk T-1, which must be documented and shown to sites and users.
- **C2. SNI passthrough** (hub routes by SNI without decrypting; site holds the certificate for its session hosts).
  - Pros: the hub can't read session traffic.
  - Cons: the site needs certificates for host names under the hub's domain without inbound ACME. DNS-01 needs DNS write credentials, which means delegating a per-site subdomain or having the hub issue certificates (and then the hub could also MITM). Much more complex. Behind NAT, HTTP-01 is impossible.
- **C3. End-to-end encryption inside the browser session** (application-level). Out of scope.

## Recommended default

- **Option C**, with tunnel mode using **C1** (TLS at the hub) for Phase 1–2.
- Document residual risk T-1 in the portal (show users "traffic for this session is relayed by the hub") and in the site admin guide.
- Keep **C2** as a Phase 3+ investigation for sites that need it. They can usually use direct mode instead.
- Tunnel mode is implemented in the engine (generic L7 reverse tunnel keyed by route ID). The product registers session routes.

## Consequences

- The engine owns `openTunnel`, the hub-side router, and agent-side stream handling. The hub needs wildcard DNS/TLS for `*.sessions.<baseDomain>` whenever any site uses tunnel mode.
- The auth proxy in the session pod validates session tokens in **both** modes, so a compromised tunnel path still needs a valid token.
- The hub needs capacity planning for relayed traffic. Rate and bandwidth limits per site and per session.
- Preflight in direct mode does an HTTPS round trip to a test host. In tunnel mode it checks that the tunnel is established.
- CI (`deploy/kind/`) covers both paths.

## Open questions / TODO(verify)

- [ ] Tunnel protocol and library: a home-grown WebSocket multiplex vs. an existing library or protocol (e.g. HTTP/2 or HTTP/3 reverse tunnels, yamux-over-WebSocket). TODO(verify) licensing and maintenance of the candidates.
- [ ] Path-based routing as a PoC shortcut is **rejected**: it breaks per-session origins (T-4).
- [ ] Does any CILogon or browser constraint affect cross-origin session hosts? TODO(verify).
- [ ] Reconnect semantics when the agent's tunnel drops: do sessions survive, and for how long do browser connections hang?

## Links

- docs/architecture.md §5.3; docs/security/threat-model.md T-1, T-4
- ADR-0007 (interfaces that must traverse the tunnel)
