# Quickstart: Day-1 cluster → first session

> Status: **Phase 0 draft.** Commands below describe the *intended* flow. They
> don't work yet. Phase 1 makes this page true, and the CI end-to-end test
> follows **only** this page, timed.

**Goal:** an admin with a Day-1 Kubernetes cluster has a researcher in a
session next to that site's data **in under one day**.

This page covers the homelab PoC shape: **one cluster, `role: hub+site`**. To
join an existing pool as a site only, follow the same steps but skip 2 and 5,
and get an invitation under **My sites** in the pool's hub console instead
(see `docs/site-admin-guide.md`).

> **No Kubernetes yet?** The planned quick-join path (ADR-0013) installs k3s,
> walks you through datasets, identity, and sharing limits in a local web
> wizard, and gets you to the join code with one command. It generates the same
> values file this page builds by hand.

Binaries: `public-pool-agent` (site agent; `run`, `join`, `preflight`
subcommands) and `public-pool` (operator/admin CLI). See ADR-0001.

## Time budget

| Step | What | Budget | Wall-clock note |
|---|---|---|---|
| 0 | Check prerequisites | 15 min | |
| 1 | Register an OIDC client with CILogon | 15 min of work | **Start first.** Approval turnaround is outside your control. TODO(verify): typical CILogon client approval time. |
| 2 | Choose how sessions are reached (ingress or tunnel) and DNS/TLS | 30 min | |
| 3 | Prepare one dataset and an identity map | 45 min | Most real-world time goes here (see `docs/identity-mapping.md`). |
| 4 | Create the offline recovery key and OpenBao's unseal key; write a values file from an example profile | 35 min | |
| 5 | Run preflight | 15 min | Fix-and-rerun loop. Budget includes one retry. |
| 6 | `helm install` | 15 min | |
| 7 | Invite yourself, confirm the site's join code, and approve | 15 min | |
| 8 | Log in, find the dataset, launch a terminal and code-server | 15 min | |
| | **Total hands-on** | **~3 h 20 min** | Leaves most of a day for CILogon approval and debugging. |

The Phase 1 CI test records the time for each step and fails if the total
exceeds the budget (CI excludes step 1 and uses a test OIDC provider; see
"CI variant" below).

## 0. Prerequisites (15 min)

You need **only** these:

1. **A conformant Kubernetes cluster** you can `kubectl` into with
   cluster-admin. One node is fine. TODO: minimum Kubernetes version, set in
   ADR-0010.
2. **A default StorageClass** that dynamically provisions (for the hub DB, if
   bundled, and session scratch).
3. **A way to serve HTTPS**: an ingress controller or Gateway API
   implementation with a TLS certificate (cert-manager or an existing secret),
   **or** none of that, by using the hub-proxied tunnel (only possible for a
   site that joins a hub elsewhere; in `hub+site` mode the hub itself still
   needs one HTTPS endpoint for the portal).
4. **Outbound internet access** from the cluster to the hub URL and to your
   image registry/mirror.
5. **At least one dataset** to expose: an NFS export, a CephFS path, an S3
   bucket, or (homelab only) a directory on the node.

No cert-manager, ingress controller, policy engine, or Postgres operator is
assumed. If your cluster is brand new and you want them, use
`values-fresh.yaml` to install bundled ones (all off by default).

Check:

```bash
kubectl version
kubectl get storageclass          # one is marked (default)
kubectl get ingressclass          # or: kubectl get gatewayclass
helm version                      # TODO: minimum Helm version
```

## 1. Register an OIDC client with CILogon (15 min hands-on)

Register a client for the portal with redirect URI
`https://<hub-host>/auth/callback` and the scopes public-pool needs (TODO,
ADR: minimal scope set). Store the client ID and secret:

```bash
kubectl create namespace public-pool
kubectl -n public-pool create secret generic hub-oidc \
  --from-literal=client-id=... --from-literal=client-secret=...
```

