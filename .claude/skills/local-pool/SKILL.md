---
name: local-pool
description: Run a whole Public Pool (hub, site, sign-in, sessions) on this machine to see a change working or run the end-to-end tests. Use when asked to run, start, demo or screenshot the app, or to verify a user-visible change beyond unit tests.
---

# Run a local pool

Two ways; both install the chart as `hub+site` with Dex for sign-in.

| | Throwaway kind cluster | Standing k3s |
|---|---|---|
| Use for | Testing a change end to end | Clicking around, development |
| Start | `deploy/kind-local/e2e.sh` (`--keep` leaves it up) | `deploy/k3s-local/hub-setup.sh` |
| Needs | kind, helm, kubectl, openssl, Docker or Podman | k3s installed once with sudo (its README) and `~/.kube/k3s-local.yaml` |
| Address | `https://pool.kind.localhost:8443` | `https://pool.k3s.localhost` |
| Remove | `deploy/kind-local/e2e.sh --down` | leave it; it's the user's |

Before starting:

- A k3s pool from before the `rp` to `pp` rename must be removed and installed
  again (ADR-0036). It's the user's, so ask first.
- Check what exists: `command -v kind`, `ls ~/.kube/k3s-local.yaml`. Don't
  install anything on the user's system: tell them what's missing. k3s needs
  their sudo password.
- **Never use the default kubeconfig.** It may point at a real cluster. The
  scripts set their own; for `kubectl`, pass
  `KUBECONFIG=~/.kube/k3s-local.yaml` or `deploy/kind-local/.kubeconfig`.
- Prefer kind for tests. `hub-e2e.py` resets the pool it runs against,
  so don't run it on a k3s pool the user is using without asking.

The kind pool runs two hub replicas, and its test kills the one holding the
site's tunnel (ADR-0038); k3s runs one. Reading hub logs, look at both pods:
`kubectl -n public-pool logs -l app.kubernetes.io/component=hub --prefix`.

If only `kind` is missing, a release binary checked against its published
checksum, in your scratch directory, is enough (`KIND=/path/to/kind`).

Sign in as `operator@example.org`, `researcher@example.org` (a site admin or
ordinary user) or `other@example.org` (not invited); password
`public-pool-dev`. A first build of all images takes many minutes, so run
it in the background. `SKIP_BUILD=1` reuses them.

Look at it:

```bash
kubectl -n public-pool logs deploy/pp-public-pool-agent --tail=50    # preflight, orders
kubectl -n public-pool logs deploy/pp-public-pool-hub --tail=50
kubectl get pods -A -l app.kubernetes.io/component=session
```

No launches? The site must be `Ready`: its page in the console lists failing
checks. A site user also needs an approval for that app and size (the site
page's Access tab, by a site admin; ADR-0037). For new user-visible behavior, extend `deploy/k3s-local/hub-e2e.py`.
