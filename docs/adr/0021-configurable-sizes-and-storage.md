# ADR-0021: Sizes (with GPUs) and storage, configurable in the hub, capped by the site

- **Status:** Accepted for sizes (2026-11-19); storage mounts are next.
  Requested by the project lead: templates were too rigid (no way to change
  CPU or memory, add GPUs, or mount Ceph and NFS storage).
- **Date:** 2026-11-19
- **Deciders:** project lead
- **Related:** ADR-0016 (sessions), ADR-0019 (template catalog), ADR-0017
  (people and roles)

## Context

Session sizes came only from each site's chart (`engine.site.capacity.flavors`),
with CPU, memory and disk only, and no GPUs. Changing them meant a
`helm upgrade` at the site. The lead wants site admins (and operators) to set
them in the hub, and to add GPUs by count and type.

## Decision: sizes

The same split as the template catalog (ADR-0019): edited in the hub, with
the site's own config having the last word.

- **In the hub:** on a site's page, its admins (and operators) add, change
  and remove **sizes**. Each size has:
  - CPU, memory and disk;
  - GPUs: a count and the extended resource (`nvidia.com/gpu`, …);
  - optionally one node selector, e.g. `nvidia.com/gpu.product=<model>`, to
    pin a GPU model.

  The first change copies the site's chart sizes into the hub, so the others
  aren't lost. From then on the hub's list is the site's sizes. Per-template
  size choices work as before.
- **The site's last word** is `engine.site.capacity.limits` in its chart:
  - `maxCPU`, `maxMemory`, `maxEphemeralStorage`;
  - `maxGPUs` (default 0, so no GPUs);
  - `gpuResources`, the extended resources a size may request;
  - `nodeSelectorKeys`, the node labels a size may select on.

  The hub refuses edits over the limits, and leaves out sizes the limits no
  longer allow. The agent re-checks every size it receives
  (`engine/config.SizeLimits.Check`) and refuses one over its limits, so a
  compromised hub can't take a site's whole capacity or its GPUs.
- **The pod:**
  - requests equal limits, the GPU resource included;
  - the size's node selector;
  - a `NoSchedule` toleration for the GPU resource key, the taint GPU nodes
    usually carry.
- **Wire:** the offer carries `limits`. When a site's sizes are set in the
  hub, a session work order carries the full size (`payload.size`). Without
  that, it names one of the site's chart sizes, as before.

## Next: storage mounts

Planned, following the same split. A person's home that follows them between
sites is [ADR-0025](0025-portable-workspaces.md) (object storage, synced);
the per-person PVC home below stays as an option for sites that want POSIX
persistence without a store.

- **The site's chart** lists which StorageClasses (e.g. Ceph RBD, CephFS),
  NFS servers and existing PVCs may be used.
- **The site's admins** define mounts from those in the hub:
  - a persistent home (a per-person PVC of a set size);
  - shared PVCs;
  - NFS exports (read-only or read-write).

  They attach mounts to templates, or let people choose at launch. Sessions
  keep running as the person's uid.

## Later

Custom kinds (recipes defined as data), a git clone at launch, and git-managed
items locked against UI edits.
