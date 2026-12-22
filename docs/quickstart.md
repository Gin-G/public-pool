# Quickstart: one cluster, first session

> Status: rewritten on 2026-12-21 to match what the chart and hub do. Its
> values file renders in CI, but nobody has yet followed this page start to
> finish on a fresh cluster. To try Public Pool without DNS, certificates or an
> identity provider of your own, use the scripted
> [local k3s setup](../deploy/k3s-local/README.md), which does the same steps
> and is tested.

This installs a hub and a site on **one cluster** (`role: hub+site`), signs
you in, and launches a session. The aim is under a day from a new cluster,
most of it waiting for DNS or an identity provider.

To add another cluster to a pool that already exists, follow the
[site admin guide](site-admin-guide.md) instead.

Commands use the namespace `public-pool` and the release name `pp`, as the
example values do.

## 0. What you need

1. **A Kubernetes cluster** (1.31 or later) with cluster-admin access. One node is fine.
   Its network plugin must enforce NetworkPolicy, and its container runtime
   must be containerd 2.0+ or CRI-O 1.31+.
2. **A default StorageClass.** `kubectl get storageclass` marks one `(default)`.
3. **An ingress controller** that people and the cluster itself can reach over HTTPS.
4. **A domain** you can add DNS records to.
5. **An OIDC provider** where you can register a client: for example Keycloak,
   Authentik, Dex, Okta, Entra ID or Google.
6. `kubectl`, `helm` and `openssl` on your machine.
7. **A released version** of the chart: see the
   [releases page](https://github.com/Gin-G/public-pool/releases).
   It pins its images, which pull without a login. Until there is one, build
   the images and push them to a registry your cluster can pull from
   ([`deploy/k3s-local/hub-setup.sh`](../deploy/k3s-local/hub-setup.sh) step 1
   shows the commands), and install `charts/public-pool` from a checkout.

Below, `example.org` is your base domain and `homelab` your site's name.

## 1. Register the hub with your OIDC provider

Create a confidential client (authorization code flow) with this redirect URI:

```text
https://pool.example.org/auth/callback
```

The provider must release a **verified email**: people are added by it. Then
store the client's ID and secret:

```bash
kubectl create namespace public-pool
kubectl -n public-pool create secret generic hub-oidc \
  --from-literal=client-id=... --from-literal=client-secret=...
```

## 2. DNS and TLS

Point these names at your ingress controller:

| Name | For |
|---|---|
| `pool.example.org` | People: the console and launch pages |
| `pool-agents.example.org` | Site agents |
| `pool-sessions-homelab.example.org` | Sessions at the site `homelab` (one name per site) |

They must also resolve inside the cluster, since the site's agent connects to
the hub by name. Browser challenges (such as Cloudflare's Bot Fight Mode) must
be off for the agent host.

A certificate for `*.example.org` covers them all. If you have the files:

```bash
kubectl -n public-pool create secret tls pool-wildcard-tls --cert=tls.crt --key=tls.key
```

With cert-manager, set `platform.ingress.tls.certManager` instead
([chart values](chart-values.md)); a wildcard needs a DNS-01 issuer.

## 3. Database and keys

Install the CloudNativePG operator, which runs the hub's Postgres:

```bash
helm repo add cnpg https://cloudnative-pg.github.io/charts
helm install cnpg cnpg/cloudnative-pg -n cnpg-system --create-namespace --wait
```

(To use a Postgres you already run, set `engine.hub.database.mode: external`
and `existingSecret` to a Secret with its `uri`.)

Create the key that unseals the bundled OpenBao, which holds the hub's and the
site's signing keys ([openbao.md](openbao.md)). Losing it means losing them:

```bash
kubectl -n public-pool create secret generic pp-openbao-unseal --from-file=key=<(openssl rand 32)
```

Create the pool's **recovery key** on your own machine, and put only the
public half on the cluster. Keep the private half offline: sites pin this key
when they join. **(design)** Using it to revoke a compromised hub's keys isn't
built yet.

```bash
openssl genpkey -algorithm ed25519 -aes256 -out recovery.key    # asks for a passphrase
openssl pkey -in recovery.key -pubout -out recovery.pub
kubectl -n public-pool create configmap public-pool-recovery-key --from-file=recovery.pub
```

## 4. Values

```bash
cp charts/public-pool/examples/single-node.yaml my-values.yaml
```

Edit it:

- `global.baseDomain`, `engine.hub.publicURL` and `engine.site.hubURL`: your domain;
- `engine.site.name` and `global.clusterName`: your site's name;
- `publicPool.auth.issuer`: your OIDC provider's issuer URL;
- `platform.ingress.className` and, if your controller isn't k3s's Traefik,
  `platform.networkPolicy.components.ingressController`: the only pods let
  through to the hub;
- `images.*`: the `repository` and `tag` you pushed for `hub`, `agent`,
  `services` and `desktop`;
- `engine.site.capacity.flavors`: the sizes you want to offer.

Every key is in [chart-values.md](chart-values.md).

The example gives each person a uid of their own on your cluster
(`identityMapping.provider: allocate`). If people have accounts at your site
already, use `static` ([identity-mapping.md](identity-mapping.md)).

## 5. Install

```bash
helm install pp oci://ghcr.io/gin-g/public-pool --version <X.Y.Z> -n public-pool -f my-values.yaml
kubectl -n public-pool get pods -w
```

## 6. Become the operator and approve your site

1. Open `https://pool.example.org/` and sign in. A new hub has no operators,
   so it lets anyone sign in until it has one: do this straight away.
2. Copy your **subject** from the top of **My sites**, set
   `engine.hub.bootstrapOperators: ["<subject>"]` in your values, and run

   ```bash
   helm upgrade pp oci://ghcr.io/gin-g/public-pool --version <X.Y.Z> -n public-pool -f my-values.yaml
   ```

3. Reload the console. You are now an operator, and a join request marked
   **this hub's own cluster** is waiting. Open it and **Approve**. The hub's
   own cluster needs no invitation or code;
   every other site needs both.

## 7. First session

1. The site must be `Ready`: its page in the console lists any failing
   [preflight](preflight.md) check. No session runs until all pass.
2. Open **Launch**, pick **Terminal**, a size, and launch. The first start
   downloads the image.
3. **Open** it, look around, and **Stop** it.

## Next

- **Let people in:** Operator console → **People** → **Add someone**, with
  the sites they may use. Send them the [user guide](user-guide.md).
- **Add another cluster:** invite its admin from the operator console and send
  them the [site admin guide](site-admin-guide.md).
- **Choose what your site hosts:** [session templates](site-admin-guide.md#session-templates).

## If something goes wrong

| Symptom | Look at |
|---|---|
| `helm install` refuses | The message names the value that's missing |
| Hub pod doesn't start | `kubectl -n public-pool logs deploy/pp-public-pool-hub`: usually the database, or an issuer it can't reach |
| Sign-in fails | The redirect URI, and that `issuer` matches the provider's exactly |
| No join request appears | `kubectl -n public-pool logs deploy/pp-public-pool-agent`: preflight, or the agent can't reach `pool-agents.example.org` from inside the cluster |
| Site isn't `Ready` | Its page in the console names the check; often the network plugin doesn't enforce NetworkPolicy |
| Session page doesn't load | DNS and certificate for `pool-sessions-<site>` |
