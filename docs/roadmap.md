# Roadmap: later

> These items are **not** part of the core flow (log in → find data → launch a
> terminal/UI next to it). They get no code or directories until a phase picks
> them up. Phase 4 chooses from this list based on what participating sites
> need and what `docs/pilot-log.md` shows.

## Other pools on the same engine

The engine (`engine/`) knows nothing about research; Public Pool is one
product on it. Two other products have been discussed (working names only, not
checked for conflicts):

- **An open or community pool**, where anyone may contribute a machine and anyone may use it. This is volunteer computing, the space of BOINC, Golem, and Akash. The hard parts are mostly not code:
  - sandboxed runtimes (gVisor, Kata, or Firecracker) so a contributor's machine is safe from users
  - outbound traffic blocked by default, so contributors don't get abuse reports for what users do
  - an abuse-handling and takedown process and an acceptable-use policy
  - users accepting that the machine owner can see everything they run
  - churn: home machines sleep, change IPs, and disappear
- **A private pool for one organization**: a business or institution runs its own hub over its own clusters with its own IdP. This is mostly packaging: the engine plus a product with company SSO instead of CILogon and without ACCESS allocations.

Both reuse the quick-join path (ADR-0013). Neither starts before Public Pool
has run a pilot.

## HPC bridges

Many datasets sit next to HPC systems as well as Kubernetes clusters.

- **Short-lived SSH certificates:** the site trusts a CA, and the hub or site issues a certificate for the mapped username after login. A researcher could then go from a session to a site's login nodes without managing keys.
- **Batch submission:** PBS or Slurm jobs submitted *as the user* through the site's REST interfaces, so work can move from interactive exploration to batch. TODO(verify): which REST interfaces each scheduler and site exposes (e.g. a Slurm REST daemon, PBS equivalents) and how they authenticate users.

Both depend on mature identity mapping (ADR-0004) and site-side trust decisions.

## GitOps-hosted long-running apps

Some researchers want more than a session: a dashboard, a small API, or a data
portal that runs for weeks next to a dataset. A later phase could let a site
accept "app" work orders that resolve to Argo CD Applications in the user's or
project's namespace, under the same site policy, quotas, and identity mapping.
This needs a new payload type and a much more careful threat-model update,
since long-running and exposed services change the risk (T-5).

## Bare-metal leases via Tinkerbell

For workloads that need whole nodes (special hardware, kernel-level
experiments), sites could offer bare-metal leases provisioned with Tinkerbell.
This is a different product shape from sessions, overlaps with what Chameleon
offers (see `docs/prior-art.md`), and would only be pursued if pilot sites ask
for it. TODO(verify): Tinkerbell's current APIs and project status.

## Coder, Open OnDemand, and JupyterHub launch backends

Adapters that launch sessions on a site's existing Coder, OOD, or JupyterHub
instead of the native session pod, keeping "my sessions", timeouts, and
metrics where possible. Designed in ADR-0009. JupyterHub would follow the same
pattern. TODO(verify): the JupyterHub REST API for spawning servers on behalf
of users and how its authentication would be delegated.

## Multi-platform "where can I run" view

Expand placement into an advice view across platforms. For a dataset or
workflow, show where it could run: Public Pool sites, the site's HPC queues,
OSPool/OSDF-accessible data, or other platforms. This is a discovery feature
built on the dataset catalog and does not launch work on other platforms
itself.

## Accounting against allocations

Record usage (core-hours, GPU-hours, storage) per session against a project or
allocation, and optionally enforce limits. This depends on the outcome of the
allocation verification spike (ADR-0005). Until we know what CILogon/ACCESS
release and whether any allocation API is available, only basic usage records
and pilot metrics are kept.

## Evaluate Tapis

Tapis provides APIs for jobs, systems, files, and identity across research
computing sites. TODO(verify): its current feature set and deployment model.
Evaluate whether Public Pool should integrate with it (e.g. as a launch
backend or for file and system metadata), reuse parts of it, or explain clearly
why it is a different layer. The outcome is a short evaluation document, then
possibly an ADR.
