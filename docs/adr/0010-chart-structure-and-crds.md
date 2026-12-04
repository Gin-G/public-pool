# ADR-0010: Chart structure and CRD packaging/upgrades

- **Status:** Proposed
- **Date:** 2026-11-16
- **Related:** charts/public-pool/values.yaml, docs/chart-values.md, docs/preflight.md, ADR-0001, ADR-0011, threat model T-8

## Context

One chart, `charts/public-pool`, installs `role: hub | site | hub+site` on:

- brand-new clusters (`values-fresh.yaml` turns on bundled dependencies)
- long-running brownfield clusters (e.g. a typical HPC center: Capsule, Kyverno, Harbor, External Secrets, cert-manager, Traefik, LoxiLB, ExternalDNS, Ceph — all `dependencies.*.install: false`)

Charts are often rendered with `helm template` by Argo CD, so there is **no
Helm `lookup`** and no install-time detection. Runtime preflight verifies the
explicit values instead.

CRDs:

- engine (`engine.public-pool.io/v1alpha1`): `SiteOffer`, `WorkOrder`
- product (`public-pool.io/v1alpha1`): `Session`, `UserEnvironment`, `DatasetMount`

`StaticIdentityMap` is a config document in a ConfigMap or Secret, not a CRD.

## Decision drivers

- Works identically under `helm install` and `helm template | kubectl apply` / Argo CD.
- Brownfield-safe: nothing outside the release's namespaces without opt-in.
- CRD upgrades must actually happen (Helm's `crds/` directory is install-only).
- Admins who aren't allowed to install CRDs can pre-apply them separately.
- One `values.schema.json` that validates every example.

## Options

### Chart layout

- **A. One chart, role-gated templates** (`templates/hub/`, `templates/site/`, `templates/common/`, all gated on `role`).
- **B. Umbrella chart with hub and site subcharts.** Cons: values nesting and duplicated globals.

### CRD packaging

- **C1. Helm `crds/` directory.** Pros: installed first. Cons: Helm never upgrades or deletes them. TODO(verify) current Helm behavior. Silent drift on upgrades.
- **C2. CRDs as regular templates** gated by `crds.install` (default true), annotated `helm.sh/resource-policy: keep`. Pros: upgraded with the release; Argo CD-friendly. Cons: a CRD-ordering race on first install in some tools (Argo CD sync waves fix it).
- **C3. Separate `public-pool-crds` chart.** Pros: cluster admins install CRDs once; app teams install the rest. Cons: two charts to version together.
- **C4. The agent applies its own CRDs at startup.** Cons: the agent needs CRD write permission (cluster-wide), which violates least privilege.

## Recommended default

- **Layout: A.** Role-gated templates. Optional dependency subcharts are declared in `Chart.yaml` with `condition: dependencies.<name>.install`, pinned versions, and a lock file.
- **CRDs: C2, plus generating C3 from the same sources.** CRD YAML is generated from Go types (controller-gen) into `engine/crds/` and `product/crds/`, then copied into chart templates by `make`. CI checks the copies are in sync. `crds.install: false` lets an admin manage CRDs separately (the `public-pool-crds` chart is published from the same files).
- **Versioning:** `v1alpha1` until Phase 3. Then a conversion strategy (served versions + storage version migration) is required before `v1beta1`. No conversion webhooks before then.
- **No `lookup`**, no random values regenerated on every render. Generated secrets (signing key, agent keypair) are created **at runtime** by the hub or agent into chart-owned Secrets. Templates never create them.
- **Argo CD:** sync-wave annotations order CRDs → namespaces/RBAC → workloads. Examples must render cleanly with `helm template`.
- **RBAC:** ClusterRoles only for what is needed (namespace creation for sessions, CRD read). Each is documented per role in `docs/chart-values.md`.

## Consequences

- `values.yaml` gains a `crds.install` key (default `true`). TODO: add it, since the current draft values lack it.
- CI: `helm lint`, `helm template` for every example profile, schema validation of every example, kubeconform against the target Kubernetes versions, and a CRD sync check.
- Upgrade docs must state the CRD upgrade path for each install method.

## Open questions / TODO(verify)

- [ ] Minimum supported Kubernetes version (drives `supplementalGroupsPolicy`, ValidatingAdmissionPolicy, and Gateway API versions). TODO(verify) the GA versions of each.
- [ ] Minimum Helm version (for JSON schema draft support). TODO(verify).
- [ ] Publish the chart as an OCI artifact on ghcr.io (`oci://ghcr.io/gin-g/charts`)?

## Links

- charts/public-pool/; docs/chart-values.md; docs/preflight.md
