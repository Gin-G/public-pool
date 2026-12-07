# Local k3s (Phase 1 development target)

A single-node k3s on your own machine, used to prove each Phase 1 piece against
a real cluster: **preflight**, and the **hub** with site enrollment (one
release as `hub+site`: this cluster joins its own hub through the normal
invitation and approval).

k3s ships everything preflight needs:

- a default StorageClass (`local-path`)
- a default IngressClass (`traefik`)
- NetworkPolicy enforcement (kube-router)

## 1. Install k3s (needs sudo)

Run this in a normal terminal, because sudo needs to prompt for your password. Claude Code's `!` prefix can't answer that prompt.

```bash
curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION=v1.37.2+k3s1 sh -
```

- **Pinned version:** bump it on purpose, not by accident. The installer downloads the release's `sha256sum-amd64.txt` and verifies the binary against it before installing (seen with v1.37.2+k3s1).
- **Ports:** k3s takes 6443 (API). Its bundled load balancer also takes 80 and 443 on the host, so stop anything else using them first.
- **WSL2:** systemd must be enabled (`/etc/wsl.conf`: `[boot] systemd=true`).

## 2. Give yourself a kubeconfig for it

```bash
mkdir -p ~/.kube
sudo cat /etc/rancher/k3s/k3s.yaml > ~/.kube/k3s-local.yaml
chmod 600 ~/.kube/k3s-local.yaml
KUBECONFIG=~/.kube/k3s-local.yaml kubectl get nodes
```

This is a separate file on purpose. Your default kubeconfig and its current
context stay untouched, and preflight refuses to run unless you name the
cluster explicitly.

## 3. Run preflight

Needs Go (the version in `go.mod`).

```bash
deploy/k3s-local/preflight.sh                     # all checks, text output
deploy/k3s-local/preflight.sh --output json       # SiteOffer-style conditions
deploy/k3s-local/preflight.sh --check PF-NETPOL-ENFORCED
deploy/k3s-local/preflight.sh --keep-test-resources   # leave the scratch namespace to inspect
```

The script:

1. applies the CRDs from `engine/crds` and `product/crds`
2. creates the `public-pool` namespace
3. loads `examples/identity-map.yaml` as the identity map
4. builds and runs `public-pool-agent preflight`

Test pods run in a temporary `rp-s-preflight-*` namespace under Pod Security
"restricted", and the namespace is deleted afterwards. Leftovers can be found
with:

```bash
kubectl get ns -l public-pool.io/component=preflight
```

Run this way, preflight uses **your** admin rights. `PF-RBAC` then reports
`Sufficient`, not `LeastPrivilege`, because an admin can do everything. To
test the real agent permissions, use the scenarios below.

## 4. Scenario tests: install the chart and try to break it

```bash
deploy/k3s-local/scenarios.sh
```

Installs the chart (as `hub+site`, from `values.yaml`) and checks everything
built so far. Run `hub-setup.sh` (section 7) once first: it creates the
images, secrets, and database operator the install needs.

| | Asserts |
|---|---|
| S1 | The chart installs: CRDs, least-privilege RBAC, the admission fence, agent config, and the preflight Job |
| S2 | Preflight run **as the chart's preflight ServiceAccount** reaches `Ready`, and `PF-RBAC` reports `LeastPrivilege` |
| S3 | The agent identity cannot escape: no namespaces outside `rp-s-*`, no binding in `kube-system`, no `cluster-admin`, no pods in `default`, no secrets. Each denial is checked against the layer that should block it (admission fence, RBAC, or RBAC escalation prevention) |
| S4 | Failure paths: a broken identity map blocks the site (exit 1), a missing storage or ingress class degrades it (exit 0), skipping a check skips its dependents, and there is no run without a named cluster |
| S5 | The in-cluster preflight Job completes `Ready` (image from the local registry, section 5) |
| S6 | No test namespaces are left behind |

`fence.sh` needs only Docker or Podman, Go, Helm and Python: it starts a
throwaway k3s API server per Kubernetes version (1.31 and a current one),
applies the chart's site RBAC and admission fence (rendered with
`fence-values.yaml`), and as the agent's ServiceAccount creates exactly what
the agent creates for a session (all admitted), tries 50 escapes
(`fence-test.py`: LoadBalancer and externalIPs Services, a deleted or widened
NetworkPolicy, pods on a node, as UID 999 or group 0, with a PVC or CSI
volume, another image, a wildcard toleration, a GPU variable, the hub's version of a repository the site pins, an image it
doesn't pin with `pinnedOnly`, and so on; all refused), and runs `PF-POD-SECURITY` and `PF-ADMISSION-FENCE` (pass, then fail
once the fence is unbound) (ADR-0028 §2).

