# Preflight

> Status: **Phase 0 draft.** Checks are designed here and implemented by the
> agent in Phase 1 (`cmd/public-pool-agent preflight`, with product checks
> registered by `product/`).

The chart never detects anything at install time (no Helm `lookup`), because
it is often rendered with `helm template` (Argo CD). Every cluster-specific
detail is an explicit value, and **preflight verifies those values against the
real cluster at runtime**.

**Rule: a site runs no sessions while any blocking or gating check failed,
was skipped, or depends on a failed check** (ADR-0026). **(design)**
Withholding only the capability or dataset a check covers.

## When it runs

| When | How | Effect |
|---|---|---|
| Before enrollment | `public-pool-agent preflight` (CLI mode) with a kubeconfig, or the preflight Job | Report only. The admin fixes things before using the invitation. |
| Agent start | Automatically, before `join` | `join` refuses to request enrollment if a **blocking** check fails. The summary is attached to the join request so the operator sees it at approval. |
| Every `preflight.interval` (default 15m; every 2 minutes while not `Ready`) | Automatically | Updates the phase and failing checks in the offer the agent publishes to the hub, and logs each failure. **(design)** `SiteOffer` conditions in the cluster. |
| On demand | `public-pool-agent preflight --check PF-DATASET-MOUNT/<id>` | Re-run one check. |

## Implementation status

Implemented: `PF-K8S-VERSION`, `PF-CRDS`, `PF-RBAC`, `PF-STORAGE-CLASS`,
`PF-STORAGE-PROVISION`, `PF-INGRESS-CLASS`, `PF-NETPOL-ENFORCED`,
`PF-SESSION-EGRESS` (static address check), `PF-POD-SECURITY`,
`PF-ADMISSION-FENCE`, and `PF-IDMAP-LOAD` (static provider).

