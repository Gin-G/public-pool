# Identity mapping and data permissions

> Status: **Phase 0 draft.** Provider interface and default: *(ADR-0004)*.

Identity and data permissions are **the hard problem** in public-pool. The
same researcher is one person at the portal, but at each site has a different
username, UID, primary GID, and set of groups. Datasets are POSIX file systems
(mostly NFS) whose permissions are enforced by numeric IDs. If a session runs as
the wrong UID, the researcher sees someone else's data, or none of their own.

This document defines how a **pool identity** becomes a **site POSIX identity**,
how that identity is applied to a session pod, how it decides dataset access,
and the failure modes we design around.

## 1. Terms

| Term | Meaning |
|---|---|
| **Pool identity** | The OIDC `sub` claim from CILogon for the login used at the portal. The only key the hub uses for a person. |
| **Login claims** | Other claims from the ID token the hub may forward to sites (for example an ACCESS username, `eppn`, `email`, IdP identifier). Hints only, never keys. TODO(verify): exact claim names CILogon releases for the ACCESS IdP and whether `sub` is stable across a user's linked identities. |
| **Site identity** | `{username, uid, gid, supplementalGroups[], home?}` at one site. |
| **Mapping provider** | Site-side plug-in that turns (pool identity, login claims) into a site identity, or "unmapped". |
| **Access rule** | Per dataset: `public` or `group:<name>`. `project:<id>` is reserved (see §5). |

## 2. Principles

1. **Mapping happens at the site, and only at the site.** The hub never stores
   UIDs, GIDs, or usernames. It learns only whether a user is mappable at a site
   (for placement) and counts of mapping failures (for pilot metrics).
2. **Key on immutable identifiers.** Map on `sub` (or on an IdP-scoped
   identifier the site explicitly trusts). Never map on `email` or display name.
3. **Unmapped means no session.** No fallback UID, no "nobody" user, no shared
   guest account unless a site explicitly configures one for public datasets
   (see §7.1).
4. **Numeric IDs win.** Pods run with numeric `runAsUser`, `runAsGroup`, and
   `supplementalGroups`. Names are cosmetic and are made consistent inside the
   container (§6.4), but they are never used to make access decisions.
5. **Never root, never low IDs.** UID 0 and IDs below a site-configured floor
   (default 1000) are rejected at map load time.
6. **Read-only by default.** Dataset mounts are `readOnly: true` unless the
   catalog entry and site policy both allow write.

## 3. Pipeline

```mermaid
flowchart LR
  WO[Verified WorkOrder<br/>sub + login claims] --> P{Mapping provider}
  P -- unmapped --> RJ[Reject: reason=unmapped<br/>status → hub]
  P -- site identity --> V[Validate<br/>uid ≥ floor · not 0 ·<br/>gid set · groups resolvable]
  V -- invalid --> RJ2[Reject: reason=invalid-mapping]
  V --> ACL[Dataset access check<br/>per requested dataset]
  ACL -- denied --> RJ3[Reject: reason=dataset-denied]
  ACL --> R[Render pod securityContext<br/>+ /etc/passwd,group<br/>+ DatasetMounts]
  R --> AUD[Audit: sub → uid/gid,<br/>datasets, provider, map version]
```

The record of which `sub` ran as which UID is kept **at the site**: each
session namespace is annotated with the person's subject, username, uid and
email. **(design)** A site audit log with datasets, provider and map version,
and the dataset access check. The hub receives the session ID, the outcome,
and a failure reason code, but not the UID.

## 4. Providers *(ADR-0004)*

All providers implement one interface (sketch; real definition lands in
`product/identity/` under ADR-0004):

```text
Resolve(ctx, poolIdentity, loginClaims) -> (SiteIdentity, error)
  errors: ErrUnmapped, ErrInvalid, ErrProviderUnavailable
Health(ctx) -> error                    // used by preflight
Version() -> string                     // map/provider version for audit
```

Results may be cached for a short, configured TTL. A provider outage fails
**closed**: new sessions are rejected with `provider-unavailable`, and sessions
that are already running are not affected.

### 4.1 `static` — Phase 1 default

A YAML file in a ConfigMap (or a Secret if the site considers UIDs sensitive),
referenced by `publicPool.identityMapping.static.configMapRef`.

