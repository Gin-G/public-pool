# User environment profile

> Status: **Phase 0 draft.** [ADR-0025](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0025-portable-workspaces.md)
> (design) makes a per-person home on object storage, edited on a hub
> Profile page, the primary place for dotfiles and settings; the git repo
> below stays as an optional source for dotfiles, the image and packages.

Environments belong to the user. A researcher defines their environment once,
in a git repository **they own**, and it renders the same way at every site.

## Profile file

`public-pool.yaml` at the root of the user's repo (path configurable):

```yaml
apiVersion: public-pool.io/v1alpha1
kind: EnvironmentProfile
spec:
  image: ghcr.io/example/my-env@sha256:<digest>   # optional; by digest only
  devcontainer: .devcontainer/devcontainer.json  # optional; see scope below
  dotfiles:
    repo: https://github.com/example/dotfiles     # optional
    ref: <commit sha>                             # pinned at render time if a branch is given
    install: ./install.sh                         # optional install command, run as the user
  shell: /bin/bash
  packages:                                       # optional package env files
    conda: environment.yml
    pip: requirements.txt
  interfaces:                                     # optional per-interface settings
    codeServer:
      extensions: []                              # TODO: source/allowlist for extensions
```

| Field | Rules |
|---|---|
| `image` | Must be by digest. Must match the site's `environments.allowedRegistries`, and the site must have `allowUserImages: true`. Otherwise the site's interface image is used. The image must be compatible with the identity overlay (TODO(ADR-0004): requirements, e.g. a writable `/etc/passwd` or nss_wrapper). |
| `devcontainer` | **TODO([ADR-0007](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0007-web-terminal-and-desktop.md) or a new ADR): support scope.** Proposed for Phase 1: read only `image` and `containerEnv` (and possibly `postCreateCommand`) from devcontainer.json, with no Dockerfile builds, no `features`, and no compose. TODO(verify): which devcontainer.json fields can be honored without a build step. |
| `dotfiles.repo` | HTTPS git URL. Public repos only in Phase 1 (private repos would need credentials at the site; open question). |
| `dotfiles.install` | Runs in the environment init container **as the mapped user**, with the session's restrictions and a timeout. |
| `shell` | Must exist in the image. Falls back to `/bin/sh` with a warning. |
| `packages.*` | Applied by the init step into the user's scratch/home. TODO: caching across sessions per site. |

## Where it lives

```mermaid
flowchart LR
  G[(User's git repo<br/>public-pool.yaml)] -- putEnvironmentProfile<br/>(pointer) --> H[Hub]
  H -- validateEnvironmentProfile --> R[Validated render<br/>commit SHA + resolved digests]
  R -- in session work order<br/>(digest ref) --> A[Site agent]
  A --> UE[UserEnvironment CR<br/>site-side cache]
  UE --> I[Session init]
```

- The **hub** stores only a pointer (repo URL, path, ref) and the most recent
  **validated render**: the commit SHA, the resolved image digest, and a
  normalized spec. It does not store a copy of the repo.
- **Validation** at the hub checks the schema, that the image is by digest,
  that refs resolve to commits, and the size limits. Site-specific checks
  (registry allowlist, `allowDotfiles`) are run **again at the site**.
- The **session work order** references the render by digest. The agent
  creates or reuses a `UserEnvironment` CR for that digest, and fetches the
  repo contents at the pinned commit.

## Registries and mirrors

- User images must be by digest. Sites list allowed registries
  (`environments.allowedRegistries`).
- With `environments.registryMirror` set, the agent rewrites the image's
  registry onto the mirror (e.g. a Harbor proxy cache). The digest is
  unchanged, so integrity holds.
- Sites may require signatures through their policy engine
  (`platform.policyEngine`). See threat model T-7.

## Failure modes

| Failure | Where caught | Result |
|---|---|---|
| Image not by digest | Hub validation | Profile rejected. |
| Registry not allowed at a site | Site | Fall back to the site interface image, with a visible warning in the session. Not a hard failure, unless the user marks the image required (TODO). |
| Image pull fails (auth, mirror miss) | Site | Session `Failed`, reason `image-pull`. |
| Image lacks the shell, or can't take the passwd overlay | Session init | Warning and fallback, or `Failed` with reason `env-incompatible`. |
| Dotfiles clone fails / install exits non-zero | Init | Session starts **without** dotfiles, with a banner. Reason recorded. |
| Dotfiles install times out | Init | Same as above. |
| Repo changed after validation | n/a | The render pins the commit SHA, so sessions use what was validated until the user re-validates. |
| User deleted the repo | Init | Fetch fails, and the dotfiles failure rules above apply. |

## Open questions

- Private dotfiles/profile repos: what credential reaches the site, and how?
- Whether code-server extensions are installed from Open VSX or a site mirror.
  TODO(verify) licensing and marketplace terms.
- Persistence of package environments between sessions (per-site cache volume).
