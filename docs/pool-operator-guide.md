# Pool operator guide

You run the hub: sign-in, who may use which site, and which clusters are in
the pool. Sites decide everything about their own clusters, including what
they host.

## Install the hub

The chart brings none of the surrounding pieces: you bring your own ingress
controller, TLS, DNS, OIDC provider, Postgres, and image registry, and point
the values at them. Start from
[`charts/public-pool/examples/hub-own-config.yaml`](../charts/public-pool/examples/hub-own-config.yaml);
the chart refuses to install until each required value is set, and says which.

1. **Chart and images.** Install a released chart. It pins every image by
   digest, so there is nothing to set, and pulling needs no login:

   ```bash
   helm install pp oci://ghcr.io/gin-g/public-pool --version <X.Y.Z> \
     -n public-pool --create-namespace -f my-values.yaml
   ```

   The [releases page](https://github.com/Gin-G/public-pool/releases) has the current version and how to verify its
   signatures first. To pull from a mirror of your own, set each
   `images.<component>.repository` (the digest stays the same) and, if it's
   private, `global.imagePullSecrets`.
2. **OIDC.** Register a client with your OIDC provider (any works), redirect URI
   `https://<hubHost>/auth/callback`. Store `client-id` and `client-secret` in a
   Secret named by `publicPool.auth.existingSecret`; set
   `publicPool.auth.issuer`. Sign-in is OIDC only.
3. **Postgres.** `engine.hub.database.mode: external` with a Secret holding a
   `uri` (recommended), or `bundled` with the CloudNativePG operator.
4. **HTTPS.** These host names must resolve to your ingress:
   - `pool.<baseDomain>` (console and launch page);
   - `pool-agents.<baseDomain>` (site agents);
   - `pool-sessions-<site>.<baseDomain>`, one per site, added as you approve
     each site (its sessions, each under `/s/<id>/`;
     `engine.hub.tunnel.sessionHost`). The Ingress already routes any site;
     no wildcard DNS. With ExternalDNS, the hub and agent hosts are published
     from the hub's Ingress, and with
     `platform.dns.externalDNS.sessionRecords.enabled` the hub publishes each
     site's record itself as you approve it (it needs ExternalDNS running with
     `--source=crd` and watching the hub's namespace).

   TLS comes from `platform.ingress.tls.existingSecret` (covering them all:
   a `*.<baseDomain>` certificate) or `sessionsExistingSecret` for the
   sessions hosts. With Cloudflare, the free certificate covers every name,
   since all are one level under the domain. With cert-manager, the sessions
   certificate is a wildcard, so the issuer must solve DNS-01 (or list the
   sites in `engine.hub.tunnel.sessionSites`).

   **Keep bot challenges off the agent host.** Agents are programs, often in
   cloud networks (VMs, CI, Codespaces). A browser challenge on
   `pool-agents.<baseDomain>` blocks them; they see a 403 when asking to join.
   Cloudflare's Bot Fight Mode does this and can't be skipped per hostname on
   the free plan, so turn it off. For other protections, add a WAF custom rule
   that skips them for the agent host. The agent API authenticates every
   request itself: a proof signed with the agent's key.
5. **Recovery key.** Generate an Ed25519 key offline and put only the public
   half in the ConfigMap named by `engine.hub.signing.recoveryPublicKeyRef`
   (docs/security/credentials.md C5).
6. **First operator.** List your OIDC subject in
   `engine.hub.bootstrapOperators`. The hub adds the list while it has no
   operators at all, so it is safe to start with `[]`: install, sign in, copy
   your subject from the top of **My sites** (which also says the hub has no
   operators yet), set the value, and `helm upgrade`. Once any operator exists
   the list is ignored; later grants are audited operator actions.
7. `helm install` with `role: hub` (or `hub+site`).

## Bring a site in

There is **no auto-enrollment**. Every site needs an invitation issued to a
person, that person's confirmation of their cluster, and your explicit
approval. All of it happens in
the hub console behind sign-in; nothing secret is sent by email or chat.

1. **Invite.** Invite a person directly by email or OIDC subject for one site
   name, or approve a hosting request from someone who can already sign in.
   The invitation belongs to that person and appears under their My sites with
   the values to install. It lasts `engine.hub.enrollment.invitationTTL`
   (default 72h, max 7d). With `engine.hub.signIn: invited` (the default) the
   invitation is also what lets them sign in. With
   `engine.hub.email` set up, the hub emails the invitation; otherwise the
   invitation's page has the message for you to send them.
2. **They install and confirm.** The site admin installs the chart with
   `role: site`. The agent prints a join code; they enter it at
   `https://<hub>/join`, check the cluster's details, and confirm. Only then
   does a join request exist.
3. **Approve.** Open the join request in the console. It shows who confirmed
   it and when, the cluster's details (including its `kube-system` namespace
   UID), and the preflight summary. Approve, or reject if anything looks
   wrong. There is no fingerprint to compare.
4. **Add its sessions host to DNS**: `pool-sessions-<site>.<baseDomain>`
   pointing where the hub's other hosts point (behind a Cloudflare tunnel,
   also add the hostname to the tunnel's routes). Each site's sessions get
   their own origin; there
   is no wildcard DNS, and the Ingress already routes any site. With
   `platform.dns.externalDNS.sessionRecords.enabled` there's nothing to do:
   the hub creates the record's DNSEndpoint within 30 seconds of approval,
   ExternalDNS publishes it on its next sync, and it's withdrawn when the
   site leaves or is revoked.

