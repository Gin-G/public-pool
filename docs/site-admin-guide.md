# Site admin guide

You run a Kubernetes cluster and want to offer some of it through a Public
Pool. You keep full control: what runs there, how much of it, who may use it,
and whether you stay. The hub never gets access to your cluster; your site's
agent connects out to it.

Running a site means running other people's programs on your hardware, from
your internet address. They are unprivileged, cut off from your network, and
time-limited, but they share your nodes' kernel. Let in people you'd trust
with that.

## Before you start

- Your cluster needs what [quickstart.md](quickstart.md) step 0 lists, except
  the domain, the ingress controller and the OIDC provider: with
  `platform.ingress.mode: hubTunnel`, sessions are reached through the hub.
- Sign in to the pool's hub console and get an **invitation** for your site
  name: ask to host a site under **My sites**, or have the pool operator invite
  you by email. The invitation is issued to you and waits under My sites with the
  values to install
  (`engine.site.name`, `engine.site.hubURL`,
  `engine.site.hubTrust.recoveryKeyFingerprint`). Nothing secret is sent to
  you. Without an invitation, your cluster can't join.

## Tasks

### Install and request to join

1. Write a values file from an example (`charts/public-pool/examples/`):
   `existing-generic.yaml` for a running cluster, `fresh-kind.yaml` /
   `fresh-bare-metal.yaml` for a new one.
