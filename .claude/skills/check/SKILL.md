---
name: check
description: Run this repo's tests and linters the way CI does (Go, Python, OpenAPI, docs and links, Helm chart), in containers, on the working tree. Use before saying a change is done, before committing, or when asked to run the tests, lint, or check CI. Go is often not installed locally, so use this instead of calling go directly.
---

# Check

```bash
.claude/skills/check/check.sh              # everything, groups in parallel
.claude/skills/check/check.sh go           # one or more of: go python specs docs chart
GO_TEST=./product/sessions/native .claude/skills/check/check.sh go   # while iterating
```

It copies the working tree (uncommitted changes included),
so it never writes to the checkout. It needs Docker, `npx` and `helm`. The
first run downloads images and modules and takes several minutes; later ones
use a cache. For a full run, use a 10-minute timeout or run it in the
background.

Pick groups by what changed:

| Changed | Run |
|---|---|
| `*.go`, migrations, CRDs, `values.yaml` | `go` (tests read the chart's values and CRD copies) |
| `*.py`, workflows, pins, YAML | `python` |
| `openapi.yaml`, `authz-matrix.md` | `specs python` |
| Markdown, anything in `.claude/` | `docs` (links, and that the tooling names real files) |
| Anything under `charts` | `chart go` |

**It doesn't cover real clusters.** Say so in your report, and run the script
that applies:

- session pods or the admission fence: `deploy/k3s-local/fence.sh` (needs Go);
- machines (`product/sessions/native/machines.go`, `templates/site/machines.yaml`):
  `deploy/k3s-local/machines.sh`;
- the hub's DNS records: `deploy/k3s-local/dns-fence.sh`;
- user-visible flows: the `local-pool` skill.

Report failures with their output. A skipped group is "not run", never "passed".