`dns-fence.sh` does the same for the hub's sessions DNS records (ADR-0029
§6), with the same needs. On a throwaway k3s API server per version, with a
DNSEndpoint CRD carrying ExternalDNS's schema (`testdata/`), it applies the
hub's ServiceAccount, Role and records fence (rendered with
`dns-values.yaml`). As the hub's ServiceAccount, it runs the real reconciler:
create, steady state, one site leaving and one joining, all admitted. It then
tries 28 records a stolen hub token might write (`dns-fence-test.py`: the
hub's own host, a wildcard, a name under a site's host, another target, type,
TTL or provider setting, a second endpoint, someone else's record changed or
deleted, another namespace; all refused). Finally it unbinds the fence and
checks that a hijack is then admitted, proving the fence is what refuses it.

## 5. Images: the local registry

`hub-setup.sh` (section 7) runs a small registry inside k3s at `localhost:5000`
(`registry.yaml`) and pushes the hub and agent images there, so no
`sudo k3s ctr images import` is needed. k3s's containerd pulls `localhost`
images over plain HTTP. `values.yaml` points the chart at them with tag `dev`
and `pullPolicy: Always`; re-running `hub-setup.sh` rebuilds and restarts.

## 6. Network policy: the failing case

The scenarios only show `PF-NETPOL-ENFORCED` passing. To prove it also
*fails* on a cluster that accepts NetworkPolicy objects but doesn't enforce
them, turn off k3s's built-in policy controller (kube-router), run the test,
then turn it back on. Needs sudo, so run it in a normal terminal.

```bash
deploy/k3s-local/netpol.sh on        # baseline: Enforced, Ready

# Turn enforcement off.
echo 'disable-network-policy: true' | sudo tee /etc/rancher/k3s/config.yaml
sudo systemctl restart k3s
# kube-router's iptables rules outlive it; remove them so nothing is half-enforced.
sudo sh -c 'iptables-save | grep -v KUBE-ROUTER | iptables-restore'
sudo sh -c 'ip6tables-save | grep -v KUBE-ROUTER | ip6tables-restore'

deploy/k3s-local/netpol.sh off       # NotEnforced: Degraded (no sessions) either way

# Turn enforcement back on.
sudo rm /etc/rancher/k3s/config.yaml
sudo systemctl restart k3s
deploy/k3s-local/netpol.sh on
```

`netpol.sh` runs the check twice in each mode, with
`platform.networkPolicy.enabled` set to `true` and then `false`; it is Gating
both times (ADR-0026). In `off` mode each run takes about a minute, because the check keeps
retrying for 45 s before it decides nothing is enforcing the policy.

## 7. Hub: invite, confirm, and approve this cluster

```bash
deploy/k3s-local/hub-setup.sh
```

Re-runnable, no sudo. It sets up:

| Piece | What | Why |
|---|---|---|
| Images | hub + agent, built and pushed to `localhost:5000` | section 5 |
| TLS | a dev CA and a certificate for `pool.`, `pool-agents.`, `dex.` `k3s.localhost`, in `.pki/` (gitignored) | the hub and Dex need HTTPS |
| CoreDNS | `*.k3s.localhost` → Traefik, inside the cluster | pods reach the hub and Dex by the same names as your browser |
| CloudNativePG | operator chart 0.29.2, then a one-instance Postgres `Cluster` from our chart | the hub's database (ADR-0011) |
| Dex | `dex.yaml`: an OIDC provider with three test users | stands in for CILogon |
| Mailpit | `mail.yaml`: catches the hub's invitation emails; read them at <https://mail.k3s.localhost> | `engine.hub.email` without a real mail server |
| Recovery key | an Ed25519 key in `.pki/`; only the public half goes on the cluster | the hub requires one (ADR-0012); real pools use `public-pool recovery-key init` |
| Chart | `values.yaml`, `role: hub+site` | hub, agent, preflight Job |

Then walk through it in a browser. Use **Chrome inside WSL** (`google-chrome &`),
which resolves `*.localhost` to this machine. A Windows browser (or VS Code's
built-in one) gets "connection refused": k3s's load balancer forwards 443 with
firewall rules, IPv4 only, and WSL2's NAT mode only forwards Windows
`localhost` to ports a WSL process actually listens on. To use one anyway, run
`deploy/k3s-local/expose.sh`: a small relay listening on 443 (IPv4 and IPv6).
It needs a one-time sysctl to bind 443 without root; the script prints it. The certificate is from the dev CA:
either click through the warning (once for `pool.` and once for `dex.`), or
import `deploy/k3s-local/.pki/ca.crt` under Chrome Settings → Privacy and
security → Security → Manage certificates → Authorities.

This cluster runs `role: hub+site`, so by default it joins as **the hub's own
cluster** (ADR-0015): sign in as `operator@example.org`, find the request
marked "this hub's own cluster" under **Join requests waiting for you**, and
approve it. No invitation, no code.

To walk through the flow every other site uses, turn that off first:

```bash
helm upgrade rp charts/public-pool -n public-pool -f deploy/k3s-local/values.yaml --set engine.site.localJoin=false
```

Then you play two people (ADR-0014). Use a second browser profile, or an incognito
window, for the second one. Every password is `public-pool-dev`.

