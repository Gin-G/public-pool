# AGENTS.md

Guidance for AI coding agents (and humans) working in this repository. Read
this first, then the docs it points to. **Keeping this file and the docs true
is part of every change; see [Keeping docs current](#keeping-docs-current).**

## What this is

Public Pool connects Kubernetes clusters in different places, run by different
people, into one pool, and runs remote workloads on them. People sign in at a
central hub with OIDC (any provider); the hub's roles and each cluster's own
policy decide who can use what. A member cluster is a "site", and its agent
connects **outbound only** to the hub. Today's workloads are interactive
sessions in the browser: VS Code, a terminal, a desktop, JupyterLab, or any
web app a site hosts.

It is the public version of Research Pool (ADR-0036). Say "user", not
"researcher", and "OIDC provider", not "CILogon". Old ADRs keep their words.
Datasets, environment profiles, allocations, LDAP or account-API mapping, and
Coder or Open OnDemand backends were dropped, and batch jobs are out of scope: don't build on them or bring them back without asking. What a
person may launch is decided per template and size by the site's admins
(ADR-0037).

**One public repository** (ADR-0040): code, chart, guides and design docs are
all here, in [Gin-G/public-pool](https://github.com/Gin-G/public-pool). A
change to several of them is one commit. Anything committed is public.

Start with: [`README.md`](README.md), [`docs/architecture.md`](docs/architecture.md),
[`docs/security/threat-model.md`](docs/security/threat-model.md),
[`docs/adr/README.md`](docs/adr/README.md).

## Layout

| Path | What |
|---|---|
| `engine/` | Generic "pool of Kubernetes clusters" machinery (Go): enrollment, DPoP proofs (`proof`), signing keys in OpenBao (`keys`, `openbao`), signed work orders (`orderjws`, agent-side checks in `agent/orderauth`), session egress rules (`netguard`), work orders, tunnel, hub console, access/roles, limits, maintenance windows and site removal (`hub/maintenance`), people's settings files (`homefiles`, `hub/homestore`), agent runtime, preflight, CRDs, engine OpenAPI |
| `product/` | Product features: Python/FastAPI services (`services/`), session backend (`sessions/native`, Go; kinds `codeServer`, `terminal`, `desktop`, `jupyterlab`, `web`, and `machine` in `machines.go`), the desktop image (`images/desktop`), identity mapping (`identity/`), product CRDs and OpenAPI |
| `cmd/` | Binaries wiring engine + product: `public-pool-hub`, `public-pool-agent`, `public-pool` CLI |
| `charts/public-pool/` | The one Helm chart, `role: hub \| site \| hub+site` |
| `examples/` | An example identity map |
| `deploy/` | `k3s-local/`, `kind/`, `kind-local/`, `codespaces/` (dev, test and CI harnesses), `quick-join/` (the installer, a stub) |
| `docs/` | User, site admin and operator guides, design docs, ADRs, security docs, releasing |
| `.github/` | CI workflows and helper scripts |
| `.claude/` | Claude Code skills, review agents and hooks for this repo ([below](#working-with-claude-code)) |

## Invariants (do not break these without a new, accepted ADR)

- **`engine/` never imports `product/`** (ADR-0001). CI greps for it.
- **Inside a database transaction, query through it, never the pool**
  (`store.InTx`). A second connection taken while holding one can use the pool
  up and hang the hub. The one exception, the launch limits check, goes
  through `store.Launching`.
- **Member clusters never expose an endpoint to the hub.** Every hub↔site
  interaction starts with the agent's outbound connection.
- **Work orders carry intent, never pod specs.** Pod specs are rendered at the
  site from site-controlled templates; the site has the last word (image
  allowlist, sizes, interfaces, identity map). Never add a payload field that
  lets the hub choose securityContext, volumes, host access, service accounts,
  tolerations, UIDs, or raw spec fragments.
- **No auto-enrollment.** Joining needs an invitation to a signed-in person,
  device-code confirmation, and operator approval (ADR-0014).
- **Session pods stay Pod Security `restricted`** (non-root, mapped UID, all
  capabilities dropped, no SA token, no hostPath).
- **Only the chart defines a machine** (`publicPool.machines`,
  ADR-0041): a workload that may be privileged, in its own namespace, never a
  session pod. The agent may scale it, write its claim and read its pods. Never
  give the agent a right to create or change one, or let the hub or a console
  template describe one. One person at a time; the next never gets the last
  one's pod. `deploy/k3s-local/machines.sh` must pass.
- **Sites own their templates** (ADR-0034). A site's chart templates run as
  the site wrote them, whatever an order says; console templates only within
  the site's `console`, `allowedRegistries` and `requireDigest`. The hub keeps
  no catalog: operators may only ban. Never add a way for the hub to define
  or change what a site runs.
- **A site's admins approve what each person launches** (ADR-0037), per
  template and size, and nobody else can. No approval, no launch: check it in
  the hub's internal API, never only in a page. Anything that takes access
  away stops the sessions it covered.
- **A site's image pins win** (ADR-0032): a template image from a pinned
  repository runs as the site's pin, and the fence enforces it.
- **The admission fence encodes what the agent creates** (ADR-0028 §2). Any
  change to the pods, Services, NetworkPolicies, quotas or namespaces the
  agent writes needs the matching change in
  `charts/public-pool/templates/site/admission-policy.yaml`, and
  `deploy/k3s-local/fence.sh` must pass. Never widen the fence beyond what
  the agent itself does.
- **Brownfield-safe chart:** nothing outside its own namespaces unless an admin
  opts in; no Helm `lookup` auto-detection; default values alone must not
  render.
- **Every API operation declares roles and a listener** (`public`, `agent`,
  `internal`) and matches `docs/security/authz-matrix.md`; CI checks this.
- **Pins are exact.** Dependencies, images (never `latest`), tool versions.
  Actions by commit SHA, base and third-party images by digest, Python
  dependencies by hash (`product/requirements.lock`); CI checks it
  (`.github/scripts/check-pins.py`).
- **Secrets are never stored in plaintext in the DB or logged**; random
  tokens/codes come from `crypto/rand` and are stored hashed. ID tokens are
  the one exception, kept only while needed (ADR-0027): never return a signed
  order from an API, and don't add another place that keeps one.
- **Signing keys live in OpenBao only** (ADR-0023). Never add code that
  generates, stores, or reads a private signing key outside OpenBao Transit
  (tests use `keys.Memory`). Keys are created `exportable=false`; policies
  grant `sign` and public-key reads only.
- **Every work order is signed; the agent acts on signed claims only.**
  Launch orders carry the owner's ID token, verified at the site. Anything
  unsigned or unauthenticated is dropped.
- **Sessions open only for their owner's hub login** (ADR-0023 §1). Don't add
  another way to mint session access.
- **A session is served only on its own site's sessions host** (ADR-0029).
  Never route, link or redirect to a session on another host.
- **Never a wildcard DNS record** (ADR-0029 §6). The sessions Ingress's
  `*.<domain>` rule stays hidden from ExternalDNS; per-site records come
  from the hub's DNSEndpoints. Any change to what the hub writes needs the
  matching change in `charts/public-pool/templates/hub/dns-records.yaml`,
  and `deploy/k3s-local/dns-fence.sh` must pass.
- **Only a `Ready` site runs sessions** (ADR-0026). Any failing or skipped
  blocking or gating preflight check stops every launch at the agent, and the
  hub neither queues nor offers one. Never add a path that launches at a site
  whose network checks haven't passed.
- **Nothing leaves the cluster unencrypted** (ADR-0027). Plain transport only
  to an in-cluster Service (`engine/incluster`); every URL, mail server and
  database outside it uses verified TLS, and browsers are kept on HTTPS.
- **Work orders only move forward** (ADR-0028 §4): queued → delivered →
  running → stopped/failed, and an ended order never changes (a database
  trigger enforces it). Never add a path that revives one.
- **Hub state lives in Postgres, not in the process** (ADR-0038): several
  replicas run at once. The exception is a site's tunnel, which one replica
  holds; reach it through `tunnel.Registry.Dial`, never by assuming it is here.
- **The hub sends a person's settings files as data** (ADR-0039): paths and
  text, checked again at the site, written by the agent with no more rights
  than the session. They go only into the signed order, never into a stored
  payload, an API answer or a log.
- **Session pods never reach the cluster.** Private/reserved ranges are
  always denied (`engine/netguard`); only site admins open ranges, never
  users, and never one containing a cluster address.

## The look

A public swimming pool: the hub's name as a yellow and blue pool sign on
water, gauges that fill with water. Backgrounds are a single colour or
gradient, never a pattern: clear and bright by day, lit from below in dark
mode, which follows the reader's system. One stylesheet,
`engine/hub/console/static/style.css`, serves the console and the launch
pages; use its variables, and check light, dark and phone widths. The header,
navigation, footer and gauges are written twice (`engine/hub/console/templates/layout.html`
and `product/services/public_pool/templates/`): change both. The CSP blocks
scripts, inline styles and anything from another host, so fonts and art live
in `static/`, with their sources in `static/icons/SOURCES.md`. The sign is
live text, since `engine.hub.displayName` can be anything.

## Build, test, lint (mirrors CI)

`.claude/skills/check/check.sh` runs all of this in containers, in parallel, on
the working tree; it needs Docker, `npx` and `helm`, but not Go. The
commands themselves:

```bash
# Go
gofmt -l .                      # must print nothing
go vet ./...
go test -p 1 ./...              # Postgres tests skip unless PP_TEST_DATABASE_URL is set:
PP_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:5432/pp go test -p 1 ./...

# Python (product services)
ruff check . && ruff format --check .
(cd product && pip install -e '.[dev]' && python -m pytest -q)

# Chart (CI also renders every example and runs kubeconform: .github/workflows/chart.yaml)
helm dependency build charts/public-pool
helm lint charts/public-pool -f charts/public-pool/examples/<example>.yaml

# Schemas
go test ./engine/crds/
python .github/scripts/check-api-authz.py
python3 .github/scripts/check-pins.py
npx --yes @redocly/cli@2.79.0 lint engine/api/openapi.yaml product/api/openapi.yaml

# Docs
yamllint -d '{extends: relaxed, rules: {line-length: disable}, ignore: ["charts/public-pool/templates/", "charts/public-pool/charts/"]}' .
npx --yes markdownlint-cli2 "**/*.md"      # config in .markdownlint-cli2.yaml
python3 .claude/skills/check/links.py .
python3 .claude/skills/check/tooling.py .
```

End-to-end flows: `deploy/k3s-local/` (`hub-e2e.py`, `scenarios.sh`) and
`deploy/kind/e2e.sh` (CI). Local installs need OpenBao's unseal-key Secret
first (the deploy scripts create it).

## Keeping docs current

Docs here are design-first and were written ahead of the code. **They must
describe what the code does now.** When a change lands, update everything it
makes untrue in the same commit. A feature is not done until its docs are.

Checklist for a feature change (tick whatever applies):

- [ ] **ADR**: new or changed decision → `docs/adr/NNNN-*.md` (copy
      `0000-template.md`) and add/update its row and status in
      `docs/adr/README.md`.
- [ ] **API**: new/changed endpoint → `engine/api/openapi.yaml` or
      `product/api/openapi.yaml` **and** `docs/security/authz-matrix.md`.
- [ ] **Chart values**: `values.yaml` + `values.schema.json` +
      `docs/chart-values.md` (+ an `examples/` profile if it's a new mode).
- [ ] **RBAC / admission**: `templates/site/rbac.yaml` or
      `admission-policy.yaml` changed → explain why in the commit and update
      the threat model if the agent's reach grows.
- [ ] **DB**: new migration in `engine/hub/store/migrations/` (never edit an
      applied one).
- [ ] **Metrics**: `docs/metrics.md`.
- [ ] **Security posture**: anything touching auth, tokens, cookies, keys,
      network policy, pod specs, or what a compromised hub/site can do →
      `docs/security/threat-model.md` and/or `docs/security/credentials.md`
      (and `docs/openbao.md` for keys). Move items between "design" and
      "implemented" honestly.
- [ ] **Guides**: user-visible behavior → `docs/user-guide.md`,
      `docs/site-admin-guide.md`, `docs/pool-operator-guide.md`,
      `docs/quickstart.md` as relevant.
- [ ] **Package doc comments** (`doc.go`, file headers): say what the package
      does now; remove "not built" notes once code exists.
- [ ] **README / architecture status**: if the phase or a headline capability
      changes.
- [ ] **E2E**: extend `deploy/k3s-local/hub-e2e.py` for new user-visible flows.
- [ ] **This file**: new invariant, command, directory, or gap → update
      `AGENTS.md`.
- [ ] **Agent tooling**: every change, check that the skills, review agents and
      hooks in `.claude/` still say what is true: names, paths, commands,
      steps, roles, what is out of scope. Other agents act on them without
      checking. Something agents will do again → add a skill, and its row
      below. `.claude/skills/check/tooling.py` (in the `docs` checks and CI)
      fails on a path, skill or agent that doesn't exist or isn't listed; it
      can't tell whether the words are right.

Wording rules: mark anything not built as **(design)** or `TODO(...)`; mark
unverified claims about external systems `TODO(verify)`; never describe a
planned control as if it were enforced.

## Working with Claude Code

Skills (`.claude/skills/`), used when they apply or by name:

| Skill | For |
|---|---|
| `check` | Run what CI runs |
| `docs-sync` | Find and fix what a change made untrue |
| `new-adr` | Record a decision |
| `chart-change` | Change the chart, values or examples |
| `session-pod-change` | Change what the agent creates, and the fence with it |
| `local-pool` | Run a whole pool locally, end to end |
| `/release` | Cut a release (only when a person types it) |

Review agents (`.claude/agents/`), both read-only: `security-reviewer` for
anything on a trust boundary, `docs-auditor` for docs against code.

Hooks (`.claude/settings.json`): `guard.py` refuses edits to a committed
migration, to the chart's CRD copies, and any import of `product/` from
`engine/`.
`docs-reminder.py` asks once, when Claude stops with changed code but no
changed docs or `.claude/`, whether either needs updating.

## Implementation status vs. docs (keep this list current)

These docs describe controls that are **not implemented yet**. Don't rely on
them, and remove an entry here (and fix the doc) when the code lands:

- **Recovery statements and `hubTrust.distrust`** (ADR-0012): the recovery
  key is pinned but nothing verifies statements signed with it, and
  `distrust` isn't read. Revoking the hub's OpenBao role is today's way to
  stop a compromised hub from signing.
- **Two-holder detection** for site keys (ADR-0012): not built. Site keys
  live in OpenBao and can't be copied, but nothing freezes a site if two
  agents sign as it.
- **Session auth-proxy sidecar** (`product/sessions/native/authproxy`): a
  stub. Interfaces run without their own auth and rely on the hub's
  login-bound session cookie plus the session NetworkPolicy.
- **Per-session origins**: each site has its own sessions host (ADR-0029),
  but one person's sessions at the same site share it under `/s/<route>/`
  and can still make requests to each other. Since ADR-0023, only the
  owner's login opens a session, and since ADR-0026 a session can't widen a
  service worker's scope or set cookies outside its path.
- **Bundled OpenBao TLS**: its listener is plain HTTP inside the cluster,
  behind a NetworkPolicy (docs/openbao.md).
- **`PF-SESSION-EGRESS` live probe**: the check is static (known cluster
  addresses vs. the deny set), not a connection attempt from a session pod.
- **Quick-join installer** (`deploy/quick-join/install.sh`): stub.
- **Agent side of the site lifecycle** (ADR-0024): the agent doesn't read
  `engine.site.policy.drain`, there's no `public-pool-agent leave`, and a
  removed site's agent keeps retrying until uninstalled. The REST operations
  `suspendSite`, `revokeSite`, `leavePool` and the `public-pool` CLI are
  spec-only. The hub console's maintenance windows (notice, cordon, drain),
  Remove and Delete are built.
- **`Lost` sites and retention** (`engine.hub.siteLostAfter`): only
  `Unreachable` is computed.
- **Portable workspaces** (ADR-0025): design only; no object-storage home, STS
  or sync sidecar. Settings files (ADR-0039) are built, and one way: changes in
  a session don't come back.
- **ADR-0028 leftovers:** the bundled
  OpenBao still automounts the default token (its Kubernetes auth reads it;
  it may only call TokenReview); the hub/agent egress policies are verified
  on k3s's policy controller only (`restrictEgress: false` for CNIs that
  can't reach the API server by ipBlock).
- **Revoking a hub key after its announcement window** (threat model T-1):
  a new key waits 7 days at each site and is dropped if withdrawn in that
  time (ADR-0031), but one already trusted can only be removed by the
  recovery statements that aren't built (sites join again instead).
- **LimitRange and site totals**: session timeouts are enforced (ADR-0033),
  but the only quota is a pod count per person (`maxSessionsPerUser`); no
  LimitRange, no Capsule tenancy; `engine.site.capacity.maxSessions` isn't
  enforced.
- **Hub replicas** (ADR-0038): built and off by default
  (`engine.hub.replicas: 1`). Bundled OpenBao still runs one instance.
- **Approvals are checked at the hub only** (ADR-0037): the agent doesn't know
  who is approved for which template.
- **Agent restart during a launch**: nothing resumes an order that was
  delivered but not yet running. If its pod exists, it is reaped at its idle
  timeout or longest run.
- **`web` images need `/bin/sh` and `awk`**: the init container runs them from
  the session's own image, so distroless images fail to start.
- **End-to-end tests aren't in CI**: `deploy/kind/e2e.sh` is a dry run, and
  the rewritten quickstart hasn't been followed on a fresh cluster.
- **Home mounts**: not built, nor `PF-INTERFACE`, `PF-REGISTRY-PULL` and the
  other checks marked unbuilt in docs/preflight.md. The admission
  fence allows emptyDir volumes only: mounts need a fence change in the same
  release (ADR-0028).
- **Site CRD controllers**: no `SiteOffer`, `WorkOrder` or `Session`
  objects are written; the agent renders pods directly. No site audit log (the session namespace's annotations are
  the record), and the `public-pool` CLI is a stub.
- **Release integrity** (threat model T-7): images and the chart are signed
  (cosign keyless), with SBOM and provenance, and everything is pinned
  (ADR-0027 §6). Not yet: reproducible builds checked independently,
  verifying subchart tarballs.
- **Machines** (ADR-0041): built, tested with a stand-in. Steam Headless
  starts on a GPU node; no game tried. noVNC only: no sound, controllers or game streaming
  (ADR-0035). The Launch page doesn't show that one is in use. Their longest
  run is the agent's to enforce, not Kubernetes'. No settings files.
- **Desktop clipboard and file transfer** (ADR-0034): not checked or
  configurable.
- **Rate limits and audit coverage** (authz-matrix rules 4-5): only join-code
  requests and code lookups and confirmations are rate-limited; denials aren't audited.
- **Values nothing reads**: `publicPool.auth.*` (except `existingSecret`,
  `issuer`, `provider`), `allowedIdPs`/`accessIdP`, `sessionScratch`,
  `homeMount`, `tokenTTL`, `engine.site.keyRotationPeriod`,
  `organization`/`contactURL`, `sessionLabels`, `platform.scheduling.sessions`,
  `policyEngine`, `secrets.*`. docs/chart-values.md marks each **(design)**.
- **Product API operations without handlers**: the portal serves only
  `/api/v1/sessions*`; `getMe`, audit and metrics
  operations are spec-only, and `check-api-authz.py` checks specs,
  not handlers.

## Working conventions

- Small, focused commits; message says what changed and cites the ADR.
- Add tests next to the code (`*_test.go`, `product/services/tests/`).
- Prefer the site's checks over the hub's: anything the hub sends, the agent
  re-validates.
- Don't commit secrets, kubeconfigs, `bin/`, or `dist/` (see `.gitignore`).
