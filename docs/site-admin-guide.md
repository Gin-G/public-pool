# Site admin guide

> Status: **Phase 0 draft.** Describes intended behavior.

You run a Kubernetes cluster next to data your researchers want, and you want to
offer it through a Public Pool. You keep full control: what data, how much
capacity, who, and whether you stay.

## Before you start

- Read [quickstart.md](quickstart.md) (the same steps, with time budgets).
- Sign in to the hub console (CILogon in production, usually with your
  institution's account) and get an **invitation** for your site name: ask to
  host a site under **My sites**, or have the pool operator invite you by
  email. The invitation is issued to you and waits under My sites with the
  values to install
  (`engine.site.name`, `engine.site.hubURL`,
  `engine.site.hubTrust.recoveryKeyFingerprint`). Nothing secret is sent to
  you. Without an invitation, your cluster can't join.
- Pick one dataset to start with, and someone whose account at your site you can
  map (yourself).

## Tasks

### Install and request to join

1. Write a values file from an example (`charts/public-pool/examples/`):
   `existing-generic.yaml` for a running cluster, `fresh-kind.yaml` /
   `fresh-bare-metal.yaml` for a new one.
2. Run preflight: `public-pool-agent preflight --values my-values.yaml`. Fix
   the blocking failures.
3. Add the values from your invitation. They include `engine.site.trust.oidc`
   (the hub's identity provider and client ID): your site checks every
   launch's sign-in with that provider itself ([ADR-0023](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0023-security-hardening.md)).
   Set up OpenBao for the site key ([openbao.md](openbao.md)): either create
   the bundled one's unseal key,
   `kubectl -n public-pool create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32)`
   with `openbao.bundled.unsealKeySecret: rp-openbao-unseal`, or point
   `openbao.mode: external` at one you run. Then
   `helm install rp charts/public-pool -n public-pool -f my-values.yaml`
4. Get the agent's **join code** (e.g. `WDJB-MJHT`):
   `kubectl -n public-pool logs deploy/rp-public-pool-agent | grep code`
   A code lasts 10 minutes; the agent prints a new one when it expires.
5. Open `https://<hub>/join`, sign in, and enter the code. Check that the
   cluster shown is yours (compare its `kube-system` namespace UID with
   `kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'`), pick
   your invitation, and confirm. Once approved, you are the site's contact.
6. A pool operator approves the join request. Until then your site is
   `Pending`; the agent finishes joining on its own.

Details: [site-enrollment.md](site-enrollment.md).

### Publish a dataset

**(design)** Datasets aren't built yet: entries under `publicPool.datasets`
([datasets.md](datasets.md)) aren't mounted or advertised.

### Map users

Phase 1: maintain the static map ([identity-mapping.md §4.1](identity-mapping.md)).
Users find their pool `sub` under **My sites** in the hub console. Bump
`version` on every change. Preflight (`PF-IDMAP-LOAD`) rejects a map with
duplicate subs, usernames or uids, or uids below `uidFloor`.

**(design)** Dry run: `public-pool identity resolve --sub <sub>` (the CLI is
a stub).

### Set local policy

| Want | Value |
|---|---|
| Only certain users | `engine.site.policy.allowUsers` (pool subjects); the agent refuses anyone else |
| Block a user | `engine.site.policy.denyUsers`; checked by the agent on every launch |
| Only people your identity provider says belong (a group, an allocation), whatever the hub decides | `engine.site.policy.requiredClaimValues`, e.g. `{ isMemberOf: [CO:COU:pool-users] }`; the agent checks the sign-in it verified itself (ADR-0030) |
| Read claims from the sign-in itself (e.g. email for the `allocate` provider) | `engine.site.policy.requiredClaims`; launches without them are refused |
| Run your own version of a template's image (one you've reviewed, or kept back) | `publicPool.sessions.imagePins`, e.g. `[quay.io/jupyter/scipy-notebook:2026-11-30@sha256:…]`: runs whatever version the hub's template names; the hub console highlights the difference (ADR-0032) |
| Run nothing the hub chooses, even if it's compromised | `publicPool.sessions.pinnedOnly: true`: only your pins run; templates from other repositories aren't offered here |
| Limit sizes | `engine.site.capacity.flavors` |
| Limit concurrency | `engine.site.capacity.maxSessionsPerUser` (a pod-count quota per person). Site-wide totals: limits in the hub console (ADR-0022). **(design)** `capacity.maxSessions` isn't enforced |
| How long sessions may sit idle, and run in all | Your site's **Limits** tab in the hub console (otherwise the pool's default applies); to cap it whatever the hub says, `publicPool.sessions.idleTimeout` and `maxLifetime` (e.g. `12h`, `3d`). Your agent enforces them; wall time is the pod's `activeDeadlineSeconds` (ADR-0033) |
| Close the internet to sessions | `platform.networkPolicy.sessions.internet: false` |
| Let sessions reach HPC login nodes or other internal hosts | `platform.networkPolicy.sessions.allowedNetworks` (e.g. `{ name: hpc-login, cidr: 10.20.0.0/24, ports: [{ port: 22 }] }`). Sessions reach nothing on your cluster or private networks otherwise ([sessions.md](sessions.md#session-networks-adr-0023)). |
| Let your admins add such networks in the hub console | `platform.networkPolicy.sessions.hubAllowedWithin`: the ranges they may open; the agent re-checks every entry |
| Deny more ranges (public pod/node addresses) | `platform.networkPolicy.sessions.denyCIDRs`; `PF-SESSION-EGRESS` tells you if a cluster address is reachable |

### Maintenance, drain, leave, rejoin

Your site's page in the hub console has a **Maintenance** tab
([ADR-0024](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0024-site-lifecycle-and-maintenance.md)):

- **Schedule maintenance:** a message, what happens (notice only; **cordon**:
  no new sessions; **drain**: also stop the sessions running here), when it
  starts (0 minutes = now, minutes from now, or a UTC time) and how long it
  lasts (empty: until you end it). The message shows at the top of every hub
  page for everyone who may launch here from the moment you schedule it, and
  people with sessions running here are emailed (when the hub can send
  email). **End now** (or **Cancel** before it starts) lets sessions start
  again. A window a pool operator set can only be ended by an operator.
- **Leave the pool:** drain first, then **Remove** (type the site's name).
  Your agent can no longer connect and nobody can launch here. Then
  `helm uninstall` the release. If the agent is already gone and sessions
  can't report back, tick **Remove anyway**.
- **Rejoin** after leaving or losing the credential: needs a new invitation and
  approval. Your site's settings (apps, sizes, networks, limits, people) come
  back, unless an operator deleted the site.
- **(design)** `engine.site.policy.drain: true` and `public-pool-agent leave`
  will do the same from the cluster side; the agent doesn't read
  `policy.drain` yet.

### Watch for hub key announcements

When the hub's signing key rotates, your agent logs a warning ("the hub
announced a new signing key") and accepts orders signed by the new key only 7
days later; until then the hub signs your site's orders with the key you
trust (ADR-0031). Rotation is weekly by default, so one pending key is normal.
Alert on `public_pool_agent_hub_keys_pending` rising when your pool's
operators didn't rotate, and on the hub console flagging a key its own store
didn't make: that's a compromised hub announcing its own key. Once the
operators rebuild the hub, it stops publishing that key and your site drops it.

### Respond to a hub compromise

Scale the agent to zero, or revoke the hub's trust from your side (design:
`hubTrust.distrust`). Even before that, a compromised hub can't launch for
someone who hasn't signed in recently: your site verifies each launch's sign-in
with the identity provider. Refused orders show up as
`public_pool_agent_work_orders_refused_total`. Running sessions keep running under your control.
See [threat model T-1](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/threat-model.md).

## Session templates

Your site decides what it hosts ([ADR-0034](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0034-sites-own-templates.md)).
A template is a kind your agent runs plus an image. Two places define them:

- **Your values** (`publicPool.sessions.templates`): run exactly as you
  wrote them, from any registry, by tag or digest. The chart's default list
  is VS Code (code-server), Terminal (ttyd) and Desktop (the Public Pool
  desktop: XFCE and Firefox in the browser through noVNC). Replace or extend
  it, for example:

  ```yaml
  publicPool:
    sessions:
      templates:
        - { name: desktop, kind: desktop, title: Desktop, image: "" }   # "" = this release's desktop
        - { name: notebooks, kind: jupyterlab, title: JupyterLab,
            image: "quay.io/jupyter/scipy-notebook:2026-11-30" }
        - { name: arcade, kind: web, title: Arcade, port: 8000,
            image: "ghcr.io/you/arcade:2" }
  ```

- **The hub console**, on your site's **Apps & sizes** tab, if your values
  allow it (`publicPool.sessions.console.enabled`, on by default): add,
  edit and delete templates without a `helm upgrade`. Your agent runs them
  only within your values:
  - `console.kinds`: which kinds (empty: any your agent runs);
  - `allowedRegistries`: where their images may come from (`*`, the
    default, for any; an empty list allows none);
  - `requireDigest` (default off): images must be pinned by digest.

  The hub runs as a separate party: if it were compromised, it could add a
  console template here within those limits (see
  [threat model T-1](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/threat-model.md)).
  To let the hub choose nothing, turn `console.enabled` off.

Kinds (`publicPool.sessions.interfaces`, all on by default):

| Kind | Runs | Port |
|---|---|---|
| `codeServer` | code-server with its own login off | 8080 |
| `terminal` | ttyd with bash | 7681 |
| `desktop` | the image's entrypoint; the Public Pool desktop serves noVNC | 6080 |
| `jupyterlab` | JupyterLab with its token off | 8888 |
| `web` | the image's entrypoint, any HTTP app | the template's `port` (1024-65535) |

Every session runs as the person's mapped account with no privileges, so an
image must work as an arbitrary non-root uid, and any login of its own
should be off: the hub signs people in, and only your agent can reach the
pod. On the Apps tab you also turn any template off at your site, choose its
sizes and upload its icon. Pool operators can't change your templates; they
can **ban** one from the pool (you see the reason on the Apps tab), and
your cluster may still run it outside the pool.

Your values also set:

- `publicPool.sessions.imagePins` and `pinnedOnly`: the versions you run
  ([ADR-0032](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0032-site-image-pins.md)).
- `engine.site.capacity.flavors`: the sizes (CPU, memory, scratch, GPUs),
  and `maxSessionsPerUser`.
- Your identity map decides who can run here, and as which account: someone
  who isn't in it can't launch at your site.

Sessions run in a per-user namespace (`namespaces.sessionPrefix` + the
person's username at your site, e.g. `rp-s-jdoe`), under Pod Security
`restricted`, as the user's mapped UID/GID, with no Kubernetes API access.
The chart's admission fence holds even against the agent's own token: it
admits only session-shaped pods, ClusterIP Services and the session
NetworkPolicy there (ADR-0028 §2), and preflight proves it and Pod Security
refuse what they should (`PF-ADMISSION-FENCE`, `PF-POD-SECURITY`). Only the agent can reach them; the hub reaches them
through the agent's outbound tunnel, so your site needs no inbound access.

## Troubleshooting

| Symptom | Look at |
|---|---|
| Stuck `Pending` | The operator hasn't approved yet. Your site shows under My sites. |
| `/join` says no cluster is waiting with that code | The code expired (10 minutes) or was already used. Enter the newest code from the agent log. |
| No invitation to pick on `/join` | Your invitation expired, was revoked, or was issued to a different account. Check My sites, or ask the operator. |
| Dataset not advertised | **(design)** Datasets aren't built yet |
| Files owned by `nobody` | [identity-mapping.md](identity-mapping.md) F2 |
| Users rejected `unmapped` | They aren't in your identity map |
| Site `Degraded` or `NotReady`; launches fail with `SiteNotReady` | A preflight check is failing, and **no session launches until every blocking and gating check passes** ([preflight](preflight.md)). The agent's log names each failing check and why (`kubectl logs` on the agent); your site's page in the hub console lists them. Usually `PF-NETPOL-ENFORCED` (your CNI doesn't enforce NetworkPolicy) or `PF-SESSION-EGRESS` (a cluster address isn't denied to sessions, or `platform.networkPolicy.enabled` is false). Preflight runs again every 2 minutes until the site is `Ready`. |
