# Roadmap

> Nothing here is built. The first two sections are proposed work before a
> release and before opening a pool to people its operators don't know. The
> rest are ideas with no code or directories until someone picks them up.

## Before the first release

- **Install from the quickstart, on a fresh cluster, timed.** The quickstart
  was rewritten to match the code (ADR-0036) and has only been rendered, not
  followed on a cluster. `deploy/kind/e2e.sh`, which should do it in CI, is
  still a dry run.
- **Run the real e2e in CI.** `deploy/kind-local/e2e.sh` and the fence scripts
  (`deploy/k3s-local/fence.sh`, `dns-fence.sh`) are run by hand today.
- **Recover launches after an agent restart.** An order delivered just before
  the restart is never resumed.

## Before a pool is open to strangers

Today everyone in a pool was invited or let in by someone. A pool where
anyone may join, or use what others share, is volunteer computing, the space
of BOINC, Golem and Akash. Most of the hard parts aren't code:

- **Stronger isolation:** a sandboxed runtime (gVisor, Kata or Firecracker),
  so a site is safe from the people using it. Sessions are locked-down
  containers that share the node's kernel.
- **Outbound traffic closed by default.** Sessions may reach the public
  internet unless the site turns it off
  (`platform.networkPolicy.sessions.internet`), so the site's owner gets the
  abuse reports.
- **An acceptable-use policy**, and a way to report and act on abuse.
- **Telling users plainly** that a site's owner can see everything they run
  there.
- **Churn:** home machines sleep, change address and disappear. A site that
  vanishes is marked `Unreachable`, and nothing cleans up after it.

## Paying for compute

An idea, not a plan: a site sets a price, a user pays for the time they use,
and the pool's operator keeps a small share. Vast.ai and others already do this
for GPUs. It needs everything in the section above first, since a paying user
is a stranger, and then:

- **Metering** that a site and a user both accept: session start and end are
  recorded today, but only the hub and the site see them.
- **Prices and a spending limit**, shown before a launch and enforced during it.
- **Payments and payouts** through a provider that verifies the sellers. The
  hub should never hold money or card numbers.
- **Refunds and disputes**, when a site vanishes mid-session.
- **When a machine is offered:** a schedule, such as nights only, that ends
  sessions with notice when its owner wants it back.

It needs an ADR before any code.

## Joining without Kubernetes

One command that installs k3s, asks a few questions and joins the pool
(ADR-0013). `deploy/quick-join/` is a stub.

## Long-running apps

An app that runs for weeks, or serves other people, would be a new work-order
type under the same site policy, approvals, limits and identity mapping. It
changes the risk (threat model T-5), so it needs an ADR and a threat-model
update first. Batch jobs are out of scope (ADR-0036 §1).

## GPU desktops

A desktop that streams well enough for games: hardware encoding, WebRTC and
controllers. Spike notes in ADR-0035.

## Approvals the site enforces

Approvals per template (ADR-0037) are checked at the hub. A site could also
hold rules of its own that its agent checks, so that a compromised hub can't
get around them.

## Work that follows people

Settings files already do (ADR-0039). Carrying the rest of a home directory
between sites needs object storage (ADR-0025).

## Bare-metal leases

Whole nodes provisioned with Tinkerbell, for workloads that need special
hardware or a kernel of their own. A different product shape from sessions.
TODO(verify): Tinkerbell's current APIs and project status.
