# Public Pool

**Public Pool connects Kubernetes clusters in different places into one pool,
and lets people run workloads on them from one front door.** Anyone with a
cluster can offer it as a *site*. People sign in once at the *hub* with
OpenID Connect (OIDC), and see only the sites and apps they have been given
access to.

What runs today is interactive sessions in the browser: VS Code, a terminal,
a Linux desktop, or any web app a site hosts.

> **Status: Phase 1, working code, no release yet.** The hub, the site agent
> and sessions run on local k3s, kind and Codespaces. [`AGENTS.md`](AGENTS.md)
> lists what is designed but not built.

To install it, follow the [quickstart](docs/quickstart.md). To try it on one
machine first, use the [local k3s setup](deploy/k3s-local/README.md).

## How it works

1. A **pool operator** installs the hub and points it at an OIDC provider.
2. A **site admin** installs the same chart on their cluster as a site. The
   agent connects *out* to the hub; nothing on the cluster is exposed. The
   site joins once its admin confirms a code and the operator approves it.
3. The operator, or the site's admin, gives people access to the site.
4. A **user** signs in, picks an app, a site and a size, and launches. The
   session opens in their browser, through the agent's outbound connection, with
   their own `.bashrc` and other settings files in it, whichever site it is at.

## Who can access what

Two parties decide, and both have to agree:

| | Decides | How |
|---|---|---|
| **Hub** | Who may sign in, who may launch which app at which size, how much they may run | OIDC sign-in, invitations, roles (operator, site admin, site user), approvals by each site's admins, limits |
| **Site** | Who may run on its cluster, and what | Checks the person's sign-in with the identity provider itself, then its own allow and deny lists, required claims, templates, sizes and image rules |

The hub can't widen what a site allows. It sends signed orders that say *what*
was asked for, never how to run it: the site renders the pod from its own
templates. A site admin's removal of someone can't be overridden by an
operator.

## Core design positions

- **Clusters never expose their API server.** Every hub-to-site exchange
  starts with the agent's outbound connection.
- **Sites keep sovereignty.** They decide what they host, can turn anyone
  away, and can leave at any time. Operators can only ban
  ([ADR-0034](docs/adr/0034-sites-own-templates.md)).
- **Joining is by invitation, with approval.** There is no auto-enrollment
  ([ADR-0014](docs/adr/0014-site-admin-sign-in.md)).
- **Any OIDC provider.** Nothing is tied to one
  ([ADR-0036](docs/adr/0036-public-pool-is-its-own-product.md)).
- **Sessions are locked down.** Unprivileged pods, no Kubernetes access, no
  route into the cluster's network, and a time limit. (A site can opt in to
  privileged [machines](docs/site-admin-guide.md#machines-steam-and-other-software-that-needs-a-whole-computer)
  for people it trusts.)
- **Safe on a cluster you already run.** One Helm chart, which changes nothing
  outside its own namespaces unless an admin opts in.
- **Reusable core.** The machinery for a pool of clusters lives in `engine/`
  and never imports `product/`
  ([ADR-0001](docs/adr/0001-engine-product-boundary.md)).

## Guides

| For | Doc |
|---|---|
| Trying it out | [Quickstart](docs/quickstart.md), [local k3s](deploy/k3s-local/README.md) |
| Users | [User guide](docs/user-guide.md) |
| Site admins | [Site admin guide](docs/site-admin-guide.md), [enrollment](docs/site-enrollment.md), [preflight](docs/preflight.md), [identity mapping](docs/identity-mapping.md) |
| Pool operators | [Pool operator guide](docs/pool-operator-guide.md), [chart values](docs/chart-values.md), [metrics](docs/metrics.md) |
| Developers | [Architecture](docs/architecture.md), [decisions](docs/adr/README.md), [AGENTS.md](AGENTS.md), [releasing](docs/releasing.md) |
| Security | [Threat model](docs/security/threat-model.md), [authorization matrix](docs/security/authz-matrix.md), [credentials](docs/security/credentials.md) |
| What's next | [Roadmap](docs/roadmap.md), [prior art](docs/prior-art.md) |

## Repository layout

```text
cmd/                  binaries: public-pool-hub, public-pool-agent, public-pool CLI (stub)
engine/               generic pool machinery (Go): hub/, agent/, api/, crds/
product/              sessions (Go), launch pages and sessions API (Python),
                      identity mapping, desktop image
charts/public-pool/   the Helm chart, with example values in examples/
examples/             an example identity map
deploy/               local and test clusters: k3s-local/, kind-local/, kind/, codespaces/;
                      quick-join/ (installer, a stub)
docs/                 guides, architecture, decision records, security, releasing
.claude/              skills, agents and hooks for working here with Claude Code
.github/              CI
```

## Where this came from

Public Pool is the public version of Research Pool, which gave researchers
sessions on institutions' clusters. It shares that project's engine, and is for
anyone with clusters to share
([ADR-0036](docs/adr/0036-public-pool-is-its-own-product.md)).

## License

Apache License 2.0. See [`LICENSE`](LICENSE).
