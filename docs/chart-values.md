# Chart values reference

> Status: **Phase 0 draft.** This documents every key in
> [`charts/public-pool/values.yaml`](../charts/public-pool/values.yaml).
> `values.schema.json` enforces types and the cross-key rules listed in
> "Required keys per role". Once the chart builds, this page should be
> generated from the `# --` comments (helm-docs). Until then, keep it in sync
> by hand.

## Principles

- **Brownfield-safe.** The chart writes only into `namespaces.system` and the
  session namespaces it creates. Cluster-scoped objects are limited to the
  following (see [ADR-0010](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0010-chart-structure-and-crds.md) and
  [threat model T-12](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/threat-model.md)):
  - the 5 CRDs
  - the agent ClusterRole and its binding
  - the session ClusterRole (never bound cluster-wide)
  - one ValidatingAdmissionPolicy and binding that fence the agent to session namespaces, and to session-shaped objects inside them (ADR-0028 §2)
  Bundled dependencies are off unless `dependencies.*.install: true`.
- **No detection at install.** The chart never uses Helm `lookup`, so
  `helm template` (Argo CD) and `helm install` render the same output. Runtime
  [preflight](preflight.md) verifies what the values claim.
- **Secrets by reference only.** Every secret is an `existingSecret`/`*Ref`.
- **Pinned images.** An empty `tag` means `Chart.appVersion`. `digest` wins
  over `tag`, and `latest` is rejected by the schema.

## `role` and `hub+site`

| Key | Type | Default | Description |
|---|---|---|---|
| `role` | enum `hub` \| `site` \| `hub+site` | `site` | Which components to install. |
| `nameOverride` / `fullnameOverride` | string | `""` | Override the chart name / resource name prefix. |
| `crds.install` | bool | `true` | Install and upgrade the CRDs with this release (kept on uninstall). Set `false` to manage them separately ([ADR-0010](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0010-chart-structure-and-crds.md)). |

- `hub` installs the hub (Go engine API, Python services, portal, tunnel
  endpoint), with no agent.
- `site` installs the agent and its controllers, with no hub.
- `hub+site` installs both in one release. The agent still goes through normal
  enrollment: the operator issues an invitation for this cluster and approves
  the request explicitly. There is no shortcut and no auto-enrollment.
  `engine.site.hubURL` may be the in-cluster Service URL of the hub's agent listener.

### Required keys per role

| Key | `hub` | `site` | `hub+site` |
|---|---|---|---|
| `global.baseDomain` | required | required unless `platform.ingress.mode=hubTunnel` | required |
| `engine.hub.publicURL` | required | — | required |
| `engine.hub.signing.recoveryPublicKeyRef.name` | required | — | required |
| `engine.hub.bootstrapOperators` | optional (start with `[]`) | — | optional (start with `[]`) |
| `engine.hub.database.existingSecret` | required if `database.mode=external` | — | same as hub |
| `publicPool.auth.existingSecret` | required | — | required |
| `publicPool.auth.issuer` | required if `auth.provider=oidc` | — | same as hub |
| `engine.site.hubURL` | — | required | required |
| `engine.site.name` or `global.clusterName` | — | one required | one required |
| `publicPool.identityMapping.static.ref.name` | — | required if `provider=static` (the default) | required if `provider=static` (the default) |
| TLS: `platform.ingress.tls.certManager.issuerRef.name` or `tls.existingSecret` | required | required for direct modes | required |

## `global`

| Key | Type | Default | Description |
|---|---|---|---|
| `global.clusterName` | string | `""` | Name of this cluster. Used in labels and as the default site name. |
| `global.baseDomain` | string | `""` | Base DNS domain for host templates, e.g. `pool.example.org`. |
| `global.imageRegistry` | string | `""` | Registry prefix rewritten onto every image the chart deploys (e.g. a Harbor mirror). Empty means the original registry. |
| `global.imagePullSecrets` | list of string | `[]` | Names of existing pull Secrets, added to every pod the chart deploys, including session pods. **(design)** The agent doesn't add them to session pods yet. |
| `global.commonLabels` | map | `{}` | Labels added to every object. |
| `global.commonAnnotations` | map | `{}` | Annotations added to every object. |

## `namespaces`

| Key | Type | Default | Description |
|---|---|---|---|
| `namespaces.system` | string | `""` | Namespace for hub and agent components. Empty means the release namespace. |
| `namespaces.sessionPrefix` | string | `"rp-s-"` | Prefix for per-user/per-project session namespaces the agent creates: at least 3 characters, ending in `-`. The chart never touches namespaces outside the system namespace and this prefix, and the agent's admission fence lets it touch only the prefixed namespaces it labelled as its own (`public-pool.io/sessions=true`, or preflight's `public-pool.io/component=preflight`). |
| `namespaces.sessionLabels` | map | `{}` | **(design: not read yet)** Labels added to session namespaces, e.g. so site policy (Kyverno, Capsule) can select them. |

## `images`

Each entry has `repository` (string), `tag` (string, empty means
`Chart.appVersion`), `digest` (string, wins over `tag` when set), and
`pullPolicy` (`IfNotPresent` by default).