TODO(verify): CILogon's registration process, whether ACCESS can be preset or
restricted as the IdP, and whether non-public (LAN-only) redirect URIs are
accepted. The hub only needs to be reachable **from the browser** for the OIDC
redirect flow, not from CILogon, but registration policy may still require a
public host name.

## 2. Session reachability, DNS, and TLS (30 min)

Pick one `platform.ingress.mode`:

| Mode | Use when | Needs |
|---|---|---|
| `ingress` | You have an ingress controller | Ingress class; wildcard DNS `*.sessions.<baseDomain>` → ingress; wildcard TLS (cert-manager DNS-01 or an existing secret) |
| `gatewayAPI` | You use Gateway API | Same, via a Gateway listener |
| `hubTunnel` | Site has no inbound access (NAT, Codespaces) | Nothing inbound at the site; the hub needs wildcard DNS/TLS for session hosts instead |

Sessions get **one host name per session** (security requirement, threat model
T-4), which is why wildcard DNS/TLS is needed somewhere: at the site in direct
mode, or at the hub in tunnel mode. *(ADR-0003)*

The hub also needs two names: `pool.<baseDomain>` for people (portal and API)
and `pool-agents.<baseDomain>` for site agents. They are kept apart so agent
and user traffic get separate rules and limits. Hub-internal operations have no
public name at all. *(ADR-0012)*

Homelab: a wildcard record on your LAN DNS and a cert-manager DNS-01 issuer, or
a self-signed wildcard certificate you trust in your browser.

## 3. Prepare one dataset and an identity map (45 min)

### 3a. Dataset

Add a catalog entry to your values (full schema in `docs/datasets.md`):

```yaml
publicPool:
  datasets:
    - id: sample-era5-subset
      title: "ERA5 subset (sample)"
      description: "Small sample for testing"
      size: "20Gi"
      access: { rule: public }
      mount:
        type: hostPath              # homelab only; nfs | cephfs | s3 | pvc | hostPath
        hostPath: { path: /srv/data/era5-sample }
        readOnly: true
      sentinel: README.txt          # preflight stats this file to check ownership/readability
```

### 3b. Identity map

Write a static identity map for yourself (and any test users) and load it:

```bash
kubectl -n public-pool create configmap identity-map --from-file=map.yaml=identity-map.yaml
```

Start from `examples/identity-map.yaml`. You need your CILogon `sub`. TODO:
the portal will show it on a "who am I" page after first login; until you have
it, you can add it after step 8 and retry. Read `docs/identity-mapping.md` §8
before using real NFS data.

## 4. Recovery key and values file (35 min)

Create the pool's **offline recovery key** on your own machine, not on the
cluster. It is only used if the hub is ever compromised, to revoke its signing
keys at every site ([credentials.md](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/credentials.md) C5). Keep the
private half somewhere safe and offline (at minimum an encrypted file with a
passphrase; a hardware token is better).

```bash
public-pool recovery-key init --out ~/public-pool-recovery   # prompts for a passphrase
kubectl -n public-pool create configmap public-pool-recovery-key \
  --from-file=recovery.pub=$HOME/public-pool-recovery/recovery.pub   # public half only
```

Create the unseal key for the bundled OpenBao, which holds the hub's and the
site's signing keys and never lets them out ([openbao.md](openbao.md)):

```bash
kubectl -n public-pool create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32)
```

Then the values file:

```bash
cp charts/public-pool/examples/single-node.yaml my-values.yaml
$EDITOR my-values.yaml   # baseDomain, hub publicURL, bootstrapOperators, OIDC secret, ingress, dataset, identity map
```

Every key is documented in `docs/chart-values.md`.

## 5. Preflight (15 min)

Run the same checks the agent runs at startup, **before** installing:

```bash
job=$(helm template rp charts/public-pool -f my-values.yaml --show-only templates/site/preflight-job.yaml \
  | kubectl apply -f - -o name | grep '^job')
kubectl -n public-pool logs -f "$job"   # <release>-public-pool-preflight-<hash>
```

