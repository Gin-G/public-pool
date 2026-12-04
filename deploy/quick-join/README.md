# Quick-join (planned)

> Status: **Phase 0 stub.** Design: [ADR-0013](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0013-quick-join-installer.md).

For sites with no Kubernetes, or no Kubernetes admin. One command takes a Linux
machine from nothing to a join code you confirm at the hub.

1. The bootstrap (`install.sh`) downloads the pinned `public-pool` CLI and verifies its checksum and signature.
2. `public-pool site quick-join`:
   - Checks the machine.
   - Installs a pinned k3s if no cluster is found.
   - Opens the setup wizard on `127.0.0.1` with a one-time link. The wizard asks where the data is, who the users are, how much CPU, memory and GPU to share, and how sessions are reached (default `hubTunnel`, so no inbound ports or DNS).
   - Runs preflight, installs the chart, and prints the agent's join code.
3. You sign in at the hub's `/join` page, enter the code, check the cluster's
   details, and confirm. That creates the join request (ADR-0014).
4. The pool operator approves the site. This step is not skipped (ADR-0002).

The wizard writes a normal values file. Keep it in Git. From then on the site
can be managed with the Helm chart like any other.

## Getting the invitation

Invitations belong to a person, not to a link
([ADR-0014](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0014-site-admin-sign-in.md)). Sign in to the hub
console and look under **My sites**:

- Ask to host a site there (a hosting request). A "Host a site" link or QR
  (e.g. on a slide) just opens this page; it holds no secret.
- Or the pool operator invites you directly by email.

Either way the invitation is issued to your account, waits under My sites with
the values to install (`engine.site.name`, `engine.site.hubURL`,
`engine.site.hubTrust.recoveryKeyFingerprint`), and lasts 72h by default.
Nothing secret is sent to you.

## Leaving

`public-pool site leave` removes the site from the pool, uninstalls the
release, and can remove k3s if quick-join installed it.
