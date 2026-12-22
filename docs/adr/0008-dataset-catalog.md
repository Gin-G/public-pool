# ADR-0008: Dataset catalog: per-site YAML vs. CKAN/STAC integration

- **Status:** Withdrawn (2026-12-21): the project lead dropped the dataset design (ADR-0036 §4). Nothing in it was built.
- **Date:** 2026-11-16
- **Related:** docs/datasets.md, docs/identity-mapping.md §5, docs/preflight.md, threat model T-2, T-8

## Context

Data locality decides placement. Each site publishes catalog entries:

- metadata: `id`, `title`, `description`, `size`, access rule (`public` | `group`; `project` reserved per ADR-0005), and an optional `externalRecord` link (CKAN, STAC, …)
- a **mount spec**: `nfs`, `cephfs` (via PVC), `s3`, `pvc`, or `hostPath` (homelab/CI only)

The hub aggregates metadata for search. **Mount details never leave the site.**
The agent publishes through the engine's generic `publishResources` channel
(`kind=datasets`), and only entries whose preflight mount test passed.

Many institutions already run CKAN or STAC catalogs. HPC centers have their own data
catalogs. TODO(verify) which systems an HPC center's datasets are described in.

## Decision drivers

- Phase 1 must work with zero external services.
- Sites keep control over what is published.
- Avoid duplicating metadata that already lives in an institutional catalog.
- Mount specs must stay site-side (T-2, data minimization).
- Searchable at the hub with a simple model.

## Options

- **A. Per-site YAML in values** (`publicPool.datasets`).
  - Pros: simple; GitOps-friendly; reviewed with the chart; works offline.
  - Cons: manual; duplicates metadata from existing catalogs.
- **B. Import from CKAN/STAC.** The agent reads a site catalog and maps records into entries, while mount specs still come from site config.
  - Pros: reuses curated metadata.
  - Cons: per-catalog mapping code; variation in schemas; needs credentials for private catalogs. TODO(verify) the CKAN API and STAC API versions in use at pilot sites.
- **C. Hub-side catalog service** where operators curate entries.
  - Cons: violates "sites decide what they offer" and puts data knowledge at the hub.

## Recommended default

- **A now**, with `externalRecord` as a link only (the portal shows "more info" pointing to CKAN/STAC).
- **B later** as optional per-site importers that produce the same entry format. The import source is site config, and mount specs are never imported from an external catalog.
- The hub stores and indexes only metadata. Search is simple text and filters in Postgres (ADR-0011) until that proves insufficient.

## Consequences

- `values.schema.json` defines the entry shape, rejects `project`, and warns on `hostPath` outside homelab/CI profiles.
- Preflight performs a test mount per dataset as a non-root test identity and stats the `sentinel` path (catches NFSv4 idmap → 65534, identity-mapping F2). Failing entries are not published.
- The product registers a `datasets` resource kind with the engine. The engine treats it as opaque.

## Open questions / TODO(verify)

- [ ] S3 mount mechanism: a CSI driver vs. a FUSE sidecar vs. no mount (credentials and SDK access only). Each has privilege implications (FUSE often needs `/dev/fuse` and capabilities, which conflicts with `restricted`). TODO(verify) the options available.
- [ ] Dataset versioning (`id@version`)? Default: no; `id` is stable, and the description notes the version.
- [ ] Size reporting: admin-declared vs. measured. Default: declared.

## Links

- docs/datasets.md; docs/preflight.md; ADR-0005