2. Add the values from your invitation. They include `engine.site.trust.oidc`
   (the hub's identity provider and client ID): your site checks every
   launch's sign-in with that provider itself.
   Set up OpenBao for the site key ([openbao.md](openbao.md)): either create
   the bundled one's unseal key,
   `kubectl -n public-pool create secret generic pp-openbao-unseal --from-file=key=<(openssl rand 32)`
   with `openbao.bundled.unsealKeySecret: pp-openbao-unseal`, or point
   `openbao.mode: external` at one you run. Then
   `helm install pp oci://ghcr.io/gin-g/public-pool --version <X.Y.Z> -n public-pool -f my-values.yaml`
3. Get the agent's **join code** (e.g. `WDJB-MJHT`). The agent runs
   [preflight](preflight.md) first and gives no code while a blocking check
   fails; its log says which:
   `kubectl -n public-pool logs deploy/pp-public-pool-agent | grep code`
   A code lasts 10 minutes; the agent prints a new one when it expires.
4. Open `https://<hub>/join`, sign in, and enter the code. Check that the
   cluster shown is yours (compare its `kube-system` namespace UID with
   `kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'`), pick
   your invitation, and confirm. Once approved, you are the site's contact.
5. A pool operator approves the join request. Until then your site is
   `Pending`; the agent finishes joining on its own.

Details: [site-enrollment.md](site-enrollment.md).

### Map users

With `publicPool.identityMapping.provider: allocate` there is nothing to do:
each person gets their own uid on their first launch. If people have accounts at
your site, use `static` and maintain the map
([identity-mapping.md §4.1](identity-mapping.md)).
Users find their pool `sub` under **My sites** in the hub console. Bump
`version` on every change. Preflight (`PF-IDMAP-LOAD`) rejects a map with
duplicate subs, usernames or uids, or uids below `uidFloor`.

**(design)** Dry run: `public-pool identity resolve --sub <sub>` (the CLI is
a stub).

### Approve who may launch what

Your site's page in the hub console, **Access** tab:

- **Give someone access** by email, and tick the apps and sizes they may launch:
  VS Code at `small` (2 CPU, 8 GB), say, and not Steam. **Any size** and
  **Every app** also cover ones you add later. With nothing ticked they can
  sign in and ask.
- **Asking for access** lists what people want. **Approve** gives exactly the
  app and size they asked for.
- **Change** what someone may launch in the table of people. Sessions of
  theirs that the change no longer covers are stopped.
- **Remove** takes away everything and stops their sessions here. A pool
  operator can't add them back.

Only your site's admins can approve. Pool operators can add someone to your
site without approvals, or make someone a site admin, themselves included, and
may launch here unless you remove them. Your list of people shows it. Site admins may launch anything here.

People may keep settings files at the hub, such as `.bashrc`, that are written
into their sessions here.
They run as that person, inside their own session, like anything else they type.

The hub checks approvals; your agent doesn't know them. For limits that hold
even if the hub is compromised, use the values below.

### Set local policy

| Want | Value |
|---|---|
| Only certain users | `engine.site.policy.allowUsers` (pool subjects); the agent refuses anyone else |
| Block a user | `engine.site.policy.denyUsers`; checked by the agent on every launch |
| Only people your identity provider says belong (a group), whatever the hub decides | `engine.site.policy.requiredClaimValues`, e.g. `{ isMemberOf: [CO:COU:pool-users] }`; the agent checks the sign-in it verified itself |
| Read claims from the sign-in itself (e.g. email for the `allocate` provider) | `engine.site.policy.requiredClaims`; launches without them are refused |
| Run your own version of a template's image (one you've reviewed, or kept back) | `publicPool.sessions.imagePins`, e.g. `[quay.io/jupyter/scipy-notebook:2026-11-30@sha256:…]`: runs whatever version the hub's template names; the hub console highlights the difference |
| Run nothing the hub chooses, even if it's compromised | `publicPool.sessions.pinnedOnly: true`: only your pins run; templates from other repositories aren't offered here |
| Limit sizes | `engine.site.capacity.flavors` |
| Limit concurrency | `engine.site.capacity.maxSessionsPerUser` (a pod-count quota per person). Site-wide totals: limits in the hub console. **(design)** `capacity.maxSessions` isn't enforced |
| How long sessions may sit idle, and run in all | Your site's **Limits** tab in the hub console (otherwise the pool's default applies); to cap it whatever the hub says, `publicPool.sessions.idleTimeout` and `maxLifetime` (e.g. `12h`, `3d`). Your agent enforces them; wall time is the pod's `activeDeadlineSeconds` |
| Close the internet to sessions | `platform.networkPolicy.sessions.internet: false` |
| Let sessions reach a build server or other internal hosts | `platform.networkPolicy.sessions.allowedNetworks` (e.g. `{ name: build-server, cidr: 10.20.0.0/24, ports: [{ port: 22 }] }`). Sessions reach nothing on your cluster or private networks otherwise ([sessions.md](sessions.md#session-networks)). |
| Let your admins add such networks in the hub console | `platform.networkPolicy.sessions.hubAllowedWithin`: the ranges they may open; the agent re-checks every entry |
| Deny more ranges (public pod/node addresses) | `platform.networkPolicy.sessions.denyCIDRs`; `PF-SESSION-EGRESS` tells you if a cluster address is reachable |

### Maintenance, drain, leave, rejoin

Your site's page in the hub console has a **Maintenance** tab:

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
trust. Rotation is weekly by default, so one pending key is normal.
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

## Session templates

Your site decides what it hosts.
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
  console template here within those limits.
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

Software that needs more than a session may have, such as Steam, can run as a
[machine](#machines-steam-and-other-software-that-needs-a-whole-computer).

Your values also set:

- `publicPool.sessions.imagePins` and `pinnedOnly`: the versions you run.
- `engine.site.capacity.flavors`: the sizes (CPU, memory, scratch, GPUs),
  and `maxSessionsPerUser`.
- Your identity map (`static`) decides who can run here, and as which account:
  someone who isn't in it can't launch at your site. With `allocate`, anyone
  the hub gives access to your site can; use `engine.site.policy.allowUsers` or
  `requiredClaimValues` to decide for yourself.

Sessions run in a per-user namespace (`namespaces.sessionPrefix` + the
person's username at your site, e.g. `pp-s-jdoe`), under Pod Security
`restricted`, as the user's mapped UID/GID, with no Kubernetes API access.
The chart's admission fence holds even against the agent's own token: it
admits only session-shaped pods, ClusterIP Services and the session
NetworkPolicy there, and preflight proves it and Pod Security
refuse what they should (`PF-ADMISSION-FENCE`, `PF-POD-SECURITY`). Only the agent can reach them; the hub reaches them
through the agent's outbound tunnel, so your site needs no inbound access.

## Machines: Steam, and other software that needs a whole computer

> **Experimental.** Steam Headless starts and renders on an NVIDIA GPU, but
> no game has been tried. No sound and no game controllers: people get the
> screen, keyboard and mouse through the browser.
>
> **Who to offer one to.** A machine with `privileged: true` can take over the
> computer it runs on, and so can whoever uses it: your files there, the other
> pods on that node, and your network. Offer it only to people you'd hand the
> computer to, and give it a node that runs nothing else you care about.

A machine is a container you define in full. People launch it like any other
app, once you approve them for it. Your agent can only switch it on and off.

- **One person at a time.** Anyone else who launches it is told it's in use.
- **It starts clean for each person.** Its home directory is emptied, so
  nobody finds someone else's Steam sign-in.
- **`storage` is kept, and shared.** Installed games stay for the next person,
  and anyone who uses the machine can change them.
- **It ends** when they stop it, or at your site's idle timeout or longest run.
  It then gives back its GPU.

For [Steam Headless](https://github.com/Steam-Headless/docker-steam-headless)
on an NVIDIA node:

```yaml
publicPool:
  machines:
    - name: steam
      title: Steam
      description: Steam on the gaming PC. One person at a time.
      # The `debian` tag on 2026-12-23. `latest` has no VNC server, so it can't be used.
      image: docker.io/josh5/steam-headless@sha256:edb10f64058556ea80a651780c6bcc2f2791f7cebd2ee1b2d0049c728c0d2098
      # Skips installing Firefox and ProtonUp (4 GB) at every start.
      command: [bash, -c, "touch /tmp/.desktop-apps-updated; exec /entrypoint.sh"]
      privileged: true
      runtimeClassName: nvidia          # if your cluster needs one for GPUs
      nodeSelector: { kubernetes.io/hostname: gaming-pc }
      gpu: { count: 1, resourceName: nvidia.com/gpu }
      resources: { cpu: "6", memory: 12Gi }
      sharedMemory: 2Gi
      home: /home/default
      vncPort: 5900
      env:
        PORT_VNC: "5900"                # the same as vncPort
        NVIDIA_DRIVER_CAPABILITIES: all
        PUID: "1000"
        PGID: "1000"
        ENABLE_VNC_AUDIO: "false"
        ENABLE_SUNSHINE: "false"
        ENABLE_EVDEV_INPUTS: "false"    # leave the node's own keyboard and mouse alone
      storage: { path: /mnt/games, size: 200Gi }
```

Then, on your site's page in the hub console:

1. On **Access**, approve people for **Steam** at the size `machine`.
2. On **Limits**, let them use 1 GPU. The hub allows none until you raise it, and
   a launch is refused with "no GPUs". The machine's CPU and memory count
   against their limits too.

Things to know:

- The GPU must be free: while another workload holds it, a launch fails with
  `NoCapacity`. To share one NVIDIA GPU, turn on
  [time-slicing](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/gpu-sharing.html)
  in the GPU operator or device plugin. Its memory isn't divided: if the
  workloads together need more than the GPU has, one of them fails.
- With an NVIDIA GPU, Steam Headless downloads NVIDIA's driver each time it
  starts: allow a minute or two, and more the first time, for the image.
- Each person clicks **Install** in the Steam installer when they start, since
  Steam lives in the home directory that is emptied.
- It starts an X server on the node's GPU, told not to switch the node's
  screen. If that GPU also drives a screen someone uses, try it when they
  aren't.
- Don't put secrets in `env`: anyone on the machine can read them.
- Machines run in the namespace `<system namespace>-machines`. Uninstalling the
  chart, or removing a machine, keeps that namespace and the storage. Delete
  them yourself.
- A changed definition applies from the next launch.

## Troubleshooting

| Symptom | Look at |
|---|---|
| Stuck `Pending` | The operator hasn't approved yet. Your site shows under My sites. |
| `/join` says no cluster is waiting with that code | The code expired (10 minutes) or was already used. Enter the newest code from the agent log. |
| No invitation to pick on `/join` | Your invitation expired, was revoked, or was issued to a different account. Check My sites, or ask the operator. |
| Files owned by `nobody` | [identity-mapping.md](identity-mapping.md) §8 |
| A machine's launch fails with `MachineBusy` | Someone has it, or it's still shutting down. `kubectl -n <system namespace>-machines get configmap machine-<name> -o yaml` shows since when. |
| A machine's launch fails with `NoCapacity` | No node has the GPU, CPU or memory it asks for free: `kubectl -n <system namespace>-machines get events`. |
| Users rejected `unmapped` | They aren't in your identity map |
| Site `Degraded` or `NotReady`; launches fail with `SiteNotReady` | A preflight check is failing, and **no session launches until every blocking and gating check passes** ([preflight](preflight.md)). The agent's log names each failing check and why (`kubectl logs` on the agent); your site's page in the hub console lists them. Usually `PF-NETPOL-ENFORCED` (your CNI doesn't enforce NetworkPolicy) or `PF-SESSION-EGRESS` (a cluster address isn't denied to sessions, or `platform.networkPolicy.enabled` is false). Preflight runs again every 2 minutes until the site is `Ready`. |
