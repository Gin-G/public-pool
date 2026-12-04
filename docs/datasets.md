# Dataset catalog

> Status: **Phase 0 draft.** Per-site YAML vs. CKAN/STAC integration:
> [ADR-0008](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0008-dataset-catalog.md). `project` access rule:
> [ADR-0005](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0005-allocation-verification-spike.md).

Data locality decides placement. Each site publishes the datasets it hosts.
The hub aggregates their **metadata** for search and placement. **Mount
details never leave the site.**

## Catalog entry

Defined in `publicPool.datasets` (chart values), or in a separate catalog
file referenced by the chart (see `examples/dataset-catalog.yaml`).

| Field | Type | Required | Goes to hub | Description |
|---|---|---|---|---|
| `id` | DNS label | ✓ | ✓ | Unique **within the site**. The hub key is `<site>/<id>`. The same logical dataset at two sites has two entries. Cross-site identity (e.g. a shared DOI or `externalRecord`) is used for grouping in search. |
| `title` | string | ✓ | ✓ | Display name. |
| `description` | string | | ✓ | Free text, searchable. |
| `size` | quantity | | ✓ | Approximate size (e.g. `20Gi`, `2Pi`), shown to users and counted in pilot metrics. |
| `access.rule` | enum `public` \| `group` | ✓ | ✓ | See below. `project` is **reserved**: the schema rejects it until ADR-0005 decides where project membership comes from. |
| `access.group` | string | if `rule=group` | ✓ (name only) | Site POSIX group name, resolved through the identity provider. |
| `externalRecord` | URL | | ✓ | Link to a CKAN dataset or STAC collection/item. TODO(ADR-0008): whether the hub fetches metadata from it. |
| `tags` | list of string | | ✓ | Free-form search tags. |
| `sentinel` | relative path | ✓ | ✗ | A file inside the dataset that preflight `stat`s and reads. |
| `expectOwnerUID` | int | | ✗ | Expected owner UID of `sentinel`. Catches NFSv4 idmap mismatches (65534). Strongly recommended for NFS. |
| `mount.type` | enum `nfs` \| `cephfs` \| `s3` \| `pvc` \| `hostPath` | ✓ | ✗ | Volume source kind. |
| `mount.readOnly` | bool | | ✗ | Default `true`. `false` needs site-wide opt-in (TODO: values key; identity-mapping Q4). |
| `mount.mountPath` | path | | ✗ | Default `/data/<id>`. |
| `mount.nfs.server` / `.path` | string | if `nfs` | ✗ | Pod NFS volume. **Mount options come from node configuration** (e.g. `/etc/nfsmount.conf`), not the pod spec. |
| `mount.cephfs.pvcName` | string | if `cephfs` | ✗ | An existing CSI-backed PVC in the system namespace, cloned/bound per session namespace (TODO([ADR-0010](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0010-chart-structure-and-crds.md)): static PV per namespace vs. other approaches). |
| `mount.s3.endpoint` / `.bucket` / `.credentialsSecretRef` | | if `s3` | ✗ | TODO([ADR-0008](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0008-dataset-catalog.md)): CSI driver vs. FUSE sidecar. FUSE needs privileges that conflict with Pod Security `restricted`. |
| `mount.pvc.claimName` | string | if `pvc` | ✗ | Generic existing PVC (same per-namespace caveat). |
| `mount.hostPath.path` | path | if `hostPath` | ✗ | Homelab/CI only, or node-mounted file systems where the site accepts it (e.g. the center's shared file system mounted on nodes). Never mounted as a pod `hostPath` volume: the chart renders a PersistentVolume for it and the agent binds a per-session PVC, so session pods stay Pod Security `restricted` (which forbids `hostPath` volumes). The PV is cluster-scoped, so listing the dataset is the opt-in. |

### Access rules

| Rule | Hub visibility | Site enforcement |
|---|---|---|
| `public` | Every logged-in user | User must be mappable (or the site has `publicIdentity`). |
| `group` | Every logged-in user sees that it exists and that it needs group `<name>` (TODO: whether to hide restricted entries entirely) | Mapped GIDs must include the group's GID. |
| `project` | Reserved | Reserved (ADR-0005). |

The site always re-checks. On disagreement, **the site wins**
([identity-mapping §5](identity-mapping.md)).

## What the hub receives

```yaml
# publishResources(kind=datasets) payload (sketch)
site: uni-hpc1
generation: 42
datasets:
  - id: glade-campaign-sample
    title: "the center's shared file system Campaign sample"
    description: "…"
    size: 50Ti
    access: { rule: group, group: hpc-users }
    externalRecord: ""
    tags: [glade, climate]
    advertised: true          # false while preflight fails; then it is omitted entirely
```

No server, path, bucket, PVC, UID, or credential is ever part of the payload.
The hub API schema has no field for them, so they can't leak by accident.

## Aggregation and search

- The hub stores entries per site with the site's `generation`. A new publish
  replaces the site's whole set atomically.
- `searchDatasets` does full-text search over title, description, and tags,
  filters by access rule visibility, and groups entries that share an
  `externalRecord` ("available at 2 sites").
- `listEligibleSites(dataset)` returns sites that advertise the dataset, are
  `Ready`, offer the requested interface/flavor, and are not known to reject
  the user (identity-mapping F1 cache).
- When a site is `Lost`, its entries are hidden. When it leaves or is revoked,
  they are deleted ([site-enrollment.md](site-enrollment.md#vanished-sites)).

## Preflight gating

An entry is published only if `PF-DATASET-MOUNT/<id>` passes and, when
`expectOwnerUID` is set, `PF-DATASET-OWNER/<id>` passes. A failing entry is
withheld, its reason code is reported, and the admin sees the details at the
site ([preflight.md](preflight.md)).

## Per-session binding: `DatasetMount`

For each dataset in a session, the controller creates a `DatasetMount`
(`public-pool.io/v1alpha1`) that records: the catalog entry and its
generation, the resolved volume source, the mapped identity it was authorized
for, and the outcome. This is the site-side audit record of "who mounted what,
as which UID".
