# AGENTS.md

Guidance for AI coding agents (and humans) working in this repository.
**Keeping this file and the docs true is part of every change.**

## What this is

The install side of Public Pool: the Helm chart, example values, the
installer, and the guides for pool operators, site admins and researchers.
The code (hub, agent, services, CRDs, OpenAPI), the design docs, ADRs and
security docs live in
[Gin-G/public-pool-src](https://github.com/Gin-G/public-pool-src), whose
`AGENTS.md` holds the full invariants and the "Implementation status vs.
docs" list. Read it before changing anything security-relevant here.

public-pool-src pins this repository as a git submodule at `install/` and
links `charts/` and `examples/` to it. Its Go tests read the chart's
`values.yaml`, `_helpers.tpl` and CRD copies, its fence scripts render this
chart, and its release workflow packages this chart with the released images
pinned by digest. So:

- A change here that the code depends on (values the agent or hub read, the
  admission fence, RBAC, CRD copies) lands here first, then in
  public-pool-src together with the submodule bump and the matching code.
- CRDs under `charts/public-pool/files/crds/` are copies of
  `engine/crds/*.yaml` and `product/crds/*.yaml` in public-pool-src; never
  edit them here alone (`go test ./engine/crds/` there fails on drift).

## Layout

| Path | What |
|---|---|
| `charts/public-pool/` | The one Helm chart, `role: hub \| site \| hub+site` |
| `charts/public-pool/examples/` | Values profiles; CI renders every one |
| `docs/` | Install and operating guides, chart values reference |
| `examples/` | Dataset catalog, identity map, user environment profile |
| `deploy/quick-join/` | One-command installer (stub, ADR-0013) |
| `.github/` | Chart render + kubeconform, lint, pin checks |

## Invariants (from public-pool-src's AGENTS.md; do not break)

- **Brownfield-safe chart:** nothing outside its own namespaces unless an
  admin opts in; no Helm `lookup` auto-detection; default values alone must
  not render.
- **The admission fence encodes what the agent creates** (ADR-0028 §2).
  `templates/site/admission-policy.yaml` changes only together with the
  agent code in public-pool-src, and `deploy/k3s-local/fence.sh` there must
  pass. Never widen the fence beyond what the agent itself does.
- **Never a wildcard DNS record** (ADR-0029 §6): `templates/hub/dns-records.yaml`
  changes only with the hub code, and `deploy/k3s-local/dns-fence.sh` there
  must pass.
- **Session pods stay Pod Security `restricted`.**
- **Sites own their templates** (ADR-0034): `publicPool.sessions.templates`
  run as written; console templates only within `console`,
  `allowedRegistries` and `requireDigest`. Docs never describe the hub
  choosing what a site runs; operators can only ban.
- **Pins are exact.** Actions by commit SHA; third-party images in
  `values.yaml` (OpenBao, Postgres, the preflight test image) by digest;
  never `latest`. `.github/scripts/check-pins.py` checks it.
- **No auto-enrollment.** Examples and guides never describe a way to join
  without an invitation, a confirmed join code and operator approval.

## Check (mirrors CI)

```bash
helm dependency build charts/public-pool
helm lint charts/public-pool -f charts/public-pool/examples/<example>.yaml
# .github/workflows/chart.yaml renders every example and runs kubeconform
python3 .github/scripts/check-pins.py
yamllint -d '{extends: relaxed, rules: {line-length: disable}, ignore: ["charts/public-pool/templates/", "charts/public-pool/charts/"]}' .
npx --yes markdownlint-cli2 "**/*.md"      # config in .markdownlint-cli2.yaml
```

## Keeping docs current

- **Chart values:** `values.yaml` + `values.schema.json` +
  `docs/chart-values.md` (+ an `examples/` profile for a new mode).
- **Guides:** user-visible behavior → `docs/quickstart.md`,
  `docs/pool-operator-guide.md`, `docs/site-admin-guide.md`,
  `docs/researcher-guide.md`.
- Links to design docs and ADRs point at public-pool-src by full URL.
- Mark anything not built as **(design)** or `TODO(...)`; never describe a
  planned control as if it were enforced.
