# Hub e2e on a throwaway kind cluster

Runs [`deploy/k3s-local/hub-e2e.py`](../k3s-local/hub-e2e.py) on a
kind cluster that is created for the run and deleted after it, so it never
touches another cluster on this machine (your local k3s may be a site of
another hub).

```bash
deploy/kind-local/e2e.sh          # create, set up, test, delete
deploy/kind-local/e2e.sh --keep   # keep the cluster afterwards
deploy/kind-local/e2e.sh --down   # delete it
```

It sets up what `deploy/k3s-local/hub-setup.sh` does (dev CA, Dex, Mailpit,
CloudNativePG, the chart as `hub+site`) under `*.kind.localhost`, plus Traefik,
which kind doesn't ship. The hub runs two replicas here, and the test kills
the one holding the site's tunnel while a session is open (ADR-0038). Traefik is published on host port 8443 because
rootless Podman can't bind 443; inside the cluster everything uses 443, and
the test maps 443 to 8443 on this machine only. The kubeconfig stays in this
directory (`.kubeconfig`, gitignored), never in `~/.kube/config`.

Needs kind (`KIND=/path/to/kind` if it's not on `PATH`), helm, kubectl,
openssl, python3, and Docker or Podman (detected; Podman uses kind's Podman
provider). `SKIP_BUILD=1` reuses the images already loaded.
