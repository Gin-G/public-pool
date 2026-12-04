# ADR-0026: Sites fail closed

- **Status:** Accepted (2026-11-24)
- **Date:** 2026-11-24
- **Deciders:** project lead
- **Related:** ADR-0016, ADR-0018, ADR-0019, ADR-0023,
  [threat model](../security/threat-model.md) T-4a, T-5, T-8, T-12,
  [preflight](https://github.com/Gin-G/public-pool/blob/main/docs/preflight.md)

## Context

A security review on 2026-11-24 asked one question: can installing Research
Pool open a member site to attack? It found the design sound but several
site-side controls that failed **open**:

1. A site whose NetworkPolicy checks failed (`PF-NETPOL-ENFORCED`,
   `PF-SESSION-EGRESS`) was only marked `Degraded` and kept running
   sessions. On a CNI that doesn't enforce NetworkPolicy, sessions could
   reach the kube-apiserver, kubelets, OpenBao and cloud metadata, and any
   pod could reach JupyterLab and code-server, which run without their own
   passwords. `platform.networkPolicy.enabled: false` turned the enforcement
   check into a warning.
2. The session proxy passed a session's response headers through. A hostile
   session (a malicious site, or a malicious or compromised image) could send
   `Service-Worker-Allowed: /` and register a service worker for the whole
   sessions host. It would then see every session the person later opens at
   any site, and outlive this one. JupyterLab and ttyd sessions (prefix not
   stripped) could also set cookies with `Path=/` or `Domain=<parent>`, and
   no session's cookies had their `Domain` removed.
3. The proxy didn't check `Origin`. Sibling hosts are "same-site", so a page
   on any `*.example.org` could open a session's WebSocket with its `Lax`
   cookie attached (given the route ID).
4. The agent's admission fence (ADR-0023) judged namespaces by name only and
   didn't look at RoleBinding subjects. A stolen agent token could delete or
   bind in any namespace that happened to start with the prefix, bind the
   session role to `system:authenticated`, and create `baseline` namespaces
   (root pods, inline NFS volumes). A one-letter prefix such as `k` would
   have matched `kube-system`.
5. The default image allowlist was all of `ghcr.io`, `docker.io` and
   `quay.io`, an empty list allowed every registry, and tags were enough. A
   compromised hub, or a careless catalog entry, could run nearly any public
   image (a miner, say) as researchers' uids, with internet egress.
6. Documented site controls didn't exist: `engine.site.policy.allowUsers`,
   `denyUsers` and `requiredClaims` were in the values and the site-admin
   guide but never read, and the chart didn't even pass them to the agent.
   `supplementalGroupsPolicy: Strict` was in the pod template doc but not set,
   so an image's `/etc/group` could add groups to the session's process.

## Decision

### 1. Only a `Ready` site runs sessions

- The agent refuses every launch order unless its latest preflight phase is
  `Ready`. Any failing or skipped blocking or gating check stops all launches,
  whatever the hub sends. The refusal (`SiteNotReady`) names the failing
  checks and their reason codes. With no preflight result yet, launches are
  refused too.
- The agent logs every failing check's message and what it withholds. The
  offer carries `problems` (check ID, result and reason code; never the
  message), and the hub console's site page lists them.
- While the site isn't `Ready`, preflight runs again every 2 minutes, so a
  fix takes effect quickly.
- The hub queues no new session at a site whose latest offer isn't `Ready`
  (`ErrNotReady`, 409), and the portal neither offers the site nor accepts a
  launch there. This is defence in depth; the agent's refusal is the control.
- `PF-NETPOL-ENFORCED` is always Gating. `platform.networkPolicy.enabled:
  false` makes `PF-SESSION-EGRESS` fail (`NetworkPolicyDisabled`): sessions
  never run without NetworkPolicy.
- Stop orders still go to a site that isn't `Ready`.

### 2. A session's responses stay inside its path

For every interface, whether or not its prefix is stripped, the hub's session
proxy:

- drops `Service-Worker-Allowed`. Without it a browser caps a service
  worker's scope at its script's directory, which is always inside
  `/s/<route>/`. Workers inside a session still work (code-server's webviews
  need one), but none can control another path;
- drops `Clear-Site-Data`;
- removes `Domain` from every `Set-Cookie` and scopes its `Path` under
  `/s/<route>/` (stripped sessions: the prefix plus their path; others: the
  prefix);
- drops cookies named `__Secure-rp_*` (the hub's route and state cookies) or
  `__Host-*`.

### 3. Sessions accept changes only from their own pages

The proxy refuses a WebSocket upgrade, or any method other than GET, HEAD or
OPTIONS, whose `Origin` isn't `https://<sessionsHost>` (metric outcome
`cross_origin`). Requests without `Origin` (not a browser's cross-origin
request) still need the route cookie.

### 4. A tighter agent fence

The `<release>-agent-fence` ValidatingAdmissionPolicy now requires:

- **Namespaces** (create, and delete judged on the old object): named
  `namespaces.sessionPrefix*` **and** labelled as the agent's own:
  `public-pool.io/sessions=true`, or `public-pool.io/component=preflight`
  for preflight's scratch namespaces. The agent can't label namespaces, so a
  namespace someone else made is out of reach whatever its name.
- **Pod Security:** `pod-security.kubernetes.io/enforce: restricted` only, and
  no `enforce-version` other than `latest`. `publicPool.sessions.podSecurityLevel`
  accepts only `restricted`; the agent always writes it.
- **RoleBindings:** inside such a namespace, to the session role, with exactly
  one subject: the calling ServiceAccount itself.
- **Prefix:** at least 3 characters, ending in `-` (schema).

Verified against a live API server with each escape tried as the agent's
ServiceAccount (`deploy/k3s-local/scenarios.sh` S3).

### 5. Images: deny by default

- `publicPool.sessions.allowedRegistries` entries are registries, path
  prefixes or repositories, matched at a path boundary; images named without
  a registry are Docker Hub's. **An empty list allows nothing.**
- The default lists only the official templates' repositories:
  `quay.io/jupyter`, `docker.io/codercom/code-server`,
  `docker.io/tsl0922/ttyd`, `ghcr.io/gin-g`. Sites add their pool's
  own templates' repositories.
- `publicPool.sessions.requireDigest` (default `false`) refuses images
  pinned only by a tag. The offer carries it, and the hub's catalog hides
  templates a site would refuse.
- The hub still offers everything to an agent that sends no list at all
  (from before ADR-0019); that agent decides.

### 6. The site's user lists, claims, and groups

- `engine.site.policy.denyUsers` and `allowUsers` (pool subjects) are checked
  by the agent on every launch, after it verifies the owner's ID token:
  `UserNotAllowed`. Deny wins. Stop orders are never refused.
- `engine.site.policy.requiredClaims` must be in that verified token,
  non-empty (`MissingClaim`). Their values, from the token and never from the
  hub's payload, go to the identity provider; without `email` among them, the
  hub's email stays a naming hint only.
- `engine.site.policy.drain` stays design (ADR-0024).
- Every session pod sets `supplementalGroupsPolicy: Strict`. A node whose
  runtime can't honour it rejects the pod; the launch fails with
  `SupplementalGroupsPolicyNotSupported` and says why.

## Consequences

- A gating check about something sessions don't use yet (e.g.
  `PF-STORAGE-CLASS`, which gates `pvc` scratch) also stops launches until
  per-capability gating exists. That is deliberate: a site is either fully
  healthy or runs nothing.
- Existing sites that ran while `Degraded` stop taking sessions until their
  checks pass. The site page and agent log say what to fix.
- Sites whose pool has templates outside the official repositories must add
  them to `allowedRegistries` on upgrade; until then those templates show as
  blocked at that site in the hub console.
- Sites on container runtimes without `supplementalGroupsPolicy` support
  (TODO(verify): containerd before 2.0, CRI-O before 1.31) can't run sessions
  until they upgrade.
