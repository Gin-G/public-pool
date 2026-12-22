# Identity mapping and data permissions

> Status: `static` and `allocate` are built, and so is applying the
> identity to the pod. Home mounts are **(design)**.

A session runs as a numeric user and group at the site, never as root. This
page is about which one. The same person is one identity at the hub, but may
have a different username, UID and groups at each site.

**Most new sites want `allocate`** (§4.3): each person gets a uid of their own
on their first launch, with nothing to maintain. Use `static` (§4.1) when
people already have accounts at your site, with files owned by their UIDs. A
wrong UID there means someone sees another person's files, or none of their
own.

This document defines how a **pool identity** becomes a **site POSIX identity**,
how that identity is applied to a session pod, and the failure modes we design around.

## 1. Terms

| Term | Meaning |
|---|---|
| **Pool identity** | The OIDC `sub` claim from the pool's identity provider. The only key the hub uses for a person. |
| **Login claims** | Other claims from the ID token the hub may forward to sites (for example `email` or a group claim). Hints only, never keys. Which claims exist depends on the provider. |
| **Site identity** | `{username, uid, gid, supplementalGroups[], home?}` at one site. |
| **Mapping provider** | Site-side plug-in that turns (pool identity, login claims) into a site identity, or "unmapped". |

## 2. Principles

1. **Mapping happens at the site, and only at the site.** The hub never stores
   UIDs, GIDs, or usernames. It learns only whether a user is mappable at a site
   (for placement) and counts of mapping failures (for pilot metrics).
2. **Key on immutable identifiers.** Map on `sub` (or on an IdP-scoped
   identifier the site explicitly trusts). Never map on `email` or display name.
3. **Unmapped means no session.** No fallback UID, no "nobody" user, no shared
   guest account.
4. **Numeric IDs win.** Pods run with numeric `runAsUser`, `runAsGroup`, and
   `supplementalGroups`. Names are cosmetic and are made consistent inside the
   container (§6.4), but they are never used to make access decisions.
5. **Never root, never low IDs.** UID 0 and IDs below a site-configured floor
   (default 1000) are rejected at map load time.

## 3. Pipeline

```mermaid
flowchart LR
  WO[Verified WorkOrder<br/>sub + login claims] --> P{Mapping provider}
  P -- unmapped --> RJ[Reject: reason=unmapped<br/>status → hub]
  P -- site identity --> V[Validate<br/>uid ≥ floor · not 0 ·<br/>gid set · groups resolvable]
  V -- invalid --> RJ2[Reject: reason=invalid-mapping]
  V --> R[Render pod securityContext<br/>+ /etc/passwd,group]
  R --> AUD[Audit: sub → uid/gid,<br/>provider, map version]
```

The record of which `sub` ran as which UID is kept **at the site**: each
session namespace is annotated with the person's subject, username, uid and
email. **(design)** A site audit log with provider and map version. The hub receives the session ID, the outcome,
and a failure reason code, but not the UID.

## 4. Providers

All providers implement one interface (sketch):

```text
Resolve(ctx, poolIdentity, loginClaims) -> (SiteIdentity, error)
  errors: ErrUnmapped, ErrInvalid, ErrProviderUnavailable
Health(ctx) -> error                    // used by preflight
Version() -> string                     // map/provider version for audit
```

Results may be cached for a short, configured TTL. A provider outage fails
**closed**: new sessions are rejected with `provider-unavailable`, and sessions
that are already running are not affected.

### 4.1 `static`: a map you maintain (the chart's default)

A YAML file in a ConfigMap (or a Secret if the site considers UIDs sensitive),
referenced by `publicPool.identityMapping.static.ref`.

```yaml
# examples/identity-map.yaml (shape, not final)
apiVersion: public-pool.io/v1alpha1
kind: StaticIdentityMap
version: "2026-11-16.1"                   # bump on every change; recorded in audit
uidFloor: 1000
users:
  - sub: "248289761001"                         # the person's OIDC subject, from My sites
    username: jdoe
    uid: 20001
    gid: 20001
    supplementalGroups: [30010, 30042]
    home: /home/jdoe                       # optional; only used if site allows home mounts
  - sub: "preflight"                       # not a real login: an identity for preflight checks
    preflight: true                        # (never UID 0). Cannot be used for sessions.
    username: pp-preflight
    uid: 20999
    gid: 20999
    supplementalGroups: [30042]
groups:                                    # name ↔ gid, for /etc/group rendering
  - { name: jdoe,         gid: 20001 }
  - { name: pp-preflight, gid: 20999 }
  - { name: media-team,   gid: 30010 }
  - { name: data-readers, gid: 30042 }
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

### 4.2 Choosing a provider

Sites whose users already have POSIX accounts (shared filesystems, existing
UIDs, group-owned data) use `static`.
Sessions there must run as the person's real account. Sites that have no
accounts for their users, such as a homelab or a cloud cluster that only runs
interactive sessions, use `allocate` (§4.3). There, nobody has to edit a map
before someone can launch.

### 4.3 `allocate`: a uid per person, no map

`publicPool.identityMapping.provider: allocate`.

- The first time a pool subject launches at the site, the agent gives them the
  next free uid from `allocate.uidStart`–`uidEnd` (default 200000–299999),
  with a per-user group whose gid is the same number. There are no
  supplementary groups.
- The username comes from the email the hub sends with each session: the local part,
  made POSIX-safe (`J.Doe+x@example.org` becomes `j_doe`). A clash gets a
  number (`jdoe2`), names of system accounts (`root`, `jovyan`, …) are never
  used, and without a usable email it's `pp<uid>`. Someone named `pp<uid>`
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
  the hub's decision (site access and approvals, given by the site's
  admins). Being granted access there and getting a uid here are
  separate steps; with `allocate` the second is automatic.
- Don't delete the ConfigMap. People would get new uids on their next launch,
  and files they wrote to persistent storage would belong to someone else.
  Pick a range that no real account at the site uses.

## 6. Applying the identity to the session pod

### 6.1 Pod security context

```yaml
securityContext:
  runAsNonRoot: true
  runAsUser: 20001
  runAsGroup: 20001
  supplementalGroups: [30010, 30042]
  # Prevent groups listed in the image's /etc/group for this UID from being added
  # implicitly. Always set; a node whose runtime can't honour it
  # rejects the pod. TODO(verify): runtime minimums.
  supplementalGroupsPolicy: Strict
  seccompProfile: { type: RuntimeDefault }