```yaml
# examples/identity-map.yaml (shape, not final)
apiVersion: public-pool.io/v1alpha1
kind: StaticIdentityMap
version: "2026-11-16.1"                   # bump on every change; recorded in audit
uidFloor: 1000
users:
  - sub: "http://cilogon.org/serverA/users/0000000"   # TODO(verify) sub format
    username: jdoe
    uid: 20001
    gid: 20001
    supplementalGroups: [30010, 30042]
    home: /home/jdoe                       # optional; only used if site allows home mounts
  - sub: "preflight"                       # not a real login: the identity preflight mounts datasets as
    preflight: true                        # (never UID 0). Cannot be used for sessions.
    username: rp-preflight
    uid: 20999
    gid: 20999
    supplementalGroups: [30042]            # give it the groups needed to read gated datasets' sentinels
groups:                                    # name ↔ gid, for /etc/group rendering and access rules
  - { name: jdoe,         gid: 20001 }
  - { name: rp-preflight, gid: 20999 }
  - { name: climate-lab,  gid: 30010 }
  - { name: era5-readers, gid: 30042 }
```

Validation at load (and in preflight):

- `sub` is unique.
- `uid` is unique unless an entry sets `sharedUID: true` explicitly, and is
  ≥ `uidFloor` and ≠ 0.
- Every GID in `gid`/`supplementalGroups` appears in `groups`.
- `version` is present.
- At most one entry has `preflight: true`. That entry is used only by preflight
  and is rejected for session work orders.

A map that fails validation is **not loaded**. The previous valid map stays
active, and preflight reports the error.

### 4.2 `ldap` (SSSD-compatible lookup)

The site resolves a username from login claims, then looks up the POSIX
attributes in its directory. This needs a site-defined rule for getting from a
pool identity to a directory entry (for example: the ACCESS username is stored
in attribute X). That rule is site-specific and is the main design question for
Phase 3. TODO(verify): which attributes an HPC center's directory exposes and
whether ACCESS usernames are linked there.

### 4.3 `accountAPI`

The site calls its own account service over HTTPS with the pool identity and
gets back a site identity. This is for sites that already run an account
portal. The request/response schema will be defined in ADR-0004.

### 4.4 Choosing a provider

Sites whose users already have POSIX accounts (shared filesystems, existing
UIDs, group-owned data) keep `static` now, and `ldap` or `accountAPI` later.
Sessions there must run as the person's real account. Sites that have no
accounts for their users, such as a homelab or a cloud cluster that only runs
interactive sessions, use `allocate` (§4.5). There, nobody has to edit a map
before someone can launch.

### 4.5 `allocate`: a uid per person, no map

`publicPool.identityMapping.provider: allocate`
(`product/identity/allocate`).

- The first time a pool subject launches at the site, the agent gives them the
  next free uid from `allocate.uidStart`–`uidEnd` (default 200000–299999),
  with a per-user group whose gid is the same number. There are no
  supplementary groups.
- The username comes from the email the hub sends with each session
  ([ADR-0020](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0020-readable-namespaces-owner-email.md)): the local part,
  made POSIX-safe (`J.Doe+x@example.org` becomes `j_doe`). A clash gets a
  number (`jdoe2`), names of system accounts (`root`, `jovyan`, …) are never
  used, and without a usable email it's `rp<uid>`. Someone named `rp<uid>`
  before emails were sent gets their readable name on their next launch. A
  settled name never changes, and neither does the uid.
- Allocations are kept at the site, in one ConfigMap in the system namespace
  (`allocate.configMap`, default `<release fullname>-identity-allocations`):
  - `next` is the next uid to hand out;
  - `s-<hash>: <uid>:<username>` holds one entry per person (older entries
    are just `<uid>`).

  The key is a truncated base32 SHA-256 of the subject, so the ConfigMap
  contains no subjects or emails, though the username is derived from the
  email.
- The same subject always gets the same uid, and a uid is never handed out
  twice. `next` only grows, and the next uid is always past every uid still
  listed. Writes use the ConfigMap's resourceVersion and retry on conflict,
  so concurrent launches can't collide.
- Range used up: new people get `unmapped` (F1), and the message tells the
  site admin to widen the range. People who already have a uid keep it.
- Validation: `uidStart` must be at least 1000 and at least `uidFloor`;
  `uidEnd` must be at least `uidStart` and at most 1,000,000 above it. The
  chart and preflight (`PF-IDMAP-LOAD`) both check this.
- RBAC: the agent may get and update only that ConfigMap. RBAC can't limit
  `create` by name, so the agent fence (admission policy) allows the agent
  to create only that one ConfigMap.
- The provider maps whoever the hub sends. *Who* may launch at the site is
  the hub's decision (site access, with the site's admins able to remove
  anyone; ADR-0017). Being granted access there and getting a uid here are
  separate steps; with `allocate` the second is automatic.
- Don't delete the ConfigMap. People would get new uids on their next launch,
  and files they wrote to persistent storage would belong to someone else.
  Pick a range that no real account at the site uses.
