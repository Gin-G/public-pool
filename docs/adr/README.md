# Architecture Decision Records

New ADRs copy [`0000-template.md`](0000-template.md). An ADR lists options and a
recommended default. It becomes **Accepted** only when the project lead agrees.
Unverified claims about external systems are marked `TODO(verify)`.

| ADR | Title | Status |
|---|---|---|
| [0001](0001-engine-product-boundary.md) | Engine/product boundary and naming | Accepted (domain ownership open) |
| [0002](0002-enrollment.md) | Enrollment: custom flow vs. Open Cluster Management | Proposed (invitation + mandatory approval accepted; activation key replaced by 0014) |
| [0003](0003-session-ingress.md) | Session ingress: per-site wildcard DNS vs. hub-proxied tunnel | Proposed (tunnel is core) |
| [0004](0004-identity-mapping-provider.md) | Identity-mapping provider interface and default | Proposed |
| [0005](0005-allocation-verification-spike.md) | Allocation/project verification at login (spike) | Proposed (spike) |
| [0006](0006-languages.md) | Implementation languages | Accepted (portal frontend open) |
| [0007](0007-web-terminal-and-desktop.md) | Web terminal and desktop technology | Proposed (desktop decided by 0034: noVNC + TigerVNC) |
| [0008](0008-dataset-catalog.md) | Dataset catalog: per-site YAML vs. CKAN/STAC | Proposed |
| [0009](0009-future-launch-backends.md) | Future launch backends: Coder and Open OnDemand | Proposed |
| [0010](0010-chart-structure-and-crds.md) | Chart structure and CRD packaging/upgrades | Proposed |
| [0011](0011-hub-database.md) | Hub database: external Postgres vs. bundled operator | Proposed |
| [0012](0012-credential-lifecycle.md) | Credential lifecycle, automatic rotation, and the public API surface | Proposed (access tokens and agent-held keys superseded by 0023) |
| [0013](0013-quick-join-installer.md) | Quick-join installer, setup wizard, and join links | Proposed (pre-approved invitations open; 4A/4B superseded by 0014) |
| [0014](0014-site-admin-sign-in.md) | Site admins sign in: hosting requests, person-bound invitations, device confirmation | Accepted |
| [0015](0015-hub-local-site.md) | The hub's own cluster joins with one approval | Accepted |
| [0016](0016-first-session-slice.md) | First session slice: site templates, offers, work orders, hub tunnel | Accepted |
| [0017](0017-people-roles-site-access.md) | People, roles, and site access | Accepted |
| [0018](0018-session-paths.md) | Sessions on paths under one sessions host | Accepted (sign-in amended by 0023) |
| [0019](0019-template-catalog.md) | A hub template catalog, chosen per site | Superseded by 0034 |
| [0020](0020-readable-namespaces-owner-email.md) | Readable session namespaces, and the owner's email at sites | Accepted |
| [0021](0021-configurable-sizes-and-storage.md) | Sizes (with GPUs) and storage, configurable in the hub, capped by the site | Accepted (sizes) |
| [0022](0022-limits.md) | Limits on what people may use | Accepted |
| [0023](0023-security-hardening.md) | Sessions bound to the login, closed session networks, signed and user-backed work orders, keys in OpenBao | Accepted |
| [0024](0024-site-lifecycle-and-maintenance.md) | Site lifecycle: maintenance windows (notice, cordon, drain), remove, delete | Accepted (hub side built; agent-side drain and `leave` are design) |
| [0025](0025-portable-workspaces.md) | Portable workspaces on object storage, with a profile page | Accepted (design; not built) |
| [0027](0027-hub-hardening.md) | Hub hardening: short-lived ID tokens, strict order lookups, HTTPS only, enrollment quotas, single-use joins, hub key rotation | Accepted |
| [0028](0028-foundation-hardening.md) | Foundation hardening: operator-pinned templates, a fence on everything the agent creates, forward-only orders, least-privilege networks | Accepted (§1 superseded by 0034) |
| [0029](0029-sessions-host-per-site.md) | One sessions host per site | Accepted |
| [0030](0030-hub-cannot-widen-access.md) | The hub can't widen who launches, or how much | Accepted |
| [0031](0031-hub-key-announcement-window.md) | A new hub key waits a week at every site | Accepted |
| [0032](0032-site-image-pins.md) | Sites can pin the image versions they run | Accepted |
| [0033](0033-session-timeouts.md) | Sessions end when they should | Accepted |
| [0026](0026-sites-fail-closed.md) | Sites fail closed: Ready-only launches, proxied sessions confined to their path, a tighter agent fence, deny-by-default images, site user lists | Accepted |
| [0034](0034-sites-own-templates.md) | Sites own their templates; a browser desktop ships built in | Accepted |
| [0035](0035-gpu-gaming-desktop.md) | A GPU desktop for games (spike) | Proposed |