| User | Plays |
|---|---|
| `operator@example.org` | the pool operator |
| `researcher@example.org` | the site admin of `k3s-local` |
| `other@example.org` | someone who wasn't invited (turned away at sign-in) |

The agent is already running and has a key, so first give it a fresh start:

```bash
kubectl -n public-pool delete secret rp-public-pool-credential --ignore-not-found
kubectl -n public-pool rollout restart deploy/rp-public-pool-agent
```

1. **Site admin:** open <https://pool.k3s.localhost> and sign in as
   `researcher@example.org`. You're turned away: the hub only lets in people
   it invited (`engine.hub.signIn: invited`), and the page shows the email to
   give the operator.
2. **Operator:** in the other window, sign in as `operator@example.org`.
   Under **Invite someone directly**, invite `researcher@example.org` for site
   `k3s-local`. The invitation page has a message to send them; the hub sends
   no email.
3. **Site admin:** sign in again. The invitation lets you in, and it's under
   **My sites** with the values to install. This cluster already has them in
   `deploy/k3s-local/values.yaml`, so there's nothing to install.
4. Watch the agent:

   ```bash
   kubectl -n public-pool logs -f deploy/rp-public-pool-agent
   ```

   It runs preflight, then prints
   `to join the pool, sign in at https://pool.k3s.localhost/join and enter this code ... code=XXXX-XXXX`.
5. **Site admin:** click **Enter a code**, type the code, and check the
   cluster ID against
   `kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'`.
   Click **Yes, this is my cluster**. (Try the code as `other@example.org`
   first: they see the cluster but can't confirm it.)
6. **Operator:** the request is under **Join requests waiting for you**,
   "confirmed by `researcher@example.org`". **Review**, then **Approve**. Within
   ~10 s the agent logs `approved: this site is now part of the pool`. The
   site is `active` with the site admin as its contact, and it shows under the
   site admin's **My sites**.

### Launch a session

Once the site is approved, sign in as `operator@example.org` and click
**Launch** (or open <https://pool.k3s.localhost/app/>). Pick the desktop, the
web terminal, or code-server, and **Launch**. The first start pulls the image,
so give it a minute or two; the page refreshes until it's running. **Open**
takes you to the session under its own path on the sessions host
(`https://pool-sessions-k3s-local.k3s.localhost/s/<id>/`: the site's own sessions host, ADR-0018, ADR-0029), through the hub; **Stop** ends it. The session runs as the account
`deploy/k3s-local/identity-map.yaml` maps you to (uid 20001 for the operator).
Watch it with `kubectl get pods -A -l app.kubernetes.io/component=session`.

Also worth trying: let a code run out (10 minutes; the agent prints a new
one), revoke an unused invitation, reject a request (the agent prints a new
code for a new invitation), restart the agent after approval
(`kubectl -n public-pool rollout restart deploy/rp-public-pool-agent`:
it stays joined, no new code).

The same walkthrough, automated, from a fresh state each time:

```bash
python3 deploy/k3s-local/hub-e2e.py
```

| | Asserts |
|---|---|
| E1 | Anonymous visitors are sent to sign in |
| E2 | Someone who isn't an operator signs in, lands on My sites, and is refused operator pages |
| E3 | The operator signs in through Dex |
| E4 | The operator invites the site admin by email; it appears under their My sites with the install values, and nobody else sees it |
| E5 | The agent runs preflight and logs a code and where to enter it; the operator sees nothing yet |
| E6 | Someone without an invitation can look the code up but not confirm it |
| E7 | The site admin confirms it (the page shows this cluster's `kube-system` UID); the agent notices; the operator's request page says who confirmed it and shows preflight |
| E8 | The operator approves without a fingerprint; the agent records it; the site lists the site admin as contact |
| E9 | A restarted agent stays joined without a new code |
| E10 | A hosting request is asked for, seen by the operator, declined, and the site admin sees the decision |
| E11 | The internal listener isn't reachable on either host; the old activation-key endpoint is gone; the agent API refuses requests without a DPoP proof |
| E12 | With `localJoin` on (the default): the hub's own cluster asks without an invitation or code, is marked as such, and joins with one approval |
| E13 | With `freshLogin=1m`, a stale sign-in is renewed with at most one prompt and lands back on the form; the stale submission doesn't go through |
| E14 | The operator launches a web terminal, code-server and the desktop from the launch page; each runs at the site as the mapped account, opens on its own session host through the hub tunnel, refuses anyone else, and stops |

E1–E11 run with `engine.site.localJoin=false`; E12 turns it back on. It resets the hub's enrollment tables and the agent's Secrets first
(`--keep` to skip). `scenarios.sh` also runs against this `hub+site` install.

To start completely over: `helm -n public-pool uninstall rp`, then
`kubectl -n public-pool delete cluster.postgresql.cnpg.io --all` and
`kubectl -n public-pool delete secret rp-public-pool-credential`.

## Removing k3s

```bash
/usr/local/bin/k3s-uninstall.sh
```