(Or run `public-pool-agent preflight --values my-values.yaml` with a
kubeconfig.) It checks: Kubernetes version, StorageClasses exist **and
provision**, ingress class/Gateway, the cert-manager issuer (if used), that
NetworkPolicy is **enforced**, that the hub is reachable, that DNS resolves,
that **each dataset mounts in a test pod** with correct ownership, and that the
identity map loads. See `docs/preflight.md`.

Anything that fails is reported. A failing dataset or interface won't be
advertised even if you install anyway.

## 6. Install (15 min)

```bash
helm install rp charts/public-pool -n public-pool -f my-values.yaml
kubectl -n public-pool get pods -w
```

## 7. Enroll the site to its own hub (15 min)

Even in `hub+site` mode the site goes through the normal enrollment flow, so the
PoC exercises the same path as every other site.

Everything happens in the hub console at `https://<hub-host>/`, signed in
([ADR-0014](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0014-site-admin-sign-in.md)). Here you are both the pool
operator and the site admin.

1. **Invite.** As operator, invite your own account (email or OIDC subject)
   for site `homelab`. The invitation appears under **My sites** with the
   values to install (`engine.site.name`, `engine.site.hubURL`,
   `engine.site.hubTrust.recoveryKeyFingerprint`); nothing secret is copied
   out of the hub.
2. **Get the join code.** After preflight the agent prints a short code:

   ```bash
   kubectl -n public-pool logs deploy/rp-public-pool-agent | grep code
   # ... msg="to join the pool, sign in at https://<hub-host>/join and enter this code; ..." code=WDJB-MJHT site=homelab
   ```

   A code lasts 10 minutes; the agent prints a new one when it expires.
3. **Confirm.** Open `https://<hub-host>/join`, enter the code, check the
   cluster's details (its `kube-system` namespace UID:
   `kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'`), and
   confirm. Only now does a join request exist.
4. **Approve.** As operator, open the join request in the console and approve
   it. It shows who confirmed it; there is no fingerprint to compare.

The operator CLI (`public-pool invite create --site homelab --for EMAIL`,
`public-pool site approve homelab`) is planned, not built.

After approval the agent renews its own credentials automatically (15-minute
access tokens, key rotated weekly). There is nothing to rotate by hand.

There is **no auto-enrollment**, in any mode, including `hub+site` and CI. A
join request exists only when an invited person signs in and confirms the
cluster's code, and it stays pending until an operator approves it. CI drives
the same steps with Dex users.

## 8. First session (15 min)

1. Open `https://<hub-host>/`, log in with CILogon (ACCESS IdP).
2. Search "ERA5"; the dataset shows site **homelab**, status green.
3. Launch **Terminal**, then **code-server**.
4. In the session: `id` shows your mapped UID/GIDs with names; `ls -l /data/sample-era5-subset` shows real owners (not `nobody`).
5. Stop the session from "My sessions" (or let it idle out: 2h with nothing sent from the browser, by default; ADR-0033).

Record the step timings in `docs/pilot-log.md`. The hub also records install →
first session automatically.

## CI variant (Phase 1)

`deploy/kind/` runs this page on fresh kind clusters (one hub, two sites) with:
a test OIDC provider in place of CILogon (`publicPool.auth.provider: oidc`;
TODO: confirm acceptable), `hostPath` sample datasets, and the `ingress` mode on
the hub plus `hubTunnel` on one site. Each step is timed and the job fails over
budget.

## If something goes wrong

| Symptom | Look at |
|---|---|
| Dataset not listed | `kubectl -n public-pool get siteoffer -o yaml` → preflight conditions |
| Files owned by `nobody` | `docs/identity-mapping.md` §8 F2 |
| Launch rejected: `unmapped` | Your `sub` isn't in the identity map |
| Session URL doesn't load | DNS/TLS for session hosts; ingress mode |
