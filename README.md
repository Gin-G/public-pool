# Public Pool

**Public Pool gives researchers one central place to launch a terminal or a
UI (VS Code, a Linux desktop, a terminal, or any web app a site hosts)
running right next to large datasets that would be painful to move.** Independent institutions install it
on Kubernetes clusters they already run; their site agents connect
**outbound only** to a central hub, where researchers sign in once.

This repository holds everything you need to **install and run** Public Pool:
the Helm chart, example values, the operator, site admin and researcher
guides, and the installer. The source code behind it (hub, agent, services,
CRDs, APIs, design docs and ADRs) lives in
[Gin-G/public-pool-src](https://github.com/Gin-G/public-pool-src).

> **Status: Phase 1, working code.** The hub (console, enrollment, work
> orders, tunnel, limits), the site agent, and terminal, code-server and
> desktop sessions run today on k3s, kind and Codespaces. Each site decides
> what it hosts. Datasets,
> environment profiles and the CILogon integration are next. Anything marked **(design)**
> in these docs is not built yet.

## Install

One chart, three shapes, chosen with `role`:

| `role` | Installs | Who |
|---|---|---|
| `hub` | Hub console, public API, enrollment, work orders, session tunnel | The pool operator |
| `site` | Site agent, preflight, session templates, admission fence | Each site admin |
| `hub+site` | Both, in one cluster | A single-node pool, a test or a demo |

Released charts are signed and pin their images by digest
([releasing](https://github.com/Gin-G/public-pool-src/blob/main/docs/releasing.md)):

```bash
helm install rp oci://ghcr.io/gin-g/public-pool --version <X.Y.Z> \
  -n public-pool --create-namespace -f my-values.yaml
```

Or from a checkout of this repository:

```bash
helm dependency build charts/public-pool
helm install rp charts/public-pool -n public-pool --create-namespace -f my-values.yaml
```

The chart's default values alone don't render: start from an example profile
in [`charts/public-pool/examples/`](charts/public-pool/examples/) and follow
the [quickstart](docs/quickstart.md). Joining a pool always takes an
invitation, a confirmed join code and an operator's approval; there is no
auto-enrollment.

## Guides

| Topic | Doc |
|---|---|
| Quickstart (Day-1 cluster → first session) | [docs/quickstart.md](docs/quickstart.md) |
| Pool operator guide | [docs/pool-operator-guide.md](docs/pool-operator-guide.md) |
| Site admin guide | [docs/site-admin-guide.md](docs/site-admin-guide.md) |
| Researcher guide | [docs/researcher-guide.md](docs/researcher-guide.md) |
| Chart values | [docs/chart-values.md](docs/chart-values.md) |
| Site enrollment | [docs/site-enrollment.md](docs/site-enrollment.md) |
| Preflight checks | [docs/preflight.md](docs/preflight.md) |
| Sessions | [docs/sessions.md](docs/sessions.md) |
| Identity mapping | [docs/identity-mapping.md](docs/identity-mapping.md) |
| Datasets | [docs/datasets.md](docs/datasets.md) |
| User environment profile | [docs/user-environment-profile.md](docs/user-environment-profile.md) |
| OpenBao (signing keys) | [docs/openbao.md](docs/openbao.md) |
| Prometheus metrics | [docs/metrics.md](docs/metrics.md) |
| Architecture, threat model, ADRs | [public-pool-src/docs](https://github.com/Gin-G/public-pool-src/tree/main/docs) |

## Layout

```text
charts/public-pool/   the one Helm chart (role: hub | site | hub+site)
  examples/           example values profiles for common cluster shapes
docs/                 install and operating guides
examples/             dataset catalog, identity map, user environment profile
deploy/quick-join/    one-command installer for a machine with no Kubernetes (stub)
```

## Contributing

Chart and guide changes are made here; code changes in
[public-pool-src](https://github.com/Gin-G/public-pool-src), which pins this
repository as a submodule. Read [`AGENTS.md`](AGENTS.md) first.

## License

Apache License 2.0. See [`LICENSE`](LICENSE).