- There is no preflight identity, so the dataset preflight checks are
  skipped. `allocate` is meant for sites that don't publish POSIX-owned
  datasets.

## 5. Dataset access decisions

Each catalog entry has an access rule. The site evaluates it **after** mapping,
using the site identity:

| Rule | Allowed when | Notes |
|---|---|---|
| `public` | user is mapped (or site has a `publicIdentity`, §7.1) | Still runs as a real mapped UID. "Public" means any pool user may *request* it. |
| `group:<name>` | resolved GID of `<name>` ∈ {gid} ∪ supplementalGroups | The site's POSIX groups are the source of truth. |
| `project:<id>` | **Reserved, not implemented.** | Depends on what the auth provider actually releases (claims, allocation data). Decided after a real CILogon/ACCESS integration (ADR-0005, §9 Q1). Catalog entries using it are rejected by schema until then. |

The access rule is a **gate**, not a substitute for file permissions. Even when
the rule allows a mount, the kernel/NFS server still enforces POSIX permissions
for the mapped UID/GIDs. Both have to agree.

The hub shows users a dataset only if the hub-side visibility rule (from the
catalog metadata) allows it. The site re-checks on every work order. The two
can disagree, for example after a site removes someone from a group, and **the
site wins**.

## 6. Applying the identity to the session pod

### 6.1 Pod security context

```yaml
securityContext:
  runAsNonRoot: true
  runAsUser: 20001
  runAsGroup: 20001
  supplementalGroups: [30010, 30042]
  # Prevent groups listed in the image's /etc/group for this UID from being added
  # implicitly. Always set (ADR-0026); a node whose runtime can't honour it
  # rejects the pod. TODO(verify): runtime minimums.
  supplementalGroupsPolicy: Strict
  seccompProfile: { type: RuntimeDefault }
containers:
  - securityContext:
      allowPrivilegeEscalation: false
      capabilities: { drop: [ALL] }
automountServiceAccountToken: false
```

### 6.2 No `fsGroup` on dataset volumes

`fsGroup` is **not** set for dataset volumes. Depending on the volume type,
kubelet may try to change ownership recursively. On a large read-only dataset
that is either very slow or fails. It would also change the meaning of the
permissions the site already set. If the scratch/home volume needs `fsGroup`, it
is set only on pods that don't mount datasets, or the scratch volume is
pre-provisioned with the right owner. TODO(verify): per-volume-plugin `fsGroup`
behavior for NFS, CephFS CSI, and S3 CSI drivers in use at pilot sites.

### 6.3 User namespaces

Pods with dataset mounts run with `hostUsers: true` (the default), because the
UID the NFS server sees has to be the mapped UID. TODO(verify): whether
idmapped mounts make `hostUsers: false` workable for any of our volume types.
Until verified, this is not offered.

### 6.4 Names inside the container

Images don't know site users. An init step (shared with the environment
profile init) writes a `passwd`/`group` overlay so that `whoami`, `id`, `ls -l`,
shells, and tools like git/ssh behave:

- `passwd`: one line for the mapped user (username, uid, gid, home in the
  session, chosen shell).
- `group`: the primary group plus every supplementary group, by name from the
  provider.

The approach (`nss_wrapper` vs. writing over `/etc/passwd`/`/etc/group` in a
writable layer vs. a projected file) is chosen in ADR-0004. The base images in
`product/images/base/` must support the chosen approach.

## 7. Policy knobs (site)

| Value | Default | Meaning |
|---|---|---|
| `identityMapping.provider` | `static` | `static` \| `ldap` \| `accountAPI` |
| `identityMapping.uidFloor` | `1000` | Reject identities below this |
| `identityMapping.cacheTTL` | `5m` | Provider result cache |
| `identityMapping.publicIdentity` | unset | §7.1 |
| `identityMapping.allowSharedUID` | `false` | Allow `sharedUID: true` entries |
| `identityMapping.writeAllowed` | `false` | Global switch; catalog entries must also opt in |

### 7.1 Public identity (opt-in, off by default)

A site may define one UID/GID used for users who are **not** mapped, valid only
for datasets with access rule `public` that are world-readable. This makes
"try a public dataset" possible without an account at the site. Risks: shared
UID across users, so no per-user accountability at the file system and no
private scratch. Any scratch space must be per-session and ephemeral. Off by
default. Recommended only for homelab and Codespaces sample datasets.

## 8. Failure modes

Each failure has a **reason code** that is shown to the user, sent to the hub
(for pilot metrics), and logged at the site with details.

