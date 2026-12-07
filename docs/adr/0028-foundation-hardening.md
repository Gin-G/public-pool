# ADR-0028: Foundation hardening: operator-pinned templates, a fence on everything the agent creates, forward-only orders, least-privilege networks

- **Status:** Accepted (2026-11-25). §1 superseded by [ADR-0034](0034-sites-own-templates.md) (2026-12-07): sites own their templates.
- **Date:** 2026-11-25
- **Deciders:** project lead
- **Related:** ADR-0016, ADR-0023, ADR-0026, ADR-0027,
  [threat model](../security/threat-model.md) T-4a, T-10, T-12,
  [credentials](../security/credentials.md)

## Context

Before going further, the project lead asked for proof that no one can run a
privileged workload at a site, run anything that isn't a template, or attack
the system another way. Three independent reviews of the code and the
rendered chart (2026-11-24: the site side, the hub, the chart) found:

1. **The hub picks the session image; the site only checks its registry
   path.** Digests weren't required, the default allowlist took any image
   under `quay.io/jupyter` or one person's Harbor path, and a template
   pinned by tag runs whatever the registry serves today.
2. **The agent's own token wasn't fenced inside session namespaces.** The
   admission policy (ADR-0026 §4) covered namespaces, RoleBindings, Secrets
   and ConfigMaps. With the agent's token someone could create
   `LoadBalancer`, `NodePort` or `externalIPs` Services (CVE-2020-8554),
   delete a session's NetworkPolicy, claim an existing PersistentVolume, run
   a pod as any non-root UID (a data owner's), land it on any node, or put any
   label on a session namespace. Its token was the kubelet's default one,
   which some clusters extend to a year.
3. **The sessions host's path confinement could be bypassed.** The proxy
   routed on the decoded path, so `/s/<route>%2Fsw.js` reached a session
   while the browser treated `/s/` as the script's directory: a session could
   register a service worker over every session (T-4a).
4. **A site could bring ended sessions back.** `Report` took any state, so a
   site could mark every old session `running` and use up its people's
   pool-wide session limits.
5. **Only OpenBao had a NetworkPolicy.** Any pod in the hub's cluster could
   reach Postgres and the internal listener, and forge `X-Forwarded-For` past
   the enrollment rate limits.
6. **Smaller:**
   - The proxy built a new connection pool per request, which leaked.
   - The portal trusted a site's offer JSON, so one malformed offer broke the
     launch page for everyone.
   - No check proved Pod Security or the fence actually refused anything.
   - A CUDA image's `NVIDIA_VISIBLE_DEVICES=all` could reach a node's GPUs
     without asking for one.
   - Join-code confirmation had no rate limit.
   - The hub's secrets were environment variables.

## Decision

### 1. Templates belong to the hub operator, pinned by digest

> Superseded by ADR-0034: sites own their templates; operators only ban.

- A template is one of the kinds whose pod shape is compiled into the agent
  (JupyterLab, terminal, code-server, RStudio). The hub operator gives it
  exactly one image, **pinned by digest**. The hub refuses a template image
  without one, and the official templates ship pinned.
- Sites keep their last word: a site enables the templates it runs, and its
  agent still checks the registry allowlist. `sessions.requireDigest`
  defaults to `true`, so a tag-only image never runs.
- Site admins **suggest** changes from their site's page: a new template, or
  a new kind, image, title or description for one of the pool's own. A
  suggestion is a reviewable change, like a pull request: the operator sees
  what would change, then merges it (saved as if the operator had made it; a
  new template starts off) or declines it, with a note. Nothing changes until
  merged; official templates aren't the catalog's to change. At most 5 wait
  per person; every step is audited (migration 0018).

### 2. The agent is fenced for everything it creates, with short-lived tokens

- The admission policy also judges, for the agent's and preflight's
  identities, every object they create in session namespaces:
  - **Pods:** only images under `sessions.allowedRegistries`; non-root, never
    UID or GID 0, UID at least the identity floor; emptyDir volumes only; no
    `nodeName`, `runtimeClassName`, `priorityClassName`, host aliases or
    ServiceAccount token; tolerations only for the site's GPU resources;
    `NVIDIA_VISIBLE_DEVICES` only `void` unless the pod asks for a GPU.
  - **Services:** `ClusterIP` only: no `NodePort`, `LoadBalancer`,
    `ExternalName` or `externalIPs`.
  - **NetworkPolicies:** only the `sessions` policy: every pod, Ingress and
    Egress, ingress only from the agent's pods, egress only to the DNS pods
    and to the CIDRs the site allows. Deleting one is refused; the namespace
    goes with them.
  - **ResourceQuotas:** only the `sessions` quota, a pod count.
  - **PersistentVolumeClaims:** none in session namespaces; in preflight's
    scratch namespaces only its test claim, never bound to an existing volume.
  - **Namespaces:** only our own labels and annotations.
  - In preflight's scratch namespaces: pods only from `preflight.testImage`.
- RBAC loses what the agent never uses: LimitRanges, quota updates,
  NetworkPolicy deletes.
- CIDR containment is written as `prefixLength()` plus `containsIP()` of the
  network address: Kubernetes 1.31's `cidr().containsCIDR()` is true only for
  identical prefixes.
- The agent and preflight pods don't automount a token. They mount a
  projected, pod-bound token that lives 10 minutes and rotates, so a copied
  token stops working within minutes and as soon as the pod is gone.

### 3. Sessions can't escape their path on the shared sessions host

- The sessions host refuses a request whose path is escaped in ways that
  change its meaning (`%2F`, `%5C`, `%2E`, or a non-canonical path).
- A service worker's script must come from inside its own session's path,
  so its scope can't cover other sessions; `Service-Worker-Allowed` stays
  stripped.
- **(design)** Origin isolation between sites, decided separately: one
  sessions hostname per site, no wildcard DNS (see Consequences).

### 4. Orders only move forward

A work order goes `queued → delivered → running → stopped | failed`, and a
stopped or failed order never changes again. The hub refuses a report that
goes backwards, leaves a final state, or concerns an order the site wasn't
handed (409, which the agent treats as final); a database trigger refuses
the same whatever code path tries (migration 0017). A stop is refused for a
session that has ended or already has a stop on its way. Only a new launch
starts a new session.

### 5. Least-privilege networks for the chart's own pods

Every chart component gets a NetworkPolicy that admits only what it needs
(`platform.networkPolicy.components`): the ingress controller to the hub's
public and agent listeners and the portal; the portal to the internal
listener; the hub to the bundled Postgres; Prometheus to metrics. The hub's
metrics move to their own listener (`:9090`) so Prometheus can scrape
without reaching the internal API. The portal reaches only DNS and the hub's
internal API. With `restrictEgress` (default), the hub and agent reach only
DNS, their OpenBao and database, session pods (agent), and outside the
cluster TCP 443, 6443, SMTP and `extraEgressPorts`. There is no
namespace-wide default deny: bundled dependencies may share the namespace.

### 6. Smaller fixes

- The session proxy keeps one transport, with idle limits, for all sessions.
- The hub refuses a malformed offer; the portal skips a site whose offer it
  can't read instead of failing the page.
- Preflight proves enforcement: Pod Security must **refuse** a privileged pod
  and the fence must refuse an out-of-bounds object (server-side dry run),
  or the site takes no sessions.
- Pods that don't ask for a GPU get `NVIDIA_VISIBLE_DEVICES=void`.
- Join-code confirmation is rate-limited per person, and every wrong code
  gets the same answer.
- The hub reads its secrets (database URI, OIDC client secret, SMTP
  password) from files, not the environment.

## Verification

- `deploy/k3s-local/fence.sh`: on throwaway API servers (Kubernetes 1.31
  and 1.35), the objects the agent really creates (`TestFenceFixtures`) are
  admitted and 47 escapes are refused; `PF-POD-SECURITY` and
  `PF-ADMISSION-FENCE` pass, and the fence check fails once the fence is
  unbound.
- Go tests for forward-only orders (and the trigger), malformed offers, the
  join-confirmation limit, encoded paths and connection reuse on the
  sessions host, digest-pinned templates and suggestions; a test keeps the
  chart's denied ranges equal to `netguard.AlwaysDenied`.
- The component egress rules were checked on k3s's policy controller only.

## Consequences

- A compromised hub can still choose among the templates a site enabled, but
  only those images, by digest. **(design)** A site pinning a template's
  digest when it enables it, so a changed image needs the site's approval
  again, would make images two-key as well.
- All sessions still share one origin: a hostile session can read a
  person's other sessions in the browser. §3 closes the path tricks, not
  same-origin access itself. ADR-0029 gives each site its own sessions
  host, which separates sites.
- `restrictEgress` depends on the CNI letting an ipBlock reach the API
  server; where it can't (some Cilium setups), sites turn it off and keep
  the ingress rules.
- The fence now encodes the pod shape. A new volume type (dataset mounts,
  home directories) needs a fence change in the same release.
