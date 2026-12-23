---
name: release
description: Prepare and cut a Public Pool release (signed images and chart from a git tag).
disable-model-invocation: true
---

# Release

`docs/releasing.md` is the reference. A pushed `vX.Y.Z` tag builds, signs and
publishes everything, and a version is never reused, so everything is checked
before the tag.

1. **Clean and current:** on `main`, nothing uncommitted, level with
   `origin/main`.
2. **CI is green** on this commit: `gh run list --commit "$(git rev-parse HEAD)"`.
3. **What CI doesn't run:** `deploy/k3s-local/fence.sh`,
   `deploy/k3s-local/machines.sh`, `deploy/k3s-local/dns-fence.sh` and `deploy/kind-local/e2e.sh`. Run them or
   list them as not run.
4. **Docs:** "Implementation status vs. docs" in `AGENTS.md` is true, and
   `docs/roadmap.md` "Before the first release" has nothing left that blocks.
5. **First release only:** the repository settings in `docs/releasing.md`
   "Configuration" (the `release` environment, the tag ruleset).
   The packages become public after the first push.
6. **Breaking changes** since the last tag: values renamed or defaults changed,
   migrations, a payload an older agent refuses. Sites upgrade on their own
   schedule, so a new hub must work with the previous agent. Write them up for
   the release notes.
7. Propose the version (use `-rc.1` for the first try) with a short summary of
   1 to 6, and **ask the user before tagging**. Pushing the tag publishes.
8. After approval: `git tag vX.Y.Z && git push origin vX.Y.Z`, watch
   `gh run watch`, then run the verify commands from `docs/releasing.md`.
9. Check that the chart and images pull signed out.