| # | Failure | Symptom | Detection | Handling |
|---|---|---|---|---|
| F1 | **Unmapped user** | Site rejects order | Provider returns `ErrUnmapped` | Reason `unmapped`. Portal shows "you don't have an account at site X" with the site's contact/onboarding link (site value). Placement hides sites known to reject (cache with TTL). |
| F2 | **NFSv4 idmap mismatch** | Files show owner `nobody`/`65534` (or the site's `Nobody-User`) inside the pod; access may fail even though the UID is right | Preflight dataset-mount test: mount as a known test identity, `stat` a site-provided sentinel path, compare owner UID with the expected UID. Also a runtime check in the session init (warn if the mount root is owned by 65534). | Reason `idmap-mismatch`. The dataset is **not advertised** while preflight fails. Admin guide: NFSv4 maps names, not numbers. Client and server must agree on the idmap domain (`/etc/idmapd.conf` `Domain`), or the export must use numeric IDs (`sec=sys` with nfs4 numeric id mode). TODO(verify): exact knobs per distro/NFS server, and how the site's shared file system exports are configured. |
| F3 | **Root squash** | Running as UID 0 maps to `nobody`; or an admin "fixes" F2 by running as root and gets `nobody` | Validation rejects UID 0. Preflight test identity is never 0. | Never run sessions as root. Document that root squash is expected and harmless when sessions run as mapped users. |
| F4 | **GIDs missing from `/etc/group`** | `id` prints `groups=30010` with "cannot find name for group ID"; some tools (git, conda, ssh) warn or fail | Session init checks that every supplementary GID resolves | Init writes the group overlay (§6.4). If a provider returns a GID without a name, it renders as `g<gid>` and logs a warning. |
| F5 | **Image adds unexpected groups** | The user gets groups from the image's `/etc/group` that the site didn't grant | The kubelet rejects a `Strict` pod on a runtime that can't honour it; the launch fails with `SupplementalGroupsPolicyNotSupported` | Every session pod sets `supplementalGroupsPolicy: Strict` (ADR-0026). |
| F6 | **Too many groups (AUTH_SYS 16-group limit)** | With `sec=sys`, NFS servers may see only the first 16 groups, so access fails for some group-owned data | Warn when `len(gid ∪ supplementalGroups) > 16` | Site-side NFS server option to resolve groups server-side. TODO(verify): availability per server (e.g. `rpc.mountd --manage-gids` on Linux knfsd). Surface as a warning, not a hard failure. |
| F7 | **Stale mapping** | User removed from a group but the hub still shows the dataset | Site re-checks on every order | Site rejects with `dataset-denied`. The hub catalog visibility is refreshed on the next catalog publish. |
| F8 | **Two subs → same UID** | Two people share files and accountability | Load-time validation | Rejected unless `sharedUID: true` and `allowSharedUID: true`. |
| F9 | **Provider unavailable** | LDAP/account API down | `Health()` in preflight + error on resolve | Fail closed for new sessions with `provider-unavailable`. Running sessions continue. |
| F10 | **Same person, multiple subs** | A user logs in through a different IdP and appears unmapped | Unmapped rate in metrics | Out of scope for Phase 1. Open question Q2. |
| F11 | **Home directory mount restricted by policy** | Pod admission denied (e.g. a Kyverno policy restricts home mounts to specific namespaces) | Preflight: dry-run create of a pod with the home mount in the session namespace pattern | Home mounts are off unless `sessions.homeMount.enabled`. Preflight verifies the namespace pattern is admitted. |

## 9. Open questions

- **Q1. Project membership source.** `project:<id>` needs a source of truth for
  membership (ACCESS allocations? claims from the IdP? a site's own project
  list?). **Deferred** until the hub is connected to CILogon/ACCESS and we can
  see what is actually released (ADR-0005). Until then only `public` and
  `group` exist.
- **Q2. Account linking.** CILogon may issue different `sub`s for the same
  person via different IdPs. Do we key on `sub` only (simple, strict), or allow a
  site to map a set of subs? TODO(verify): CILogon account-linking behavior.
- **Q3. Which login claims may the hub forward to sites?** Minimizing claims
  limits exposure. Providers like `ldap` need at least one claim to find the
  directory entry. Built (ADR-0026): the site reads the claims it lists in
  `engine.site.policy.requiredClaims` from the launch's ID token, which it
  verifies itself, and refuses a launch without them. Open: showing users
  which claims a site reads.
- **Q4. Write access.** Whether any Phase 1–3 dataset should be writable, or
  whether writes go only to per-session scratch / home.
- **Q5. Are UIDs sensitive?** Store the static map as a Secret instead of a
  ConfigMap by default?
