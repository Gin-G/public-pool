# Public Pool

> **Status: Phase 1, working code.** The hub (console, enrollment, work
> orders, tunnel, limits), the site agent, and terminal, code-server and
> browser-desktop sessions run today on local k3s, kind and Codespaces. Each
> site decides what it hosts (ADR-0034). Datasets,
> environment profiles and the CILogon integration are next. What's designed
> but not built yet is listed in [`AGENTS.md`](AGENTS.md).

**Public Pool gives people one central place to launch a terminal or a UI
(VS Code / code-server, a Linux desktop, or any web app a site hosts) running
right next to large datasets, or bigger machines, than they have at home.**

This repository is the source: hub, site agent, services, CRDs, APIs, design
docs and ADRs. **To install Public Pool**, use
[Gin-G/public-pool](https://github.com/Gin-G/public-pool): the Helm chart,
example values and the operator, site admin and researcher guides. It is
pinned here as a git submodule at `install/`
(`git clone --recurse-submodules`, or `git submodule update --init`), with
`charts/` and `examples/` linked to it.

## Success criterion

**An admin with a Day-1 Kubernetes cluster can install Public Pool and have a
researcher in a session next to that site's data in under one day.**

- [`docs/quickstart.md`](https://github.com/Gin-G/public-pool/blob/main/docs/quickstart.md) budgets time for each step and
  keeps the prerequisites minimal: a conformant cluster, a default
  StorageClass, a way to serve HTTPS (or the hub-proxied tunnel), outbound
  internet access to the hub, and at least one dataset to expose.
- The Phase 1 end-to-end test on fresh kind clusters follows only the
  quickstart, is timed, and runs in CI.

## The core flow

1. Log in once at the central portal (ACCESS through CILogon).
2. Find a dataset, or pick a site.
3. See which pool sites host that data and allow you to use them.
4. Launch a terminal, code-server, a desktop, or whatever else that site hosts, with
   the data mounted and your personal environment applied.
5. Work, then stop the session (or let it idle out).

## Why this doesn't exist yet

OSPool and OSDF (PATh) federate batch capacity and data delivery. NRP Nautilus
runs one shared cluster across many sites. Chameleon federates bare-metal
testbed sites on OpenStack. Coder and Open OnDemand provide interactive
sessions within one organization. None of them is a cloud-native package that
independent institutions install on clusters they already run, to give
researchers interactive sessions next to their data from one front door. See
[`docs/prior-art.md`](docs/prior-art.md).

## Core design positions

- **Data locality decides placement.** A dataset catalog maps datasets to the
  sites that host them and how to mount them.
- **Sites keep sovereignty.** Each institution runs its own cluster, chooses
  what data and capacity it offers, and can veto, drain, or leave at any time.
- **Identity and data permissions are the hard problem.** One pool identity is
  mapped to the correct POSIX identity (UID, GIDs) at each site, so mounted data
  shows the right owners and permissions
  ([`docs/identity-mapping.md`](https://github.com/Gin-G/public-pool/blob/main/docs/identity-mapping.md)).
- **Environments belong to the user.** A user-owned environment profile renders
  the same way at every site.
- **Member clusters never expose their kube-apiserver.** All hub-to-site
  communication starts with the site agent's outbound connection.
- **Joining is by invitation only.** A site admin signs in to the hub, holds
  an invitation issued to them, and confirms their cluster's join code; only
  then does a join request exist, and every request needs explicit operator
  approval. There is no auto-enrollment
  ([ADR-0014](docs/adr/0014-site-admin-sign-in.md)).
- **Brownfield-safe and cloud-native.** One Helm chart works on a new or a
  long-running cluster and changes nothing outside its own namespaces unless an
  admin opts in.
- **Reusable core.** Generic "pool of Kubernetes clusters" machinery lives in
  `engine/`, research features in `product/`. The engine never imports the
  product ([ADR-0001](docs/adr/0001-engine-product-boundary.md)).

## Actors

| Actor | Does |
|---|---|
| **Researcher** | Logs in through ACCESS/CILogon and launches sessions. [Guide](https://github.com/Gin-G/public-pool/blob/main/docs/researcher-guide.md) |
| **Site admin** | Signs in to the hub, installs the chart with `role: site`, confirms the cluster's join code, publishes datasets and capacity, sets local policy. [Guide](https://github.com/Gin-G/public-pool/blob/main/docs/site-admin-guide.md) |
| **Pool operator** | Installs the chart with `role: hub`, invites site admins, approves sites in the hub console. [Guide](https://github.com/Gin-G/public-pool/blob/main/docs/pool-operator-guide.md) |

## Architecture at a glance

- **Hub** (`role: hub`): portal, the only public API, enrollment, registries
  (sites, offers, datasets, environment profiles), placement, signed work
  orders, session tunnel endpoint, audit log.
- **Site** (`role: site`): an agent that connects out to the hub, runs
  preflight, publishes its offer, maps identities, verifies every signed work
  order, and creates session pods from site-owned templates. It runs sessions
  only while preflight is `Ready` (ADR-0026). **(design)** Publishing a
  dataset catalog, and reconciling the `Session`, `UserEnvironment`,
  `DatasetMount`, `SiteOffer` and `WorkOrder` resources (schemas only).
- **Session**: one pod per session running the interface as the mapped UID,
  under Pod Security `restricted`, reachable only from the agent.
  **(design)** An auth proxy, the user's environment, and read-only dataset
  mounts.
- `role: hub+site` installs both in one cluster (single-node pool, CI).

| Topic | Doc |
|---|---|
| Architecture and diagrams | [docs/architecture.md](docs/architecture.md) |
| Quickstart (Day-1 → first session) | [docs/quickstart.md](https://github.com/Gin-G/public-pool/blob/main/docs/quickstart.md) |
| Chart values | [docs/chart-values.md](https://github.com/Gin-G/public-pool/blob/main/docs/chart-values.md) |
| Preflight checks | [docs/preflight.md](https://github.com/Gin-G/public-pool/blob/main/docs/preflight.md) |
| Prometheus metrics | [docs/metrics.md](https://github.com/Gin-G/public-pool/blob/main/docs/metrics.md) |
| Site enrollment | [docs/site-enrollment.md](https://github.com/Gin-G/public-pool/blob/main/docs/site-enrollment.md) |
| Sessions | [docs/sessions.md](https://github.com/Gin-G/public-pool/blob/main/docs/sessions.md) |
| Identity mapping | [docs/identity-mapping.md](https://github.com/Gin-G/public-pool/blob/main/docs/identity-mapping.md) |
| Datasets | [docs/datasets.md](https://github.com/Gin-G/public-pool/blob/main/docs/datasets.md) |
| User environment profile | [docs/user-environment-profile.md](https://github.com/Gin-G/public-pool/blob/main/docs/user-environment-profile.md) |
| Threat model | [docs/security/threat-model.md](docs/security/threat-model.md) |
| Authorization matrix | [docs/security/authz-matrix.md](docs/security/authz-matrix.md) |
| Credentials and rotation | [docs/security/credentials.md](docs/security/credentials.md), [ADR-0012](docs/adr/0012-credential-lifecycle.md) |
| Prior art | [docs/prior-art.md](docs/prior-art.md) |
| Roadmap ("Later") | [docs/roadmap.md](docs/roadmap.md) |
| Pilot metrics | [docs/pilot-log.md](docs/pilot-log.md) |
| Decisions | [docs/adr/](docs/adr/) |

## Phases

- **Phase 0 (done):** docs, ADRs, API/CRD schemas, a chart skeleton with a
  complete `values.yaml`, `values.schema.json`, and example profiles.
- **Phase 1 (now, homelab PoC):** following only the quickstart, timed: install
  `role: hub+site` on one homelab node, publish one dataset, log in, and launch
  a terminal and code-server session next to it, with static identity mapping
  and a user environment profile. CI runs the same flow on kind (one hub + two
  sites).
- **Phase 2 (Codespaces scale-out):** join several ephemeral k3s sites
  from GitHub Codespaces to the homelab hub through the outbound agent and the
  hub tunnel. Exercise placement by dataset, site churn, and leave/rejoin.
- **Phase 3 (production HPC sites):** install as sites on existing clusters with all bundled
  dependencies off, CILogon/ACCESS login, datasets on the center's shared file system, a real
  identity-mapping provider, and the Jupyter and desktop interfaces.
- **Phase 4 (more organizations):** onboard outside institutions, and use
  [`docs/pilot-log.md`](docs/pilot-log.md) metrics to support a funding
  proposal. Pick items from [`docs/roadmap.md`](docs/roadmap.md) as needed.

## Repository layout

```text
docs/                 design docs, ADRs, security, release process
cmd/                  binary entry points that wire engine + product together
                      (public-pool-agent, public-pool-hub, public-pool CLI)
engine/               generic pool machinery (Go): api/, hub/, agent/, crds/
product/              research features: api/, portal/, services/ (Python),
                      identity/, sessions/native/ (Go), crds/, images/base/
install/              submodule: Gin-G/public-pool (chart, examples, guides)
charts/ -> install/charts      the one Helm chart (role: hub | site | hub+site)
examples/ -> install/examples  dataset catalog, identity map, user env profile
deploy/               k3s-local/ and kind-local/ (dev + fence tests), kind/ (CI e2e), codespaces/
.github/workflows/    lint, schema + OpenAPI validation, images, release, timed kind e2e
```

## License

Apache License 2.0. See [`LICENSE`](https://github.com/Gin-G/public-pool/blob/main/LICENSE).
