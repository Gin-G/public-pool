# ADR-0025: Portable workspaces on object storage, with a profile page

- **Status:** Accepted (2026-11-20) as the direction. **(design)**: nothing here is built yet.
  The git-based environment profile it refers to was dropped (ADR-0036 §4).
  Its profile page is replaced by the Settings page (ADR-0039), which is
  built and needs no object storage; carrying work between sites is still
  only this design.
- **Date:** 2026-11-20
- **Deciders:** project lead
- **Related:** ADR-0021 (storage mounts, next), ADR-0023 (sessions bound to
  the login; launch orders carry the owner's ID token), ADR-0024 (drain),
  ADR-0004 (identity mapping), `user-environment-profile.md` (removed, ADR-0036),
  [sessions.md](../sessions.md)

## Context

Sessions are ephemeral and tied to one site. That's deliberate: the point is
to run next to the data, as the person's mapped POSIX UID at that site.
Live-migrating a running session between clusters doesn't fit the design:

- the person's UID differs per site, so restored processes and files would
  have the wrong owner;
- the dataset isn't at the other site;
- a CRIU checkpoint is opaque process memory (with the session's secrets)
  that the hub would push to a site. That breaks "work orders carry intent,
  never pod specs";
- Kubernetes can checkpoint containers but not restore them, and GPU state
  generally can't be checkpointed. `TODO(verify)` against the Kubernetes
  version in use.

What people want to carry from site to site is their **work and settings**:
home directory, notebooks, scripts, `.bashrc`, editor settings. Today that's
lost when a session ends (scratch is an `emptyDir` unless the site offers
persistence), and the planned per-site PVC homes (ADR-0021) wouldn't follow a
person to another site.

The project lead's direction (2026-11-20):

- object storage (S3) underneath: per-person credentials that rotate, storage
  that's robust and site-independent; PVs "get messy";
- a **profile page** to set up `.bashrc` and other configuration ahead of
  time, which every session picks up;
- **one home tree** per person, the same in every session type: not split per
  interface;
- **STS** (short-lived credentials from the login) instead of static keys;
- **periodic saves while files change**, and it should look the same
  wherever you launch.

## Decision drivers

- It looks the same everywhere: the same `$HOME` in a terminal, code-server
  and JupyterLab, at every site.
- No standing secrets: credentials come from the person's login and expire.
- Session pods stay Pod Security `restricted`: no FUSE, no privileged mounts.
- Files get the mapped UID at each site automatically.
- The hub holds no research data and no standing access to people's files.

## Options

### Option A: per-site PVC homes (ADR-0021 as planned)

- **Pros:** simple at one site; POSIX semantics.
- **Cons:** doesn't travel between sites; one more PV per person per site.

### Option B: S3 mounted with FUSE (s3fs, goofys, mountpoint-s3)

- **Pros:** looks like a live file system.
- **Cons:** FUSE needs privileges that Pod Security `restricted` forbids
  (also noted in `datasets.md` (removed, ADR-0036)); POSIX semantics are partial.

### Option C: S3 synced into `$HOME` (chosen)

The session's home is a normal directory; a sidecar pulls the person's tree
in at start and pushes changes back while it runs and at stop.

- **Pros:** runs unprivileged; any interface sees an ordinary `$HOME`; the
  sync runs as the mapped UID, so ownership is right at every site; S3 is
  robust and the credentials are short-lived.
- **Cons:** not live between two sessions; large trees take time to pull;
  needs conflict rules (below).

## Decision

Option C.

### Layout: one home tree per person

```text
<bucket>/users/<person-id>/home/        → $HOME in every session, at every site
  .bashrc  .profile  .gitconfig  .vimrc
  .config/code-server/User/settings.json   ← VS Code's settings, where it looks
  .jupyter/                                ← Jupyter's, likewise
  projects/analysis/python.py
  projects/analysis/example.ipynb
<bucket>/users/<person-id>/meta/        → sync state (manifest, lock), hub-managed
```

- `<person-id>` is the hub's stable ID for the person, never their email or
  username (both can change). The console shows the friendly name.
- Each tool's settings live where that tool already looks, so there's no
  per-interface split and no duplicate copies.

### Credentials: STS from the login

- The store must support STS `AssumeRoleWithWebIdentity` (MinIO and Ceph RGW
  do; `TODO(verify)` against the versions sites run).
- **In a session:** the launch order already carries the owner's ID token,
  which the site verifies (ADR-0023). The sync sidecar trades a token for
  temporary credentials scoped by policy to `users/<person-id>/*`, renewing
  them for the session's lifetime. `TODO(verify)`: the ID token's lifetime vs.
  the session's; the likely answer is a token the hub re-issues to the agent
  on a signed order, never a refresh token at the site.
- **On the profile page:** the hub gets temporary credentials with the
  person's console login, for that request only. The hub has no standing
  access to anyone's files.
- No long-lived keys anywhere. If a store can't do STS, the fallback is
  per-person static keys in OpenBao, rotated there (an operator choice).
- Threat model: while you have a session at a site, that site's admins can
  read the temporary credentials from your pod, so they can reach your
  workspace until the credentials expire. Keep the lifetime short; record
  this in [threat-model.md](../security/threat-model.md) when it's built.

### Sync

- **At start:** an init step pulls `home/` into the session's `$HOME`, as
  the mapped UID. The session opens when the pull is done.
- **While it runs:** a sidecar watches for changes and pushes changed files
  every short interval (default 1 minute, after writes settle), plus a full
  pass at stop. Run as the mapped UID, with the session's restrictions.
- **Excluded by default:** caches and rebuildable trees (`.cache`,
  `.venv`, `node_modules`, conda envs, `__pycache__`). People can add their
  own in `~/.public-pool-sync-ignore`.
- **File modes** (the execute bit) are kept as object metadata.
- **One writer at a time:** the hub holds a lock per person's workspace. A
  second session can open read-only, or take over the lock (the first then
  stops pushing). Conflicting writes are kept as `name.conflict-<site>-<time>`
  rather than overwritten.
- **Quotas:** per person, set by operators; the sidecar refuses to push past
  it and says so in the session.
- **Network:** sessions must reach the store. With `internet: false`, or a
  store on a private address, the site opens it in `allowedNetworks`
  (ADR-0023).
- If a site vanishes, only changes since the last push are lost.

### Profile page

A page in the hub ("Profile") with a small editor for a known set of files
in `home/`: `.bashrc`, `.profile`, `.gitconfig`, `.vimrc`, code-server
`settings.json`, and the Jupyter config. It reads and writes the same objects
sessions sync, so there's one copy: an edit in a session shows on the page
next time, and an edit on the page reaches the next session (and a running
one at its next pull, if it has no local change to that file).

The git-based environment profile in
`user-environment-profile.md` (removed, ADR-0036) stays as an
optional "import dotfiles from git" source and for the image and packages.
The bucket is the primary home of settings.

### Where the store lives

A pool setting: a pool-operated S3 endpoint, or a "home site" each person
picks from sites that offer one. The hub stores the endpoint and policy,
never the data. `TODO`: replication between stores for a pool with more than
one (bilateral, opt-in; Ceph RGW multisite or MinIO site replication).

### Moving between sites

With this in place, "move to another site" becomes: stop (or drain) at site
A, which pushes; launch the same template at site B, which pulls. It's the
same path a drain (ADR-0024) uses.

## Consequences

- New chart values for the sync sidecar image and the store (hub: endpoint,
  STS role, bucket, quotas; site: whether it lets sessions use it, the
  network rule).
- The agent renders an init container and a sidecar from site templates; the
  hub sends only "workspace on" and the person's ID in the payload, never
  endpoints, credentials or paths (invariant: intent, not pod specs).
- ADR-0021's per-person PVC home becomes an alternative for sites that want
  POSIX persistence without a store.
- Docs to write when built: sessions.md, researcher-guide.md, chart values,
  threat model, credentials.md.

## Open questions

- [ ] Which sync engine: rclone (bisync, metadata support) or a purpose-built
      sidecar. `TODO(verify)` rclone's handling of file modes on S3 and its
      bisync conflict behavior.
- [ ] Token lifetime for long sessions (see Credentials).
- [ ] Large files: a size cap per file, or multipart with resume.
- [ ] Shared project spaces (group prefixes) after personal homes work.

## Links

- [AWS STS AssumeRoleWithWebIdentity](https://docs.aws.amazon.com/STS/latest/APIReference/API_AssumeRoleWithWebIdentity.html)
- [MinIO STS](https://min.io/docs/minio/linux/developers/security-token-service.html) `TODO(verify)` URL
- [Ceph RGW STS](https://docs.ceph.com/en/latest/radosgw/STS/) `TODO(verify)` URL
