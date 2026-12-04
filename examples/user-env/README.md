# Example user environment profile

1. Create a git repo you own (public, or private once private-repo access is
   designed; see `docs/user-environment-profile.md`).
2. Copy `profile.yaml` to `public-pool/profile.yaml` in that repo and edit it.
3. In the portal, set your environment to the repo URL and revision
   (`putEnvironmentProfile`). The hub validates it and stores the pointer and render.
4. Launched sessions apply it in an init step, as your mapped user, the same way
   at every site.

`install.sh.example` shows the expected shape of a dotfiles install script:
idempotent, no `sudo`, writes only under `$HOME`.