| Key | Default repository | Used by |
|---|---|---|
| `images.hub` | `ghcr.io/gin-g/public-pool-hub` | Hub engine API (Go): enrollment, registry, placement, work orders, tunnel. Roles `hub`, `hub+site`. |
| `images.services` | `ghcr.io/gin-g/public-pool-services` | Hub product services (Python/FastAPI): auth, datasets, sessions, environments. Roles `hub`, `hub+site`. |
| `images.portal` | `ghcr.io/gin-g/public-pool-portal` | Portal web UI. Roles `hub`, `hub+site`. |
| `images.agent` | `ghcr.io/gin-g/public-pool-agent` | Site agent and controllers (Go). Also runs preflight test pods (`public-pool-agent preflight`). Roles `site`, `hub+site`. |
| `images.desktop` | `ghcr.io/gin-g/public-pool-desktop` | The Public Pool desktop (Debian, XFCE, Firefox, noVNC; ADR-0034): what a `desktop` template with no `image` runs. Released charts pin it by digest. Roles `site`, `hub+site`. |
| `images.authProxy` | `ghcr.io/gin-g/public-pool-auth-proxy` | Auth proxy sidecar in every session pod (not built yet). Roles `site`, `hub+site`. |
| `images.openbao` | `quay.io/openbao/openbao:2.7.3` pinned by digest | OpenBao, for `openbao.mode: bundled`. |

## `openbao` (every role; ADR-0023)

Where the hub's work-order signing key and the site's agent key live. See
[openbao.md](openbao.md).

| Key | Type | Default | Description |
|---|---|---|---|
| `openbao.mode` | enum `bundled` \| `external` | `bundled` | `bundled`: run OpenBao in the system namespace (ClusterIP, NetworkPolicy, set up on first start). `external`: an OpenBao or Vault you run. |
| `openbao.address` | URL | `""` | External: its address. https, or http only for an in-cluster Service (`<service>.<namespace>.svc[.cluster.local]`; look-alikes such as `x.svc.example.org` are refused, ADR-0027). |
| `openbao.caBundleRef` | `{name, key}` | `{"", ca.crt}` | ConfigMap with the CA for OpenBao's certificate. |
| `openbao.namespace` | string | `""` | OpenBao namespace (`X-Vault-Namespace`). |
| `openbao.transitMount` | string | `transit` | Transit secrets engine path. |
| `openbao.authMount` | string | `""` | Auth method path. Empty: `kubernetes` (bundled) or `jwt` (external). |
| `openbao.tokenAudience` | string | `openbao` | Audience of the projected ServiceAccount token pods present. |
| `openbao.hub` | `{key, role}` | `public-pool-hub` | The hub's Transit key and auth role. |
| `openbao.site` | `{key, role}` | `public-pool-site` | The agent's Transit key and auth role. |
| `openbao.keyRotationPeriod` | duration | `168h` | Bundled: Transit `auto_rotate_period` for both keys, set when OpenBao first initializes (an existing install: `bao write transit/keys/<key>/config auto_rotate_period=168h`). Sites trust the hub's newest 2 versions; an agent offline for more than 7 rotations must join again (ADR-0027). |
| `openbao.bundled.unsealKeySecret` | string | `""` | **Required** when bundled: a Secret with key `key` holding 32 random bytes (static unseal key). |
| `openbao.bundled.storage` | `{size, storageClass}` | `1Gi`, default class | OpenBao's Raft volume. |
| `openbao.bundled.resources` | map | `{}` | OpenBao container resources. |

## `engine.hub` (roles `hub`, `hub+site`)

