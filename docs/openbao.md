# OpenBao: where the signing keys live

Public Pool keeps every signing key in [OpenBao](https://openbao.org)
Transit ([ADR-0023](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0023-security-hardening.md)):

- **The hub's work-order key** signs every order the hub sends to a site.
- **Each site's agent key** signs every request the agent makes to the hub.

Both are Ed25519 keys created with `exportable=false`. OpenBao rotates them
on a schedule. The hub and the agent never hold a private key: they sign in
to OpenBao with their pod's ServiceAccount token and ask it to sign. Their
OpenBao policy allows only `sign` and reading public keys, with no export,
config or rotate. No private key sits in a Kubernetes Secret, a values file,
a log, or anyone's clipboard.

**OpenBao is never exposed.** There is no Ingress. The hub and the agent
reach it through a ClusterIP Service (bundled), or at the address of an
OpenBao you already run (external). The hub never talks to a site's OpenBao,
and a site never talks to the hub's.

OpenBao is required for every role: `hub`, `site` and `hub+site`.

## Bundled (default): one OpenBao per release

Create the unseal key once, then install:

```bash
kubectl -n public-pool create secret generic rp-openbao-unseal \
  --from-file=key=<(openssl rand 32)
```

```yaml
openbao:
  bundled:
    unsealKeySecret: rp-openbao-unseal
```

The chart runs a single-replica OpenBao StatefulSet in the system namespace:

- **Storage:** Raft on a volume of `openbao.bundled.storage.size`.
- **Unseal:** a `seal "static"` stanza reads the key from that Secret, so
  OpenBao unseals itself after a restart.
- **Network:** a NetworkPolicy lets only this release's hub and agent pods
  reach port 8200.

On first start, OpenBao's declarative self-initialization sets everything
up:

- Transit enabled at `openbao.transitMount`.
- Kubernetes auth enabled. OpenBao checks pod tokens with the TokenReview
  API, so its ServiceAccount gets `system:auth-delegator`. That is the only
  cluster-wide right in this mode.
- The keys (`openbao.hub.key` and/or `openbao.site.key`), created with
  `type=ed25519`, `exportable=false`, and
  `auto_rotate_period=openbao.keyRotationPeriod`.
- For each key, a policy allowing only `sign` on that key and `read` of its
  public keys.
- For each key, a role bound to the hub's or agent's ServiceAccount, in this
  namespace, for tokens with audience `openbao.tokenAudience`.

The root token used during setup is revoked and never returned, so nobody
ever holds one.

Know what bundled mode trades away:

- **The unseal key is in a Secret.** Anyone who can read that Secret *and*
  OpenBao's volume can decrypt OpenBao's storage, and with it the keys. That
  is still much narrower than a private key in a Secret the agent reads. For
  production, prefer an external OpenBao with an HSM or cloud KMS seal.
- **Setup runs once.** Changing `openbao.*` settings later doesn't
  reconfigure a running OpenBao. Change them in OpenBao, or start over with
  an empty volume, which makes new keys: a site would then have to rejoin.
- **No TLS.** The listener is plain HTTP inside the cluster, behind the
  NetworkPolicy. TLS for it is a TODO.

## External: an OpenBao (or Vault) you already run

```yaml
openbao:
  mode: external
  address: https://bao.example.edu
  caBundleRef: { name: bao-ca, key: ca.crt }   # if its certificate isn't publicly trusted
  authMount: jwt-mysite                         # default: jwt
  site: { key: public-pool-mysite, role: public-pool-mysite }   # or hub: {...}
```

Pods sign in with **JWT auth**. OpenBao checks the pod's projected
ServiceAccount token against the cluster's ServiceAccount issuer keys, so it
never needs to reach your kube-apiserver. Set it up once per cluster (use
`vault` instead of `bao` for Vault). Replace the names and the namespace with
yours; the ServiceAccount is `<release>-public-pool-agent` for a site, or
`<release>-public-pool-hub` for a hub.

```bash
# 1. The key: Ed25519, never exportable, rotated by OpenBao.
bao secrets enable -path=transit transit            # if not already
bao write transit/keys/public-pool-mysite type=ed25519 exportable=false auto_rotate_period=168h

# 2. A policy that can only sign with it and read its public keys.
bao policy write public-pool-mysite - <<'EOF'
path "transit/sign/public-pool-mysite" { capabilities = ["update"] }
path "transit/keys/public-pool-mysite" { capabilities = ["read"] }
EOF

# 3. JWT auth for this cluster's ServiceAccount tokens. If the cluster's
#    issuer is public (EKS, GKE, AKS), point at it; otherwise give its keys.
bao auth enable -path=jwt-mysite jwt
kubectl get --raw /.well-known/openid-configuration | jq -r .issuer   # the issuer
bao write auth/jwt-mysite/config oidc_discovery_url="<issuer>"          # public issuer
#   or: kubectl get --raw /openid/v1/jwks > jwks.json, convert each key to PEM, then
#   bao write auth/jwt-mysite/config jwt_validation_pubkeys=@key1.pem bound_issuer="<issuer>"

# 4. A role for the agent's ServiceAccount, with tokens for audience "openbao".
bao write auth/jwt-mysite/role/public-pool-mysite \
  role_type=jwt user_claim=sub bound_audiences=openbao \
  bound_subject=system:serviceaccount:public-pool:rp-public-pool-agent \
  token_policies=public-pool-mysite token_ttl=1h token_max_ttl=1h
```

`TODO(verify)`: JWKS-to-PEM conversion and `jwt_validation_pubkeys` against
the OpenBao version you run. Kubernetes auth (`authMount: kubernetes`) also
works when your OpenBao can already reach the cluster's TokenReview API.

Don't grant anyone `transit/keys/<key>/config` on these keys. With it,
someone could turn `exportable` on, and once on it can't be turned off.

## Rotation

- **Hub key:** OpenBao rotates it every `keyRotationPeriod` (default weekly).
  New orders are signed with the newest version. The hub publishes its newest
  2 versions, with endorsements along the newest 8, each by the one before
  (`getHubKeys`). A site trusts a new hub key only through that chain,
  starting from the keys it pinned when it joined, and then trusts only the
  published 2: older versions drop out (ADR-0027). An agent offline for more
  than 7 rotations can't follow the chain and must join again. An agent with
  nothing pinned trusts nothing.
- **Site key:** when OpenBao rotates it, the agent registers the new version
  with the hub (`rotateSiteKey`), proving it holds both the old and the new
  key. The hub accepts the old one for 10 more minutes.
- **Retiring old versions:** raise the key's `min_available_version`. The
  hub then stops publishing them, and sites drop them from their trust.

## If something goes wrong

- **Hub compromised:** revoke the hub's OpenBao role. The key can't be
  taken away from OpenBao, so this cuts off signing at once.
- **Site compromised:** remove the site in the console (its page →
  Maintenance → Remove, forced; ADR-0024) and revoke the agent's OpenBao
  role.
- **OpenBao lost:** the keys are gone. Sites must rejoin, and the hub's
  sites must re-pin a new hub key. Back up OpenBao (Raft snapshots) and its
  unseal key separately.