Everything else in the table below is still design only. Try it on a local k3s
with [`deploy/k3s-local`](https://github.com/Gin-G/public-pool-src/blob/main/deploy/k3s-local/README.md).

Out of cluster, preflight refuses to run unless the target cluster is named
with `--kubeconfig`, `--context`, or `KUBECONFIG`. That way it never creates
test resources on whatever context happens to be current.

## Checks

**Blocking** checks stop enrollment and mark the site `NotReady`. **Gating**
checks mark it `Degraded`. **Warning** checks are reported but gate nothing.

**Only a `Ready` site runs sessions** ([ADR-0026](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0026-sites-fail-closed.md)).
While any blocking or gating check fails, or is skipped (`preflight.skip`),
no session launches there, whatever the hub sends:

- the agent refuses every launch order with reason `SiteNotReady`, naming the
  failing checks and their reason codes;
- the hub queues no new sessions there (`createWorkOrder` answers 409), and
  the portal doesn't offer the site;
- the agent logs each failing check's full message and what it withholds,
  and the hub console's site page lists the failing checks.

While the site isn't `Ready` the agent runs preflight again every 2 minutes
(instead of `preflight.interval`), so a fix takes effect within minutes.
Stopping sessions still works. The "Gates" column below says what each check
is about; until per-capability gating exists, any gating failure stops all
sessions.

| ID | What it does | Gates | Severity |
|---|---|---|---|
| `PF-K8S-VERSION` | Reads the server version and compares it with the supported range (TODO: range set in [ADR-0010](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0010-chart-structure-and-crds.md)). | Whole site | Blocking |
| `PF-CRDS` | The chart's CRDs are installed at the expected versions. | Whole site | Blocking |
| `PF-RBAC` | The agent identity can do what it needs and **nothing more** ([threat model T-12](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/threat-model.md)). It needs to create namespaces with `namespaces.sessionPrefix`, bind the session role in them, and get pods/services/PVCs/quotas/NetworkPolicies through that binding (tested in a real scratch namespace). It must be denied cluster-wide pods, `kube-system` secrets, ClusterRoleBindings, and `escalate`. Uses SelfSubjectAccessReview. Reports `LeastPrivilege` in cluster. From an admin CLI with no session role it reports `Sufficient` and says least privilege wasn't verified. | Whole site | Blocking |
| `PF-STORAGE-CLASS` | `platform.storage.classes.default` (or the cluster default when empty) exists. Same for `rwx` when set. | Session scratch `pvc`; bundled DB | Gating |
| `PF-STORAGE-PROVISION` | Creates a small PVC with that class, binds it to a test pod, writes and reads a file, then deletes everything. | Same as above | Gating |
| `PF-INGRESS-CLASS` | Mode `ingress`: the IngressClass `platform.ingress.className` exists. | Direct-mode sessions | Gating |
| `PF-GATEWAY` | Mode `gatewayAPI`: Gateway API CRDs exist, and each `parentRefs` Gateway exists and is accepted. | Direct-mode sessions | Gating |
| `PF-CERT-ISSUER` | When `tls.certManager.enabled`: the issuer exists and reports Ready. When an existing secret is used: the Secret exists, is a TLS Secret, isn't expired, and covers the session wildcard. | Direct-mode sessions; hub portal | Gating (site) / Blocking (hub) |
| `PF-SESSION-ROUTE` | Direct modes: creates a test route on a throwaway session host and makes an HTTPS round trip to it from inside the cluster. TODO: also from outside, via the hub (the hub probes the URL the site claims). | Direct-mode sessions | Gating |
| `PF-NETPOL-ENFORCED` | Starts two test servers in a session-pattern namespace and applies a deny-all ingress policy that selects only one. Passes only when that server is actually **blocked** while the other stays reachable, so the API merely accepting the object, or an unrelated network failure, never counts as enforcement (reasons `Enforced`, `NotEnforced`, `ControlUnreachable`, `BaselineUnreachable`). | All sessions | Gating, always: sessions rely on NetworkPolicy to keep them off the cluster and to keep other pods off their interfaces |
| `PF-SESSION-EGRESS` | ADR-0023. Every address this cluster is known to use (the agent's pod IP, the kube-apiserver Service IP, node addresses when `reportNodes` lets the agent read nodes) must be denied to sessions, by the built-in private/reserved ranges or `denyCIDRs`, and no `allowedNetworks` or `hubAllowedWithin` range may contain one (reasons `ClusterDenied`, `ClusterReachable`, `AllowedNetworkInvalid`, `HubRangeContainsCluster`, `NoClusterAddresses`). With `platform.networkPolicy.enabled: false` it fails (`NetworkPolicyDisabled`): sessions never run without NetworkPolicy. The check is static; a live probe from a session-pattern pod is a later step. | All sessions | Gating |
| `PF-HUB-REACHABLE` | HTTPS to `engine.site.hubURL`, with the TLS chain verified (including `hubCABundleRef`). | Whole site | Blocking |
| `PF-TUNNEL` | Mode `hubTunnel`: opens a tunnel and round-trips a probe through the hub. | Tunnel-mode sessions | Gating |
| `PF-DNS` | Resolves the hub host, and in direct modes a sample session host (wildcard), from inside a test pod. | Direct-mode sessions; whole site if the hub doesn't resolve | Gating / Blocking |
| `PF-REGISTRY-PULL` | Pulls each interface image (by digest), and with `registryMirror` set, a probe image through the mirror, with the configured pull secrets. | Each interface | Gating |
| `PF-IDMAP-LOAD` | Loads the identity map or contacts the provider (`Health()`). For `static`, runs full validation ([identity-mapping.md §4.1](identity-mapping.md)). | All sessions | Blocking (no mapping, no sessions) |
| `PF-SUPPLEMENTAL-GROUPS-POLICY` | Starts a test pod with `supplementalGroupsPolicy: Strict` and checks that it is honored. Session pods always use `Strict` (ADR-0026); this would report ahead of time a node that rejects it. TODO(verify) feature availability by Kubernetes version and runtime. | All sessions on that node | Gating ([identity-mapping F5](identity-mapping.md)) |
| `PF-POD-SECURITY` | In a session-pattern namespace (Pod Security `restricted`), server dry runs: a pod shaped like a session is admitted (else `RestrictedPodRefused`), and the same pod made privileged is **refused** (`Enforced`, or `RefusedByPolicy` when something other than Pod Security refuses it). Admitted means the PodSecurity plugin is off or exempts us: `NotEnforced` (ADR-0028 §6). | All sessions | Gating |
| `PF-ADMISSION-FENCE` | As the agent's own identity, server dry runs of three requests RBAC alone would allow: a namespace not labelled as the agent's own, a `LoadBalancer` Service, a pod pinned to a node. Each must be refused by the agent's ValidatingAdmissionPolicy (`Enforced`), else `NotEnforced`: the fence is missing or unbound. Not applicable from an admin CLI (ADR-0028 §2). | All sessions | Gating |
| `PF-DATASET-MOUNT/<id>` | For each catalog entry: starts a test pod **as the preflight test identity** (never UID 0) with the entry's mount spec, and checks the mount succeeds and `sentinel` is readable. | Dataset `<id>` | Gating |
| `PF-DATASET-OWNER/<id>` | When `expectOwnerUID` is set: `stat`s `sentinel` and compares the owner UID. An owner of `65534` (or a mismatch) means an NFSv4 idmap problem ([identity-mapping F2](identity-mapping.md)). Also warns when a `public` dataset isn't world-readable. | Dataset `<id>` | Gating |
| `PF-HOME-MOUNT-ADMISSION` | When `sessions.homeMount.enabled`: dry-run creates a pod with the home mount in a session-pattern namespace. Catches policy engines (e.g. Kyverno) that restrict home mounts by namespace. | Home mount | Gating |
| `PF-INTERFACE/<name>` | Starts each interface image with the auth proxy and checks readiness. | Interface `<name>` | Gating |
| `PF-QUOTA` | At least one flavor fits the configured quota/LimitRange and a schedulable node. | Each flavor | Gating |

The preflight **test identity** is the first entry of the static map marked
`preflight: true`, or one set by the provider. TODO([ADR-0004](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0004-identity-mapping-provider.md)):
define how non-static providers supply it.

## Results in `SiteOffer`

Each check becomes a condition on the site's `SiteOffer`
(`engine.public-pool.io/v1alpha1`):

```yaml
status:
  phase: Ready            # Ready | Degraded | NotReady | Draining
  preflight:
    lastRun: "2026-11-16T18:00:00Z"
    conditions:
      - type: PF-NETPOL-ENFORCED
        status: "True"
        reason: Enforced
      - type: PF-DATASET-OWNER/glade-campaign-sample
        status: "False"
        reason: IdmapMismatch           # reason codes feed pilot metrics
        message: "sentinel owned by 65534, expected 20001"
  advertised:
    interfaces: [terminal, codeServer]
    flavors: [small]
    datasets: [sample-era5-subset]      # glade-campaign-sample withheld
```

What the hub receives (via `publishOffer`) is the `advertised` block, `phase`,
and the **check IDs and reason codes** of failures (`failedChecks`, and
`problems`: each check that failed or was skipped, with its reason). It never receives the
messages, which may contain paths, server names, or UIDs. Full detail stays at
the site.

## CLI mode

```bash
public-pool-agent preflight \
  --kubeconfig ~/.kube/config \
  --values my-values.yaml          # same values file as the chart
  [--check ID ...] [--output text|json] [--keep-test-resources]
```

- Exits non-zero if any blocking check fails.
- Creates test resources only in `namespaces.system` and one temporary
  session-pattern namespace, and deletes them unless `--keep-test-resources` is
  set.
- Needs the same permissions as the agent, and nothing more.

## Argo CD

- No Helm hooks by default (`preflight.hookJob: false`). The agent Deployment
  runs preflight itself, so a `helm template`-based sync is clean.
- With `hookJob: true`, the chart renders a pre-install/pre-upgrade hook Job.
  TODO(verify): how Argo CD maps Helm hooks to its own sync hooks, so use it
  only with plain Helm.
- A site can be healthy in Argo CD (all pods running) and still run no
  sessions. The source of truth is the agent's log and the site's page in
  the hub console. **(design)** `kubectl get siteoffer -o yaml`.