containers:
  - securityContext:
      allowPrivilegeEscalation: false
      capabilities: { drop: [ALL] }
automountServiceAccountToken: false
```

### 6.2 `fsGroup`

Sessions have emptyDir volumes only, for which the agent sets what the mapped
user needs. If home mounts are built, `fsGroup` must not be set for them: depending
on the volume type, the kubelet may try to change ownership recursively.

### 6.3 User namespaces

Pods run with `hostUsers: true` (the default), so that the
UID on shared storage (home mounts, **(design)**) is the mapped UID. TODO(verify): whether
idmapped mounts make `hostUsers: false` workable for any of our volume types.
Until verified, this is not offered.

### 6.4 Names inside the container

Images don't know site users. An init step writes a `passwd`/`group` overlay so that `whoami`, `id`, `ls -l`,
shells, and tools like git/ssh behave:

- `passwd`: one line for the mapped user (username, uid, gid, home in the
  session, chosen shell).
- `group`: the primary group plus every supplementary group, by name from the
  provider.

The approach (`nss_wrapper` vs. writing over `/etc/passwd`/`/etc/group` in a
writable layer vs. a projected file) is not settled yet.
Session images must support the chosen approach.

## 7. Policy knobs (site)

| Value | Default | Meaning |
|---|---|---|
| `identityMapping.provider` | `static` | `static` \| `allocate` |
| `identityMapping.uidFloor` | `1000` | Reject identities below this |
| `identityMapping.cacheTTL` | `5m` | Provider result cache |
| `identityMapping.allowSharedUID` | `false` | Allow `sharedUID: true` entries |

## 8. Failure modes

Each failure has a **reason code** that is shown to the user, sent to the hub
(for pilot metrics), and logged at the site with details.

| # | Failure | Symptom | Detection | Handling |
|---|---|---|---|---|
| F1 | **Unmapped user** | Site rejects order | Provider returns `ErrUnmapped` | Reason `unmapped`. Portal shows "you don't have an account at site X" with the site's contact/onboarding link (site value). Placement hides sites known to reject (cache with TTL). |
| F3 | **Root squash** | Running as UID 0 maps to `nobody`; or an admin "fixes" file permissions by running as root and gets `nobody` | Validation rejects UID 0. Preflight test identity is never 0. | Never run sessions as root. Document that root squash is expected and harmless when sessions run as mapped users. |
| F4 | **GIDs missing from `/etc/group`** | `id` prints `groups=30010` with "cannot find name for group ID"; some tools (git, conda, ssh) warn or fail | Session init checks that every supplementary GID resolves | Init writes the group overlay (§6.4). If a provider returns a GID without a name, it renders as `g<gid>` and logs a warning. |
| F5 | **Image adds unexpected groups** | The user gets groups from the image's `/etc/group` that the site didn't grant | The kubelet rejects a `Strict` pod on a runtime that can't honour it; the launch fails with `SupplementalGroupsPolicyNotSupported` | Every session pod sets `supplementalGroupsPolicy: Strict`. |
| F6 | **Too many groups (AUTH_SYS 16-group limit)** | With `sec=sys`, NFS servers may see only the first 16 groups, so access fails for some group-owned data | Warn when `len(gid ∪ supplementalGroups) > 16` | Site-side NFS server option to resolve groups server-side. TODO(verify): availability per server (e.g. `rpc.mountd --manage-gids` on Linux knfsd). Surface as a warning, not a hard failure. |
| F8 | **Two subs → same UID** | Two people share files and accountability | Load-time validation | Rejected unless `sharedUID: true` and `allowSharedUID: true`. |
| F9 | **Provider unavailable** | The map or the allocations can't be read | `Health()` in preflight + error on resolve | Fail closed for new sessions with `provider-unavailable`. Running sessions continue. |
| F10 | **Same person, multiple subs** | A user logs in through a different IdP and appears unmapped | Unmapped rate in metrics | Not handled. Open question Q2. |
| F11 | **Home directory mount restricted by policy** | Pod admission denied (e.g. a Kyverno policy restricts home mounts to specific namespaces) | Preflight: dry-run create of a pod with the home mount in the session namespace pattern | Home mounts are off unless `sessions.homeMount.enabled`. Preflight verifies the namespace pattern is admitted. |

## 9. Open questions

- **Q2. Account linking.** An identity provider that fronts several others may issue different `sub`s for the same
  person via different IdPs. Do we key on `sub` only (simple, strict), or allow a
  site to map a set of subs? Depends on the provider.
- **Q3. Which login claims may the hub forward to sites?** Minimizing claims
  limits exposure. Built: the site reads the claims it lists in
  `engine.site.policy.requiredClaims` from the launch's ID token, which it
  verifies itself, and refuses a launch without them. Open: showing users
  which claims a site reads.
- **Q5. Are UIDs sensitive?** Store the static map as a Secret instead of a
  ConfigMap by default?
