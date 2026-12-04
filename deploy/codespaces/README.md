# Codespaces: a k3s test environment, and ephemeral sites

Opening the repository in GitHub Codespaces (the default dev container,
[`.devcontainer/devcontainer.json`](../../.devcontainer/devcontainer.json))
gives you:

- **k3s**, running as a k3d cluster named `rp` (kubectl context `k3d-rp`),
  started with the codespace (`start-k3s.sh`, every start). k3s enforces
  NetworkPolicy, which preflight checks. Version: `RP_K3S_VERSION`
  (`v1.35.8-k3s1`); k3d `v5.8.3`, checksum-verified (`install-k3d.sh`).
- **Tools:** kubectl, helm, Go, Docker (docker-in-docker), Node, and
  **Claude Code**.
- **Optionally, a Public Pool site** that joins your hub (below).

## Claude Code

Run `claude` and sign in, or set `ANTHROPIC_API_KEY` (or
`CLAUDE_CODE_OAUTH_TOKEN`, from `claude setup-token`) as a Codespaces secret;
Codespaces passes secrets in as environment variables. Never put a key in
`devcontainer.json`. Claude Code's settings live in a volume
(`CLAUDE_CONFIG_DIR=/home/vscode/.claude`), so they survive rebuilds.

## A site that joins your hub

These sites:

- are **behind NAT with no inbound access**. The agent only makes outbound
  connections, and sessions are served through the **hub tunnel**
  (`platform.ingress.mode: hubTunnel`, ADR-0003);
- **come and go**. This exercises leave/rejoin, and how the hub treats a site
  that vanishes without leaving (Unreachable after 3 minutes; marking it
  lost after `engine.hub.siteLostAfter` is design);
- each publish a tiny sample dataset (hostPath on the k3s node).

Values: [`charts/public-pool/examples/codespaces-site.yaml`](https://github.com/Gin-G/public-pool/blob/main/charts/public-pool/examples/codespaces-site.yaml).
By default the site is the **released chart** from Harbor, at the version in
[`chart-version`](chart-version), which the release workflow updates with every
release (`RP_CHART_VERSION` overrides it). Pulling needs no login. To test
unreleased changes, `RP_CHART_SOURCE=checkout` installs the chart from this
checkout with the agent image built from it. Metrics are on (pod annotations
for Prometheus; [docs/metrics.md](https://github.com/Gin-G/public-pool/blob/main/docs/metrics.md)).

1. Set Codespaces secrets: `RP_HUB_URL` (the hub's **agent** URL, e.g.
   `https://pool-agents.example.org`), and optionally `RP_IDENTITY_MAP` (a
   StaticIdentityMap; without it, each person gets an automatic uid on their
   first launch). Nothing secret about joining goes into the codespace. For a
   codespace that already exists, run
   `RP_HUB_URL=https://… bash deploy/codespaces/setup.sh` instead.
2. Create the codespace. `setup.sh` runs on create and installs the site,
   named `codespace-<codespace name>`. Without `RP_HUB_URL` it only starts
   k3s; set the secret and run `bash deploy/codespaces/setup.sh` later.
3. Get an invitation for that site name: the pool operator invites you (you get
   an email if the hub sends them), and it waits under **My sites** in the hub
   console.
4. Run `bash deploy/codespaces/join.sh`. It prints the agent's join code and
   the hub's `/join` URL. Open it, sign in, enter the code, check the cluster's
   details, and confirm. Codes last 10 minutes; run the script again for a new
   one.
5. A pool operator **approves** the join request in the hub console.
   Nothing joins without an invitation, your confirmation, and an approval
   ([ADR-0014](../../docs/adr/0014-site-admin-sign-in.md)).
6. Before deleting the codespace, run `bash deploy/codespaces/leave.sh`: it
   walks you through draining and removing the site on its Maintenance tab in
   the hub console (ADR-0024), then uninstalls the release. To rejoin later
   you need a new invitation.

## Notes

- Resource needs: the dev container asks for a 4-core / 16 GB machine.
  TODO(verify) the smallest machine type that runs the site plus one session.
- The join code is not a credential. It only lets the invited person bind
  this agent's key to their invitation; after approval the agent holds its own
  credential.
- Not yet tested in a real codespace (see the commit that added k3s): the
  scripts are checked locally (syntax, chart rendering), not run end to end.
