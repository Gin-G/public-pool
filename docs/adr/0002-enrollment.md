# ADR-0002: Site enrollment: custom activation-key flow vs. Open Cluster Management registration

- **Status:** Proposed. **Accepted constraint:** joining always requires an operator-issued invitation (activation key) *and* explicit operator approval. No exceptions.
- **Date:** 2026-11-16
- **Related:** ADR-0014 (accepted: replaces the activation key and fingerprint with sign-in and device confirmation), docs/site-enrollment.md, docs/security/threat-model.md T-3, T-10, ADR-0003

## Context

A site cluster must establish trust with the hub without exposing its
kube-apiserver. All hub↔site traffic starts with the agent's outbound
connection. The project lead has set a firm rule: **there is no
auto-enrollment.** A cluster can't even submit a join request without an
invitation that the pool operator issued for it, and every request stays
pending until the operator approves it. This applies to `hub+site` installs
and CI too (CI drives the same `public-pool invite create` and
`public-pool site approve` commands).

The activation key is that invitation. It is:

- single-use and short-lived (default 24h, `engine.hub.enrollment.activationKeyTTL`)
- scoped to one intended site name
- good only for submitting a join request

The agent generates its own keypair. The key registers only that public key.
After approval the hub returns a site credential and the key is consumed.

## Decision drivers

- Outbound-only from the site; no inbound access required (Codespaces, NAT).
- Invitation + human approval, with fingerprint confirmation (T-3).
- The site's private key never leaves the site cluster.
- Brownfield-safe: no cluster-wide components installed without opt-in.
- Rotation, revocation, and clean leave (drain sessions, unregister datasets).
- Small surface we can reason about for a security review.

## Options

### Option A: custom activation-key flow (engine-native)

The agent sends `requestEnrollment(activationKey, siteName, publicKey,
preflightSummary)`. The request is pending until the operator calls
`approveSite` after comparing fingerprints. The agent polls
`getEnrollmentStatus` (signed with its private key) and receives the site
credential plus the hub signing keys (`getSigningKeys`/JWKS).

- **Pros:** exactly matches our trust model (invitation, then approval, then work orders that carry intent only); minimal dependencies; one Helm chart; easy to explain in the threat model; the work-order format stays ours.
- **Cons:** we own the security-critical code (key handling, rotation, replay protection); needs careful review.

### Option B: Open Cluster Management (OCM) registration

Use OCM's hub/klusterlet registration (agent-initiated CSR-based join) and its
ManifestWork-style work distribution.

- **Pros:** existing, maintained code with a CNCF community. TODO(verify): OCM's current CNCF status and maturity level. Agent-initiated registration is a known pattern there.
- **Cons:**
  - OCM's work model delivers Kubernetes manifests. We want work orders to carry *intent, not pod specs* (threat model T-1), so we'd have to constrain or bypass it.
  - Adds OCM's CRDs and controllers to every site, which hurts brownfield-friendliness.
  - Approval semantics and invitation tokens need mapping onto OCM concepts. TODO(verify): how OCM bootstrap tokens and hub-side CSR approval work, and whether bootstrap credentials can be single-use and site-scoped.
  - Ties the engine to OCM's release cadence and API versions.

### Option C: hybrid

Custom enrollment and work orders now, with interfaces designed so an OCM-backed
transport could be added later.

- **Pros:** keeps options open.
- **Cons:** abstraction with one implementation. Risk of over-design.

## Recommended default

**Option A**, with the transport kept behind an engine interface (which is
cheap). OCM adds weight and a manifest-oriented model that conflicts with
"intent, not pod specs". Our enrollment flow is small, and its security
properties are easier to state.

Re-evaluate if a pool operator already runs OCM and wants Public Pool sites
registered there.

## Consequences

- Engine API ops:
  - `createInvitation`, `listInvitations`, `revokeInvitation`
  - `requestEnrollment`, `getEnrollmentStatus`
  - `approveSite`, `rejectSite`, `suspendSite`, `revokeSite`
  - `rotateSiteCredential`, `leavePool`
- The values file has **no** `requireApproval`/auto-approve setting, and the schema must not grow one.
- Needs a security review of key generation, storage (a chart-owned Secret or `engine.site.credentialSecret`), request signing, and replay protection (T-10).
- A legitimate site whose key was already used gets an explicit error, and the operator is alerted (T-3).

## Open questions / TODO(verify)

- [x] Credential format: decided in [ADR-0012](0012-credential-lifecycle.md): key-bound short-lived access tokens (JWT assertion → 15m token + DPoP), plus pinned hub CA and recovery key.
- [ ] Key algorithm. **Ed25519 implemented** (engine/proof). TODO(verify): support in any FIPS-constrained site environment.
- [x] Request signing during enrollment: DPoP proofs (RFC 9449), not HTTP Message Signatures, so enrollment and ADR-0012's key-bound tokens use one mechanism. Fingerprint = RFC 7638 JWK thumbprint.
- [x] A used key presented again: same 404 as any bad key (ADR-0012 rule 2) plus an operator alert; the same agent key retrying gets its existing request.
- [x] Credential rotation cadence and overlap window: [ADR-0012](0012-credential-lifecycle.md) (agent key 7d / 1h overlap; tokens 15m; signing key 30d announced 7d ahead).
- [x] How long a pending request lives: until its invitation expires (implemented).

## Links

- docs/site-enrollment.md, docs/architecture.md §5.1
- docs/security/threat-model.md T-3, T-10