The person who confirmed becomes the site's contact: they see their site under
My sites, and nothing of other sites.

The operator CLI is planned, not built. When it exists it maps to the same
operations: `public-pool invite create --site NAME --for EMAIL`,
`public-pool site list`, `public-pool site approve NAME`,
`public-pool site reject NAME`.

## Day-to-day

| Task | Command / place |
|---|---|
| Let someone launch | Operator console → People → **Add someone**, ticking the sites they should have access to; later, **Manage access** sets their role at each site. Each site's admins then approve what they may launch; you can't, unless you're also an admin of that site (next row) |
| Approve launches at a site yourself | The site's page → **Access** → **Make me a site admin**. You can then do everything its admins can. They see it, and can undo it; if one of them removed you from the site, only they can let you back |
| Make someone an operator or site admin | People → **Manage access** (any number of each) |
| See and moderate what sites host | Operator console → **Templates & bans**. Each site owns its templates: those in its chart values, and any its admins add on its Apps tab. You can't add or change them. You can **ban** one site's template, or an image repository at one site or every site, with a reason the site's admins see; a banned template isn't listed and the hub won't launch it (sessions already running keep running). **Lift** a ban to undo it. Bans are audited as alerts. |
| Set how long sessions may sit idle and run | Operator console → **Limits** → Session timeouts: the pool's default (until you set one, `engine.hub.sessionTimeouts`: 2h idle, 7d in all). Every site inherits it unless its admins set their own on the site's Limits tab; a site's chart may cap both. Each site's agent enforces them |
| See site health | Operator console → Pool (a tile per site with health and CPU, memory, GPU and session gauges; click one for its page). **(design)** `public-pool site list` |
| Warn people, cordon or drain a site | The site's page → **Maintenance**: a window with a message, a start (now or later), an end, and notice / cordon / drain. Its admins can't end a window you set |
| Warn everyone (e.g. before a hub upgrade) | Operator console → **Maintenance** → pool-wide notice. Sessions keep running while the hub restarts; only their connection through the hub drops, for a few seconds with [several replicas](#more-than-one-replica) |
| Remove a site | The site's page → Maintenance → **Remove** (drain first; force if its agent is gone). Rejoining needs a new invitation |
| Forget a removed site | Its page → Maintenance → **Delete**: its settings and session history go, the audit log stays, the name is free |
| Revoke an unused invitation | Console → Invitations (`revokeInvitation`) |
| Audit | Operator console → **Audit** tab. **(design)** `listAuditEvents` |
| Pilot metrics | Prometheus metrics ([metrics.md](metrics.md)). **(design)** `getPilotMetrics` |

## More than one replica

`engine.hub.replicas: 2` runs two hubs and two launch pages, on different nodes
when there are any.
If one goes away, people whose connection went through it reconnect within
seconds, and so do its sites. Sites need no change.

- The hub is only as available as what it depends on. With bundled Postgres,
  also set `engine.hub.database.bundled.instances: 2` or more; bundled OpenBao
  runs one instance, and while it's down nobody can launch (open sessions
  keep working).
- Each replica opens its own database connections, and an update runs one more
  for a moment, so your Postgres's `max_connections` must allow for them.
- Replicas talk to each other on port 8083, over mutual TLS. The chart's
  NetworkPolicy allows it; if you wrote your own, allow hub pods to reach each
  other there.

## Keys and rotation

- **Work-order signing key**: an OpenBao Transit key the hub can only sign
  with; OpenBao rotates it every `openbao.keyRotationPeriod`, and sites follow
  through endorsements ([openbao.md](openbao.md)). Rotate it now with
  `bao write -f transit/keys/public-pool-hub/rotate` (from an OpenBao admin
  login, not the hub's). For production, prefer `openbao.mode: external` with
  an HSM or KMS seal.
- **Launches need a recent sign-in**: each site checks the person's ID token
  itself, so a launch after the token expires sends the person to sign in
  again.
- **Hub TLS**: announce CA changes in advance.

## If the hub is compromised

1. Revoke the hub's OpenBao role, so it can't sign with the pool's key. That
   alone may not be enough: a compromised hub may have had OpenBao endorse a
   key of its own, and sites trust it once it has been announced for 7 days.
   **(design)** Recovery statements.
2. Tell the site admins immediately: they should stop their agents
   (`kubectl scale deploy … --replicas=0`), which stops all new sessions.
3. Rotate the signing key, revoke all site credentials, and re-enroll sites
   with new invitations; re-enrolling pins the new hub keys afresh.
4. Compare what sites ran (each session namespace's sub, username and uid
   annotations, and the agent's logs) against what the hub believes happened.
   **(design)** A site-side audit log per session.

## Vanished sites

Sites that stop reporting become `Unreachable`, then `Lost` after
`engine.hub.siteLostAfter`. They return automatically if they reconnect with a
valid credential. Otherwise they are cleaned up after the retention period
([site-enrollment.md#vanished-sites](site-enrollment.md#vanished-sites)).
Expect this from Codespaces and home machines. **(design)** `Lost` and the
cleanup: today a site stays `Unreachable` until you remove it.
