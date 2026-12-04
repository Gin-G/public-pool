# Site enrollment

> Status: **Implemented** (Phase 1, [ADR-0014](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0014-site-admin-sign-in.md)):
> sign-in for everyone in the hub console, hosting requests, invitations
> addressed to a person, device codes confirmed at `/join`, and operator
> approval. Not yet: access tokens and DPoP on every call, rotation,
> suspension, revocation, leaving, the operator CLI, and MFA enforcement (it
> arrives with the CILogon integration). Try it on the local k3s:
> [deploy/k3s-local/README.md](https://github.com/Gin-G/public-pool-src/blob/main/deploy/k3s-local/README.md).

## Invariants

1. **A join request exists only when an invited person confirms a cluster.**
   The cluster gets a short code; a signed-in person with an unused invitation
   for that site name confirms it in the hub console. Nothing an operator sees
   exists before that. One exception: the hub's own cluster (`role: hub+site`)
   needs no invitation or code (see below, ADR-0015); it still needs approval.
2. **Explicit approval, always.** Every join request stays `Pending` until a
   pool operator approves it. There is **no auto-enrollment and no
   auto-approve**, in any mode: not for `hub+site`, not in CI, not for
   rejoining sites. Approving a hosting request only issues an invitation.
3. **The code is not a credential.** It only lets the invited person bind one
   public key to their invitation. The site credential is issued only after
   approval, and only to the holder of that private key.
4. **Nothing secret travels by hand.** Invitations wait in the invited
   person's account; the code is shown in the agent's log and entered by the
   same person. No key, bundle, or fingerprint is emailed or pasted.
5. **Outbound only.** The agent starts every connection. The hub never contacts
   a site's kube-apiserver.
6. **Sites can leave at any time** without the hub's permission.

## Sign-in

The hub console is the one place for this, behind OIDC sign-in only
(authorization code + PKCE): CILogon in production, Dex locally. No LDAP,
SAML, or local passwords at the hub; CILogon fronts institutional IdPs.
Operators, site admins, and researchers all use the same identity provider.
MFA enforcement (REFEDS MFA in the ID token) comes with the CILogon
integration. Operator actions and confirming a cluster need a sign-in from the
last 15 minutes.

Who may sign in is `engine.hub.signIn`:

| Setting | Who gets in |
|---|---|
| `invited` (default) | Pool operators; people with an open invitation (an invitation by email lets in the person whose **verified** email matches); site contacts; people whose confirmed cluster is waiting for approval. Anyone else the identity provider authenticates sees "Not invited to this hub", with the email and subject to give the operator. Losing every reason to be there (say, the invitation is revoked) ends the session on the next page load. While the hub has **no operators**, everyone may sign in, so the first operator can read their subject. |
| `open` | Anyone the identity provider authenticates, e.g. for a public "ask to host a site" link (ADR-0013 4C). |

**Invitation emails.** With `engine.hub.email.enabled`, the hub emails each
invitation over SMTP ("You're invited to join *Example Public Pool* as site
`x`", with where to sign in, the steps to join a cluster, and until when). The
invitation's page has **Send email** to send it again, and says so if sending
failed; outcomes are in the audit log. Without email, the same message is on
the invitation's page for the operator to send by any channel. Either way it
holds nothing secret: signing in is what proves who you are.

SMTP settings: `engine.hub.email.from`, `.smtp.host`, `.smtp.port`, and
`.smtp.tls` (`starttls`, required by default; `tls` for port 465; `none` only
for development mail catchers, and never with a login). The login comes from a
Secret (`engine.hub.email.existingSecret`, keys `username` and `password`).
`engine.hub.displayName` names the pool in the console and the email.

| Who | Sees in the console |
|---|---|
| Anyone signed in | **My sites**: ask to host a site, invitations addressed to them (with the values to install), clusters they confirmed, sites they look after. **Enter a code** (`/join`). |
| Pool operators (`engine.operators`) | Also the **operator console**: hosting requests, direct invitations, join requests, sites and their contacts, alerts. |

## Invitations

| Property | Value |
|---|---|
| Issued by | A pool operator: by approving someone's hosting request, or directly by email or OIDC subject. |
| Belongs to | One person. An invitation by email is claimed when someone signs in with that email **verified** by the identity provider. |
| Scope | One site name. A cluster asking under another name can't use it. |
| Uses | Single use: consumed when its owner confirms a cluster. |
| Lifetime | `engine.hub.enrollment.invitationTTL` (default 72h, hard max 7d), overridable per invitation. |
| Grants | Exactly one thing: confirming one cluster's code. |
| Delivery | None needed: it appears under the person's **My sites**, with the values to install. |
| Revocable | Before use. |

## Join flow

```mermaid
sequenceDiagram
  autonumber
  actor Adm as Site admin
  participant Hub as Hub console
  actor Op as Pool operator
  participant Ag as Site agent
  Adm->>Hub: sign in, ask to host "uni-hpc1"
  Op->>Hub: approve hosting request (or invite Adm directly)
  Hub-->>Adm: invitation + values, under My sites
  Adm->>Ag: install chart role=site with those values
  Ag->>Ag: preflight (blocking checks must pass)
  Ag->>Ag: generate keypair (private key → credentialSecret)
  Ag->>Hub: startDeviceEnrollment(site name, public key, cluster ID, preflight summary) + DPoP
  Hub-->>Ag: code WDJB-MJHT, valid 10 min
  Ag->>Ag: log "sign in at https://pool…/join and enter WDJB-MJHT"
  Adm->>Hub: /join: enter code, check cluster ID, confirm with invitation
  Hub->>Hub: invitation used, join request created (confirmed by Adm)
  Op->>Hub: approveSite — sees who confirmed it and what the cluster reported
  loop until decided
    Ag->>Hub: getDeviceEnrollment / getEnrollmentStatus (DPoP)
  end
  Hub-->>Ag: Approved: site credential
  Ag->>Hub: publishOffer, publishResources(datasets)
```

**The code.** Eight letters from the RFC 8628 alphabet (`BCDFGHJKLMNPQRSTVWXZ`,
no vowels or look-alikes, about 34 bits), shown as `XXXX-XXXX`, case and
dashes ignored when typed. It is single use, lasts 10 minutes, and only a hash
is stored. When it runs out, the agent asks for a new one with the same key
and logs it. A new code for a key closes the previous one. Code lookups and
confirmations share one rate limit per person (10, then one a minute), and a
code paired with the wrong invitation gets the same answer as a wrong code
(ADR-0028 §6); requests for codes are rate-limited per source
network (an IPv4 address or an IPv6 /56), with at most 3 open codes per
network and a hub-wide cap (ADR-0027). Each person may have at most 2 clusters
waiting for approval, and confirm at most 5 a day; the invitation and the
code are both used up by the confirmation.

**What the person confirming sees.** The site name, the cluster's
`kube-system` namespace UID (check it with
`kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'`), the address
it asked from, its Kubernetes and agent versions, and its preflight phase.
They can only confirm with one of their own unused invitations for that site
name. Someone else entering the code sees the cluster but can't confirm it.

**What the operator sees.** The join request names who confirmed it
("confirmed by `jane@university.edu`"), plus everything above and the key
fingerprint. Approving activates the site and makes that person its contact.

**Proof of possession.** Every agent request carries a DPoP proof
(RFC 9449): a short JWT signed with the agent's key, bound to the method, URL,
and time (±60 s), with a single-use `jti`. `startDeviceEnrollment` also
requires the proof's key to be the one being registered, and the polling
operations answer only that key (anyone else gets 404). ADR-0012's access
tokens will add a token next to the same proof.

**Expiry.** A pending join request expires with its invitation. Approving an
expired one is refused; the operator issues a new invitation.

**Rejection.** `rejectSite` ends the request. The invitation stays used; the
agent logs it and gets a new code, which the site admin confirms once they
have a new invitation.

### The hub's own cluster (`hub+site`)

With `role: hub+site`, the hub's cluster is a site too, and it skips the
invitation and the code ([ADR-0015](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0015-hub-local-site.md)): the agent
writes its key fingerprint to a Secret (`<release>-public-pool-local-site`)
that the hub mounts read-only, then calls `requestLocalEnrollment` signed with
that key. The hub accepts only a key matching that fingerprint and its own
site name. The request shows in the console as **this hub's own cluster**; an
operator approves it, and the approver becomes its contact. Only someone who
can write Secrets in the hub's namespace could plant a fingerprint, and they
control the hub already.

`engine.site.localJoin: false` makes the hub's cluster join like any other
site. `deploy/k3s-local/hub-e2e.py` tests both ways.

## Credentials

- **Site credential** ([ADR-0012](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0012-credential-lifecycle.md)): the
  agent's private key never leaves the cluster. The agent exchanges a JWT
  signed with it for a **15-minute access token** bound to the key
  (`issueSiteAccessToken`), and every call carries that token plus a DPoP proof
  signed by the key. A token copied from a log is useless on its own. Bound to
  the site ID, and every engine call checks `site == credential.site`
  ([authz matrix](https://github.com/Gin-G/public-pool-src/blob/main/docs/security/authz-matrix.md)).
- **Recovery key pin**: the fingerprint of the operator's offline recovery key,
  from `engine.site.hubTrust.recoveryKeyFingerprint` (shown with the
  invitation under My sites) or, if that is empty, from the hub's answer when
  the agent first asks for a code. Lets the site accept an emergency revocation of
  the hub's signing keys even if the hub itself is compromised.
- **Hub signing keys**: the public keys used to verify work orders (also served
  by `getSigningKeys`). The agent pins the set it received at approval and
  accepts changes only through the rotation protocol below.

## Rotation

| What | How |
|---|---|
| Site access token | Re-issued automatically every 15 minutes (hard max 1h). |
| Site keypair/credential | `rotateSiteCredential`, **automatically every 7 days** (`engine.site.keyRotationPeriod`, hard max 30d): the agent generates a new keypair and sends the new public key signed with the old key. The old key stays valid for a 1h overlap. Two holders of one key, or a rotation from a retired key, **freezes the site** (re-invite needed). An agent offline longer than its key lifetime must be re-invited. |
| Hub signing key | **Automatically every 30 days.** The hub publishes the next key 7 days ahead, alongside the current one (`getSigningKeys`), signed by the current key. Agents add it to their pinned set. After an overlap window, the hub signs with the new key and retires the old one. A site can refuse to trust a new key and stay on the old one until the old key expires; it then stops accepting orders. |
| Hub TLS CA | Same pattern: the next CA is announced in advance through an authenticated channel. |
| Emergency (hub compromise) | The operator signs a recovery statement with the **offline recovery key**: revoke the compromised signing keys, trust a new one. Sites verify it against their pinned fingerprint and drop the revoked keys immediately. See [ADR-0012](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0012-credential-lifecycle.md). |

## Maintenance, cordon, drain, remove ([ADR-0024](https://github.com/Gin-G/public-pool-src/blob/main/docs/adr/0024-site-lifecycle-and-maintenance.md))

Pool operators (any site) and a site's admins (their own site) do these from
the **Maintenance** tab on the site's page in the hub console. Each needs a
fresh login and is audited.

| Action | Effect |
|---|---|
| **Notice** window | A message on every hub page, for everyone who may use the site, from when it's scheduled until it ends. Operators can also post pool-wide notices (operator console → Maintenance). |
| **Cordon** window | From its start (now or a scheduled time) until it ends: no new sessions at the site. The agent stays connected; running sessions keep going. Ending the window uncordons. |
| **Drain** window | Cordon, and at its start the hub sends signed `session-stop.v1` orders for every live session at the site. |
| **Remove** | The site leaves the pool (state `left`): its agent can't authenticate any more, nobody can launch, open windows end. Refused while sessions are live, unless forced (the agent is gone): the hub then marks them stopped. Afterwards uninstall the release. Rejoining needs a **new invitation** and approval; the site's settings are kept. |
| **Delete** | Operators only, after remove: forget the site's access lists, apps, sizes, networks, limits, windows and session history. The audit log keeps everything. The name is free again. |
| `revokeInvitation` | An unused invitation stops working. |

A window an operator set can't be ended by the site's admins. People with
live sessions at the site are emailed when a window is scheduled (when the
hub can send email).

The REST operations `suspendSite`, `revokeSite` and `leavePool` in the
engine API, and the `public-pool` CLI, are **(design)**: the console does
all of the above today.

## Site-side controls (sovereignty)

| Control | Effect |
|---|---|
| `engine.site.policy.drain: true` | **(design)** No new sessions. Running sessions continue until they end. The offer is published with `draining`, and the hub treats it as a cordon it can't lift. The value exists in the chart; the agent doesn't read it yet: use a cordon window from the console. |
| `allowUsers` / `denyUsers` | Local veto per user. |
| Distrust hub signing key | **(design)** The agent rejects all orders (break-glass on hub compromise). |
| Uninstall | Always possible. See "Leaving". |

## Leaving the pool

Today:

1. Schedule a **drain** starting now on the site's Maintenance tab (warn
   people first with a later start if you can).
2. When no sessions are left, **Remove** the site there (type its name to
   confirm).
3. `helm uninstall` the release on the cluster.

**(design)** the same from the cluster side, with a proposed
`public-pool-agent leave` subcommand (alongside `run`, `join`,
`preflight`):

```mermaid
sequenceDiagram
  autonumber
  actor Adm as Site admin
  participant Ag as Site agent
  participant Hub
  Adm->>Ag: public-pool-agent leave (proposed subcommand)
  Ag->>Hub: publishOffer(draining)
  Ag->>Ag: wait for sessions to end, or stop them after --grace
  Ag->>Hub: publishResources(datasets=[]) — unregister catalog
  Ag->>Hub: leavePool()
  Hub-->>Ag: OK — credential invalidated, site marked left
  Ag->>Ag: delete credentialSecret
```

Uninstalling the release without removing the site first leaves it
Unreachable on the hub until someone removes it (force, since its sessions
can't report back).

## Vanished sites

Codespaces sites (Phase 2) disappear without leaving. The hub handles this
with `engine.hub.siteLostAfter` (default 10m). Only `Unreachable` (no
heartbeat for 3 minutes) is built; `Lost` and the retention step are
**(design)**. Until then, an operator or site admin removes a site that's gone
for good (Maintenance tab → Remove, forced).

| Time since last contact | Hub behavior |
|---|---|
| < heartbeat × 3 | `Ready` (or whatever was last published) |
| > heartbeat × 3 | `Unreachable`: hidden from placement, sessions shown as "status unknown" |
| > `siteLostAfter` | `Lost`: sessions marked `Lost` (users told), catalog entries hidden (not deleted) |
| > retention (TODO, e.g. 7d) | Catalog entries deleted. The site record is kept for audit/pilot metrics. |

A `Lost` site whose agent reconnects **with a key that hasn't expired** (≤ 7
days by default, hard max 30) returns to `Ready` after its next successful
publish. After that, it needs a new invitation. No new approval is needed, because
it never left. Lost sessions are reconciled against what the agent reports.

## Rejoin

| Situation | Needs |
|---|---|
| Agent restarted, credential Secret intact | Nothing; reconnects. |
| Site was `Lost`, credential still valid | Nothing; reconnects. |
| Credential Secret lost (e.g. a new Codespace, a reinstalled cluster) | New invitation, the site admin confirms the new code, **and** approval. TODO: show the operator "rejoin of `<name>`" with the previous key fingerprint and cluster ID. |
| Site was removed (left) or revoked | New invitation, confirmation, and approval. The name is reused; settings are kept unless an operator deleted the site. |

TODO (Phase 2): whether Codespaces sites should use a distinct name per
codespace (simple, many records) or reuse a name (needs the rejoin path above
every time).