| Key | Type | Default | Description |
|---|---|---|---|
| `engine.hub.publicURL` | URL | `""` | Public HTTPS URL of the hub (portal + API). Also the OIDC redirect base. |
| `engine.hub.replicas` | int | `1` | Hub API replicas. |
| `engine.hub.database.mode` | enum `external` \| `bundled` | `external` | `external`: bring your own Postgres. `bundled`: a CloudNativePG `Cluster`, which needs the operator: already present, or `dependencies.postgres.install=true` (then the very first install needs a second `helm upgrade`, because Helm checks the `Cluster` kind before the operator's CRDs exist). [ADR-0011](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0011-hub-database.md). |
| `engine.hub.database.existingSecret` | string | `""` | Secret with a Postgres connection URI under key `uri` (mode `external`). |
| `engine.hub.database.bundled.imageName` | image | `ghcr.io/cloudnative-pg/postgresql:18.6@sha256:…` | Postgres image for the CloudNativePG `Cluster`. Pinned by digest. |
| `engine.hub.database.bundled.instances` | int | `1` | Postgres instances (CNPG replicas). |
| `engine.hub.database.bundled.storageClass` | string | `""` | StorageClass for the bundled DB. Empty means `platform.storage.classes.default`. |
| `engine.hub.database.bundled.size` | quantity | `10Gi` | Bundled DB volume size. |
| `engine.hub.signing.recoveryPublicKeyRef.name` / `.key` | string | `""` / `recovery.pub` | ConfigMap with the **public** half of the offline recovery key. Required for hub roles. The private half never goes on a cluster ([credentials.md](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/credentials.md) C5). |
| `engine.hub.freshLogin` | duration | `15m` | How recent a sign-in must be for operator actions and for confirming a cluster. When it's older, the hub sends the person through the identity provider with `max_age` (usually no prompt if they recently signed in there), checks `auth_time`, and forces a login only if the provider didn't re-authenticate or doesn't report when. 1m to 8h. |
| `engine.hub.displayName` | string | `Public Pool` | The pool's name in the console header and in invitation emails, e.g. `Example Public Pool`. |
| `engine.hub.email.enabled` | bool | `false` | Email invitations over SMTP. Off: the operator sends the message shown on the invitation's page. |
| `engine.hub.email.from` | string | `""` | Sender, e.g. `Example Public Pool <public-pool@example.org>`. Required when enabled. |
| `engine.hub.email.smtp.host` / `.port` | string / int | `""` / `587` | SMTP server. |
| `engine.hub.email.smtp.tls` | enum `starttls` \| `tls` \| `none` | `starttls` | `starttls` is required, not opportunistic; `tls` for port 465; `none` only for an in-cluster development mail catcher (`<service>.<namespace>.svc`), and refused with a login (ADR-0027). |
| `engine.hub.email.existingSecret` | string | `""` | Secret with the SMTP login (keys `username`, `password`). Empty: no authentication. |
| `engine.hub.signIn` | enum `invited` \| `open` | `invited` | Who may sign in to the hub console. `invited`: operators, people with an open invitation (by subject, or by an email the identity provider verified), and site contacts; anyone else is turned away. `open`: anyone the identity provider authenticates. Everyone may sign in while the hub has no operators. See [site-enrollment.md](site-enrollment.md#sign-in). |
| `engine.hub.enrollment.invitationTTL` | duration | `72h` | Default lifetime of an invitation: how long the invited person has to install and confirm their cluster's code. Can be overridden per invitation; hard max `168h`. There is intentionally **no** auto-approve key (ADR-0014). |
| `engine.hub.tunnel.enabled` | bool | `true` | Accept agent tunnels and route session traffic for `hubTunnel`-mode sites. Tunnel support is core ([ADR-0003](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0003-session-ingress.md)). Disable only if no site will ever use `hubTunnel`. |
| `engine.hub.sessionTimeouts.idle` | duration | `2h` | The pool's default idle timeout until its operators set their own in the console (ADR-0033): a session stops after this long with nothing sent from the browser. `90m`, `2h`, `7d`; `0` for none. Each site inherits it unless its admins set their own. |
| `engine.hub.sessionTimeouts.maxLifetime` | duration | `7d` | The pool's default longest run (wall time) until its operators set their own (ADR-0033). |
| `engine.hub.tunnel.sessionHost` | template string | `"pool-sessions-{site}.{{ .Values.global.baseDomain }}"` | Where tunneled sessions are served, each under `/s/<id>/` (ADR-0018). With `{site}` in the first label, each site has its own host (ADR-0029), so a session at one site can't reach the same person's sessions at another; add one DNS record per site when you approve it, or let the hub publish them through ExternalDNS (`platform.dns.externalDNS.sessionRecords`; no wildcard DNS either way), and a `*.<domain>` certificate covers them all. A plain host puts every site's sessions in one origin. Never the hub's own host, nor matching it. |
| `engine.hub.tunnel.sessionSites` | list of site names | `[]` | With `{site}` in `sessionHost`: the sites the Ingress routes. Empty: one `*.<domain>` Ingress rule routes any site (the hub answers only for its active sites' hosts), so a new site needs only its DNS record. List them on a cluster whose base domain other apps share. |
| `engine.hub.caBundleRef.name` / `.key` | string | `""` / `ca.crt` | ConfigMap with extra CAs the hub trusts for outbound TLS, e.g. a private CA in front of the identity provider. |
| `engine.hub.bootstrapOperators` | list of OIDC `sub` | `[]` | Granted `pool-operator` when the hub starts with no operators. May start empty: sign in, copy your subject from the top of My sites, set it, and `helm upgrade`. Ignored once any operator exists; later grants and revocations are audited operator actions. There is no implicit admin. |
| `engine.hub.siteLostAfter` | duration | `10m` | After this long without contact, a site is marked `Lost`: hidden from placement, and its sessions marked lost. See [site-enrollment.md](site-enrollment.md#vanished-sites). |
| `engine.hub.resources` | ResourceRequirements | `{}` | Hub container resources. |

## `engine.site` (roles `site`, `hub+site`)

| Key | Type | Default | Description |
|---|---|---|---|
| `engine.site.organization` | string | `""` | **(design: not read yet)** Organization running the site. Shown to users and counted in pilot metrics. |
| `engine.site.contactURL` | URL or `mailto:` | `""` | **(design: not read yet)** Shown to users rejected as `unmapped` ([identity-mapping.md F1](identity-mapping.md#8-failure-modes)). |
| `engine.site.name` | DNS label | `""` | Site name in the pool. Must match the name the invitation was issued for. Empty means `global.clusterName`. |
| `engine.site.hubURL` | URL | `""` | Hub **agent-listener** URL the agent connects **out** to (e.g. `https://pool-agents.example.org`). Shown with the invitation under My sites in the hub console. |
| `engine.site.localJoin` | bool | `true` | `role: hub+site` only: the hub's own cluster joins with one operator approval, no invitation or code ([ADR-0015](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0015-hub-local-site.md)). `false`: it joins like any other site. |
| `engine.site.credentialSecret` | string | `""` | Secret where the agent stores its private key and enrollment state. Empty means `<release>-public-pool-credential`. The agent creates it; the admission fence lets it create no other Secret. Never shared. |
| `engine.site.hubCABundleRef.name` / `.key` | string | `""` | ConfigMap with a PEM CA bundle, if the hub uses a private CA. |
| `engine.site.keyRotationPeriod` | duration | `168h` | **(design: not read yet)** Automatic rotation of the agent's private key. Hard max 30d. |
| `engine.site.trust.oidc.issuers` | list of https URL | `[]` | Identity providers whose sign-ins this site accepts in launch orders (ADR-0023). **Required** for role `site`; `hub+site` defaults to the hub's issuer. Shown with your invitation. |
| `engine.site.trust.oidc.audiences` | list | `[]` | The hub's OIDC client ID(s); a launch's ID token must name one. **Required** for role `site`; `hub+site` uses the hub's own. |
| `engine.site.trust.oidc.maxLoginAge` | duration | `""` | A launch needs a sign-in (`auth_time`) at most this old. Empty: 9h, just over the hub console's 8h sign-in, so a compromised hub can't replay an older sign-in (ADR-0027). |
| `engine.site.hubTrust.recoveryKeyFingerprint` | string | `""` | Pin for the hub's recovery key, shown with the invitation under My sites. Empty means the one the hub reports when the agent first asks for a code, stored with the site credential. |
| `engine.site.hubTrust.distrust` | bool | `false` | (design) Break-glass: reject every work order from the hub. Running sessions continue. |
| `engine.site.capacity.maxSessions` | int | `0` | **(design: not read yet)** Concurrent session cap for the site. `0` means no site-wide cap beyond quotas. |
| `engine.site.capacity.maxSessionsPerUser` | int | `2` | Concurrent sessions per pool user at this site. |
| `engine.site.capacity.flavors[]` | list | one flavor `small` | Session sizes offered. Only listed flavors can be requested. |
| `engine.site.capacity.limits` | object | 8 CPU, 32Gi memory, 50Gi disk, no GPUs | Caps on every size this site runs, including sizes its admins set in the hub (ADR-0021): `maxCPU`, `maxMemory`, `maxEphemeralStorage`, `maxGPUs`, `gpuResources` (e.g. `[nvidia.com/gpu]`), `nodeSelectorKeys` (e.g. `[nvidia.com/gpu.product]`). The agent refuses any size over them. |
| `engine.site.capacity.reportNodes` | bool | `true` | Report the nodes' allocatable CPU, memory and GPUs to the hub, shown on the site's page (ADR-0022). Grants the agent read-only access to Nodes; `false` leaves it out. |
| `…flavors[].name` | string | `small` | Flavor name shown in the portal. |
| `…flavors[].cpu` | quantity | `"2"` | CPU request = limit. |
| `…flavors[].memory` | quantity | `4Gi` | Memory request = limit. |
| `…flavors[].ephemeralStorage` | quantity | `10Gi` | Ephemeral storage limit. |
| `…flavors[].gpu.count` | int | `0` | GPUs per session. |
| `…flavors[].gpu.resourceName` | string | `nvidia.com/gpu` | Extended resource name for GPUs. |
| `engine.site.policy.allowUsers` | list of pool `sub` | `[]` | If non-empty, only these users may launch here. The agent refuses anyone else (`UserNotAllowed`), whatever the hub decided (ADR-0026). |
| `engine.site.policy.denyUsers` | list of pool `sub` | `[]` | Always refused (`UserNotAllowed`); checked before `allowUsers`. Stop orders are never refused. |
| `engine.site.policy.drain` | bool | `false` | **(design, ADR-0024)** Not read by the agent yet. Use a maintenance window (cordon or drain) in the hub console. |
| `engine.site.policy.requiredClaimValues` | map of claim → list of string | `{}` | Entitlements the identity provider must assert: for each claim, the launch's verified ID token carries one of these values (a string, or in a list), e.g. `{ isMemberOf: [CO:COU:pool-users] }`; else `NotEntitled`. The agent verifies the token itself, so even a compromised hub can't let anyone else launch here (ADR-0030). Every listed claim must match. |
| `engine.site.policy.requiredClaims` | list of string | `[]` | Claims a launch's ID token must carry, non-empty (else `MissingClaim`). The agent reads them from the token it verified itself, never from the hub's payload, and passes them to the identity provider. Keep it minimal ([identity-mapping.md](identity-mapping.md) Q3). |
| `engine.site.resources` | ResourceRequirements | `{}` | Agent container resources. |

## `platform`

### `platform.storage`

| Key | Type | Default | Description |
|---|---|---|---|
| `platform.storage.classes.default` | string | `""` | RWO StorageClass (bundled hub DB, `pvc` session scratch). Empty means the cluster default. Preflight `PF-STORAGE-PROVISION` checks that it provisions. |
| `platform.storage.classes.rwx` | string | `""` | RWX StorageClass, if a feature needs one. Empty means not used. |
| `platform.storage.sessionScratch.type` | enum `emptyDir` \| `pvc` | `emptyDir` | **(design: not read yet)** Per-session scratch space. |
| `platform.storage.sessionScratch.size` | quantity | `10Gi` | **(design: not read yet)** Scratch size limit. |

### `platform.ingress`

| Key | Type | Default | Description |
|---|---|---|---|
| `platform.ingress.mode` | enum `ingress` \| `gatewayAPI` \| `hubTunnel` | `ingress` | How browsers reach the hub and sessions. `hubTunnel` applies to sessions only: the site needs no inbound access. The hub itself always needs one HTTPS endpoint. [ADR-0003](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0003-session-ingress.md). |
| `platform.ingress.className` | string | `""` | IngressClass (mode `ingress`). |
| `platform.ingress.annotations` | map | `{}` | Annotations on every Ingress/HTTPRoute the chart creates. |
| `platform.ingress.hubHost` | template string | `"pool.{{ .Values.global.baseDomain }}"` | Hub host for people: portal and product API (`public` listener). |
| `platform.ingress.agentHost` | template string | `"pool-agents.{{ .Values.global.baseDomain }}"` | Hub host for site agents: enrollment, tokens, work orders, tunnel (`agent` listener). The `internal` listener is never exposed and has no value. |
| `platform.ingress.sessionHostTemplate` | template string | `"{{ .session }}.sessions.{{ .Values.global.baseDomain }}"` | Direct-mode session host, one per session (security requirement, [threat model T-4](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/threat-model.md)). Needs wildcard DNS and TLS. **(design)** Rejected by the chart today (direct mode isn't built). |
| `platform.ingress.gatewayAPI.parentRefs` | list | `[]` | Gateway `parentRefs` for HTTPRoutes (mode `gatewayAPI`). |
| `platform.ingress.tls.certManager.enabled` | bool | `false` | Request certificates from cert-manager (its ingress-shim: the issuer annotation on the hub's Ingress; Secrets `<hub>-tls` and `<hub>-sessions-tls`), unless `existingSecret` is set. A hub needs this or `existingSecret`: it is served over HTTPS only (ADR-0027). |
| `platform.ingress.tls.certManager.issuerRef.kind` | string | `ClusterIssuer` | Issuer kind. |
| `platform.ingress.tls.certManager.issuerRef.name` | string | `""` | Issuer name; required with `certManager.enabled`. **(design)** Preflight `PF-CERT-ISSUER`. |
| `platform.ingress.tls.certManager.annotations` | map | `{}` | Extra cert-manager annotations. |
| `platform.ingress.tls.certManager.createSelfSignedIssuer` | bool | `false` | **(design: not rendered yet)** Create a self-signed ClusterIssuer with the `issuerRef` name. Cluster-scoped, so opt-in. Homelab/CI only. |
| `platform.ingress.tls.existingSecret` | string | `""` | TLS Secret for the hub and agent hosts. Takes precedence over cert-manager. |
| `platform.ingress.tls.sessionsExistingSecret` | string | `""` | TLS Secret for the sessions hosts (when cert-manager is off): per site, a `*.<domain>` certificate. Empty → existingSecret. With cert-manager and no `sessionSites`, the certificate is a wildcard, so the issuer must solve DNS-01. |

Template strings are rendered with `tpl`. `.session` is filled at runtime by
the controller, not by Helm.

### Other `platform` keys

| Key | Type | Default | Description |
|---|---|---|---|
| `platform.loadBalancer.serviceAnnotations` | map | `{}` | Annotations for any LoadBalancer Service the chart creates (LoxiLB, MetalLB, cloud LBs). |
| `platform.dns.externalDNS.annotations` | map | `{}` | Annotations for ExternalDNS on the hub's Ingress (hub and agent hosts), and on the sessions Ingress when `engine.hub.tunnel.sessionSites` lists its hosts. A sessions Ingress with a `*.<domain>` rule is always hidden from ExternalDNS, so no wildcard record is made (ADR-0029 §6). |
| `platform.dns.externalDNS.sessionRecords.enabled` | bool | `false` | With `{site}` in `engine.hub.tunnel.sessionHost`: the hub keeps one ExternalDNS `DNSEndpoint` per active or suspended site in its namespace, so approving a site publishes `pool-sessions-<site>` and a site that leaves loses it, with no chart change (ADR-0029 §6). Needs ExternalDNS with `--source=crd` watching the hub's namespace. Gives the hub rights to DNSEndpoints in its namespace only; an admission policy lets it write only these records, exactly as configured. |
| `platform.dns.externalDNS.sessionRecords.recordType` | `CNAME`, `A`, `AAAA` | `CNAME` | Record type of every site's record. |
| `platform.dns.externalDNS.sessionRecords.targets` | list | `[]` | What the records point at. Empty with `CNAME`: the hub's host (`platform.ingress.hubHost`). A `CNAME` has exactly one target; `A`/`AAAA` need them listed. |
| `platform.dns.externalDNS.sessionRecords.ttl` | int | `300` | Record TTL in seconds (0: the provider's default). |
| `platform.dns.externalDNS.sessionRecords.providerSpecific` | list of `{name, value}` | `[]` | ExternalDNS provider-specific settings on every record, e.g. `external-dns.alpha.kubernetes.io/cloudflare-proxied: "true"`. |
| `platform.networkPolicy.enabled` | bool | `true` | Create NetworkPolicies for the system and session namespaces. Preflight `PF-NETPOL-ENFORCED` verifies they are **enforced**. If they are not, or this is `false`, the site is `Degraded` and **runs no sessions** (ADR-0026). |
| `platform.networkPolicy.components.ingressController` | `{namespace, podLabels}` | `{}` | The ingress controller's pods: the only ones that may reach the hub's public and agent listeners and the portal (ADR-0028 §5). Empty namespace: any pod in the cluster, on those ports only. Set it: the hub trusts `X-Forwarded-For` because only the ingress controller should reach it. k3s's Traefik: `{ namespace: kube-system, podLabels: { app.kubernetes.io/name: traefik } }`. |
| `platform.networkPolicy.components.monitoring` | `{namespace, podLabels}` | `{}` | Prometheus's pods: the only ones that may scrape metrics (`:9090`, the bundled database's `:9187`). Empty: any pod in the cluster, metrics ports only. |
| `platform.networkPolicy.components.restrictEgress` | bool | `true` | The hub and agent reach only DNS, their OpenBao and database, session pods (agent), and outside the cluster TCP 443, 6443 (the API server), the SMTP port and `extraEgressPorts`. The portal always reaches only DNS and the hub's internal API. Turn off if your CNI can't reach the API server through an ipBlock (some Cilium setups). Verified on k3s's policy controller. |
| `platform.networkPolicy.components.extraEgressPorts` | list of int | `[]` | More TCP ports the hub and agent may reach outside the cluster (an external database is 5432 and an external OpenBao 8200 already). |
| `platform.networkPolicy.sessions.internet` | bool | `true` | Sessions may reach the public internet. Every private, shared, loopback, link-local (incl. cloud metadata), multicast and reserved range, IPv4 and IPv6, is **always** denied, so sessions never reach this cluster (ADR-0023). `false`: only DNS and `allowedNetworks`. |
| `platform.networkPolicy.sessions.denyCIDRs` | list of CIDR | `[]` | Denied on top of the built-in ranges. List the cluster's pod, Service and node ranges here if they are public addresses; preflight `PF-SESSION-EGRESS` fails if a known cluster address isn't denied. |
| `platform.networkPolicy.sessions.dns` | `{namespace, podLabels}` | `kube-system`, `k8s-app: kube-dns` | The cluster DNS pods: the only DNS sessions may use. |
| `platform.networkPolicy.sessions.allowedNetworks` | list of `{name, cidr, ports: [{port, endPort?, protocol?}]}` | `[]` | Ranges every session at this site may reach, e.g. HPC login nodes on 22/TCP. Private ranges are fine; a range containing this cluster's addresses, loopback, link-local or multicast is refused. No `ports`: all ports. |
| `platform.networkPolicy.sessions.hubAllowedWithin` | list of CIDR | `[]` | Ranges this site's admins may open from the hub console. Empty: the hub can open nothing. The agent re-checks every entry. |
| `platform.policyEngine` | enum `none` \| `kyverno` \| `vap` | `none` | **(design: not read yet)** Adds admission policies scoped to the chart's own namespaces only. |
| `platform.tenancy` | enum `namespaces` \| `capsule` | `namespaces` | `namespaces`: Namespace + ResourceQuota + LimitRange + NetworkPolicy per user/project. `capsule`: Capsule tenants. **(design)** `capsule`, and LimitRange: today the agent creates the namespace, a pod-count ResourceQuota and the NetworkPolicy. |
| `platform.capsule.tenantLabels` | map | `{}` | Labels for Capsule tenant objects. TODO(verify) against the Capsule version in use. |
| `platform.secrets.provider` | enum `kubernetes` \| `externalSecrets` | `kubernetes` | **(design: not read yet)** Source of chart-managed secrets. |
| `platform.secrets.externalSecrets.secretStoreRef.kind` / `.name` | string | `ClusterSecretStore` / `""` | **(design: not read yet)** Store for ExternalSecret objects. |
| `platform.scheduling.hub` / `.agent` / `.sessions` | map | `{}` | Each may contain `nodeSelector`, `tolerations`, `affinity`, `priorityClassName`, `topologySpreadConstraints`. `sessions` applies to every session pod. **(design)** `.sessions` isn't passed to session pods yet. |
| `platform.monitoring.serviceMonitor.enabled` | bool | `false` | Create ServiceMonitors (needs Prometheus Operator CRDs). |
| `platform.monitoring.serviceMonitor.labels` | map | `{}` | Labels so the Prometheus instance selects them. |
| `platform.monitoring.serviceMonitor.interval` | duration | `""` | Scrape interval; empty uses the Prometheus default. |
| `platform.monitoring.serviceMonitor.scrapeTimeout` | duration | `""` | Scrape timeout; empty uses the Prometheus default. |
| `platform.monitoring.podAnnotations` | bool | `false` | Add `prometheus.io/scrape`, `port` and `path` pod annotations, for Prometheus setups that discover pods by annotation. Metrics themselves are always served: [metrics.md](metrics.md). |

## `dependencies` (all off by default)

`values-fresh.yaml` turns these on for brand-new clusters. Subchart versions
are pinned in `Chart.yaml`.

| Key | Type | Default | Description |
|---|---|---|---|
| `dependencies.certManager.install` | bool | `false` | Install cert-manager. |
| `dependencies.ingress.install` | bool | `false` | Install an ingress controller. |
| `dependencies.ingress.controller` | enum `traefik` | `traefik` | Which controller. |
| `dependencies.kyverno.install` | bool | `false` | Install Kyverno. |
| `dependencies.postgres.install` | bool | `false` | Install a Postgres operator (hub only). |
| `dependencies.postgres.operator` | enum `cnpg` | `cnpg` | Which operator (CloudNativePG). |

## `publicPool` (product)

### `publicPool.auth` (roles with hub)

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.auth.provider` | enum `cilogon` \| `oidc` | `cilogon` | `oidc` is generic OIDC, used in CI with Dex. |
| `publicPool.auth.issuer` | URL | `""` | OIDC issuer. Empty with `cilogon` means the CILogon default. TODO(verify) the issuer URL. |
| `publicPool.auth.existingSecret` | string | `""` | Secret with `client-id` and `client-secret`. |
| `publicPool.auth.accessIdP` | bool | `true` | **(design: not read yet)** Prefer or limit login to the ACCESS IdP at CILogon. TODO(verify) the mechanism. |
| `publicPool.auth.allowedIdPs` | list of string | `[]` | **(design: not read yet)** Extra IdP entity IDs to allow. |
| `publicPool.auth.sessionLifetime` | duration | `8h` | **(design: not read yet)** Absolute portal login lifetime. The hub uses a fixed 8h absolute and 1h idle today. |
| `publicPool.auth.idleTimeout` | duration | `1h` | **(design: not read yet)** Portal login idle timeout. |
| `publicPool.auth.operatorFreshLogin` | duration | `15m` | **(design: not read yet)** Operator actions that change trust (invite, approve, reject, suspend, revoke) need a login at most this old. |

### `publicPool.identityMapping` (roles with site)

See [identity-mapping.md](identity-mapping.md).

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.identityMapping.provider` | enum `static` \| `allocate` \| `ldap` \| `accountAPI` | `static` | Mapping provider ([ADR-0004](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0004-identity-mapping-provider.md)). `allocate`: a uid per person from a range, no map to edit ([identity-mapping §4.5](identity-mapping.md)). `ldap`, `accountAPI`: not implemented yet. |
| `publicPool.identityMapping.uidFloor` | int | `1000` | Identities below this (and UID 0) are rejected. |
| `publicPool.identityMapping.cacheTTL` | duration | `5m` | **(design: not read yet)** Provider result cache. |
| `publicPool.identityMapping.allowSharedUID` | bool | `false` | Allow map entries marked `sharedUID: true`. |
| `publicPool.identityMapping.writeAllowed` | bool | `false` | **(design: not read yet)** Global switch for writable dataset mounts. A dataset is writable only if this is `true` **and** its `mount.readOnly` is `false`. |
| `publicPool.identityMapping.static.ref.kind` | enum `ConfigMap` \| `Secret` | `ConfigMap` | Where the `StaticIdentityMap` lives. |
| `publicPool.identityMapping.static.ref.name` | string | `""` | Object name. |
| `publicPool.identityMapping.static.ref.key` | string | `map.yaml` | Key within it. |
| `publicPool.identityMapping.allocate.uidStart` | int | `200000` | First uid handed out (`provider=allocate`). At least 1000 and `uidFloor`. |
| `publicPool.identityMapping.allocate.uidEnd` | int | `299999` | Last uid handed out, inclusive; at most 1000000 above `uidStart`. |
| `publicPool.identityMapping.allocate.configMap` | string | `""` → `<fullname>-identity-allocations` | Where the allocations are kept (system namespace). Deleting it reassigns uids. |
| `publicPool.identityMapping.ldap` | map | `{}` | TODO([ADR-0004](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0004-identity-mapping-provider.md)). |
| `publicPool.identityMapping.accountAPI` | map | `{}` | TODO([ADR-0004](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0004-identity-mapping-provider.md)). |
| `publicPool.identityMapping.publicIdentity.enabled` | bool | `false` | **(design: not read yet)** Shared identity for unmapped users, public datasets only ([identity-mapping.md §7.1](identity-mapping.md)). |
| `publicPool.identityMapping.publicIdentity.uid` / `.gid` | int or null | `null` | **(design: not read yet)** Required when enabled. Must be ≥ `uidFloor`. |

### `publicPool.datasets` (roles with site)

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.datasets` | list of catalog entries | `[]` | This site's dataset catalog. Full schema in [datasets.md](datasets.md). Metadata is published to the hub, and `mount` never leaves the site. |

Per entry: `id`, `title`, `description`, `size`, `access.rule`
(`public` \| `group`; `project` reserved), `access.group`, `externalRecord`,
`sentinel`, `expectOwnerUID`, `mount.type`
(`nfs` \| `cephfs` \| `s3` \| `pvc` \| `hostPath`), `mount.readOnly`,
`mount.mountPath`, and the type-specific block (`mount.nfs`, `mount.cephfs`,
`mount.s3`, `mount.pvc`, `mount.hostPath`).

`hostPath` and `pvc` datasets are never put in session pods as `hostPath`
volumes. The chart renders a PersistentVolume for the dataset, and the agent
binds a per-session PVC to it, so session namespaces stay Pod Security
`restricted`. The PV is cluster-scoped: listing a `hostPath` dataset is the
admin's opt-in to that one cluster-scoped object.

### `publicPool.sessions` (roles with site)

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.sessions.interfaces` | list of enum `codeServer` \| `terminal` \| `desktop` \| `jupyterlab` \| `web` | `[codeServer, terminal, desktop, jupyterlab, web]` | Kinds of session this site's agent runs (ADR-0016, ADR-0034). `desktop`: a Linux desktop in the browser (noVNC on 6080). `web`: any image that serves HTTP on its template's `port`. Templates of other kinds don't run here. |
| `publicPool.sessions.templates` | list of `{name, kind, image, title, description, port, stripPrefix}` | VS Code, Terminal, Desktop | What this site hosts (ADR-0034), run exactly as written: any registry, a tag or a digest; the hub can't change them. `name` is lowercase letters, digits and `-`. `port` (1024-65535) and `stripPrefix` (default `true`: the hub strips `/s/<route>/`) are for `web` only. A `desktop` template with an empty `image` runs `images.desktop`. Replacing the list replaces the defaults. |
| `publicPool.sessions.console.enabled` | bool | `true` | Let this site's admins (and operators acting for it) add templates in the hub console (the site's Apps tab). The agent runs them only within `console.kinds`, `allowedRegistries`, `requireDigest` and the pins. Off: only `templates` run here, and the hub can choose nothing else even if compromised. |
| `publicPool.sessions.console.kinds` | list | `[]` | Kinds console templates may use; empty: any in `interfaces`. |
| `publicPool.sessions.allowedRegistries` | list | `["*"]` | Registries, path prefixes (`ghcr.io/my-org`) or repositories (`docker.io/codercom/code-server`) that **console templates'** images may come from, matched at a path boundary; `*` allows any (ADR-0034). Images without a registry are Docker Hub's. The site's own `templates` and `imagePins` run whatever registry they name. Empty allows no console template. The admission fence enforces it too. |
| `publicPool.sessions.requireDigest` | bool | `false` | Console templates must name images pinned by digest (`@sha256:…`), not a tag alone, which the registry could change (ADR-0026, ADR-0034). The admission fence enforces it too. |
| `publicPool.sessions.imagePins` | list of image references | `[]` | The image versions this site runs, one per repository, each pinned by digest, from any registry (ADR-0032, ADR-0034). A template image from a pinned repository runs as the pin, whatever version the template names; the hub's console highlights where they differ. The admission fence enforces it too. The agent won't start with an invalid pin. |
| `publicPool.sessions.pinnedOnly` | bool | `false` | Run only images from repositories in `imagePins`. Templates from other repositories aren't offered here. |
| `publicPool.sessions.idleTimeout` | duration | `""` | This site's cap on how long a session may sit idle (nothing sent from the browser) (ADR-0033): its agent stops sessions idle longer, whatever the hub says. One number and unit (`90m`, `12h`, `7d`); empty for no cap, so the hub's setting for this site applies (the pool's default unless the site's admins set their own in the console). |
| `publicPool.sessions.maxLifetime` | duration | `""` | This site's cap on how long a session may run in all (ADR-0033): enforced by Kubernetes (the pod's `activeDeadlineSeconds`) and by the admission fence. One number and unit; empty for no cap. |
| `publicPool.sessions.homeMount.enabled` | bool | `false` | **(design: not read yet)** Mount the user's site home directory. Preflight `PF-HOME-MOUNT-ADMISSION` checks site policy admits it. |
| `publicPool.sessions.homeMount.type` | enum `nfs` | `nfs` | **(design: not read yet)** Home mount type. |
| `publicPool.sessions.homeMount.nfs.server` | string | `""` | **(design: not read yet)** NFS server. |
| `publicPool.sessions.homeMount.nfs.pathTemplate` | template string | `"/home/{{ .username }}"` | **(design: not read yet)** Path template, filled with the mapped username at runtime. |
| `publicPool.sessions.tokenTTL` | duration | `2m` | **(design: not read yet)** Lifetime of the one-time session token the auth proxy exchanges for a per-session cookie ([sessions.md](sessions.md)). |
| `publicPool.sessions.podSecurityLevel` | enum `restricted` | `restricted` | Pod Security Standards label on session namespaces. Only `restricted`: the agent's admission fence refuses any other level, and any `enforce-version` but `latest` (ADR-0026). |

### `publicPool.environments` (roles with site; the hub validates too)

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.environments.allowUserImages` | bool | `true` | **(design: not read yet)** Let users' environment profiles pick a base image. |
| `publicPool.environments.allowedRegistries` | list of string | `[ghcr.io, docker.io, quay.io]` | **(design: not read yet)** Registry prefixes user images may come from. Images must be referenced by digest. |
| `publicPool.environments.registryMirror` | string | `""` | **(design: not read yet)** Rewrite user image registries onto this mirror. |
| `publicPool.environments.allowDotfiles` | bool | `true` | **(design: not read yet)** Allow dotfiles repos and install commands. |

### `publicPool.pilotMetrics`

| Key | Type | Default | Description |
|---|---|---|---|
| `publicPool.pilotMetrics.enabled` | bool | `true` | Hub records pilot metrics; sites report reason codes. See [pilot-log.md](https://github.com/Gin-G/public-pool-src/blob/main/docs/pilot-log.md). |

## `preflight`

| Key | Type | Default | Description |
|---|---|---|---|
| `preflight.interval` | duration | `15m` | Re-run interval after agent start. |
| `preflight.timeout` | duration | `2m` | Per-check timeout. |
| `preflight.skip` | list of check IDs | `[]` | Checks to skip. A skipped check counts as **failed** for anything that depends on it. |
| `preflight.testImage` | image | `docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec` | Image for preflight test pods (storage, NetworkPolicy). Needs `sh`, `wget`, `httpd`. Point it at a mirror on air-gapped sites. |
| `preflight.hookJob` | bool | `false` | Render a Helm hook Job that runs preflight before install/upgrade. Off by default, because Argo CD treats hooks differently. See [preflight.md](preflight.md#argo-cd). |

## Open items

- GatewayClass and ClusterIssuer read rights for the preflight and agent
  ClusterRole, added when `PF-GATEWAY` and `PF-CERT-ISSUER` are implemented.
- A single-pod Postgres option for homelab (so the quickstart doesn't require
  an external database): [ADR-0011](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0011-hub-database.md).
