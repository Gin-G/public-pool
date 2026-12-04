# ADR-0014: Site admins sign in: hosting requests, person-bound invitations, and device confirmation

- **Status:** Accepted (2026-11-18). Enrollment moves behind OIDC sign-in in one central place; the hand-carried bundle and fingerprint go away. MFA enforcement arrives with the CILogon integration.
- **Date:** 2026-11-18
- **Deciders:** project lead
- **Related:** ADR-0002 (enrollment), ADR-0005 (allocations via CILogon/ACCESS), ADR-0012 (credentials), ADR-0013 (quick-join, 4C hosting requests, 5B), docs/site-enrollment.md, threat model T-3, T-11

## Context

Phase 1 enrollment (ADR-0002 option A) works, but it relies on two things
carried by hand between the operator and the site admin:

1. **The invitation bundle, operator → site admin.** It is a bearer secret.
   Whoever uses it first gets a pending join request.
2. **The key fingerprint, site admin → operator.** It isn't secret, but it must
   be *authentic*. It is the only thing that tells the operator the pending
   request came from the cluster they meant to invite (T-3).

In practice both go by email or chat. If one channel carries both, an attacker
who reads it can use the stolen bundle and then send their own fingerprint, and
the check passes. Nothing in the design makes the channels independent, and
the 43-character fingerprint is unpleasant to relay.

Comparable products put a signed-in person in the loop instead of a carried
secret. Chrome Remote Desktop shows the host the connecting Google account and
asks them to allow it. Tailscale, `gh auth login`, and similar tools use the
OAuth device authorization grant (RFC 8628): the new machine prints a URL and a
short code, and a person signs in and confirms it.

Constraints that still hold:

- **No auto-enrollment.** A join request exists only for an invited party, and
  every join needs an explicit operator approval (ADR-0002).
- **Outbound only.** The agent starts every connection.
- **The site's private key never leaves the cluster.**
- **Engine/product boundary (ADR-0001).** Enrollment is engine. These pages
  extend the Go hub's console (ADR-0006), not the Python portal.

## Decision drivers

- No secret or security-relevant value has to be carried by email or chat.
- Every human step is done by a signed-in person, and the audit log says who.
- A stolen anything (link, log line, code) is not enough to join.
- Works for a site behind NAT, in a Codespace, or on a laptop k3s.
- The operator still decides, with the context they need on one page.
- Sets up who the site's contacts are, needed later for suspend, leave and
  incident response.
- **One login authority for everyone.** Researchers will sign in through
  CILogon (with ACCESS) to launch sessions, and allocations and balances are
  expected to come from that same identity (ADR-0005). Site admins and
  operators use the same authority, so a person is one identity across
  hosting a site, approving it, and using it, and no second account system
  is introduced.

## Options

### Option A: keep the bundle, shorten the fingerprint

A short comparison code (6–8 characters or four words) read aloud on a live
call. Cheap, but both people must be on a call, and the outbound bundle is
still a bearer secret.

### Option B: sign-in, person-bound invitations, device confirmation

Everything happens in the hub console behind sign-in (CILogon in production,
Dex locally). Sign-in is OIDC only.

1. **Ask to host (ADR-0013 4C).** A site admin signs in and submits a hosting
   request: site name, organization, a note. Or the operator invites a known
   person directly.
2. **Invitation to a person.** The operator approves the hosting request. That
   creates an invitation **owned by that person's identity** (OIDC subject),
   visible only in their console. Nothing is copied out of the hub.
3. **Install.** The site admin downloads a values snippet from their
   invitation page (hub URL, site name, recovery key pin) and installs the
   chart. No activation key goes into the cluster.
4. **The agent asks for a code.** It generates its keypair, runs preflight, and
   calls a device-authorization endpoint (DPoP-signed, anonymous,
   rate-limited). It gets a short user code and logs:
   `Open https://pool.example.org/join and enter WDJB-MJHT to confirm this cluster.`
   This creates nothing an operator sees.
5. **The site admin confirms.** On `/join`, signed in with a fresh login,
   they enter the code. The page shows what is asking: site name, agent and
   Kubernetes versions, preflight summary, source address, and the cluster's
   `kube-system` namespace UID (which they can check with `kubectl`). They pick
   their invitation and confirm. Only now does a **join request** exist, bound
   to that key, that invitation, and that person.
6. **The operator approves.** The request page says
   *"k3s-local: confirmed by Jane Doe (University X) 3 minutes ago"*.
   The operator approves with a fresh login. No fingerprint to type.
7. **The agent picks up its credential** (DPoP-signed polling, as today).

- **Pros:**
  - Nothing is carried by hand. The hub checks the key itself, and the person's identity replaces the fingerprint.
  - A leaked link, log line, or code is useless without the invited person's login, and the operator still has to approve.
  - One place for site admins: request, invitation, confirm, and later their site's status, leave, and contacts.
  - The device flow is also what the operator CLI needs (`public-pool login`), so it is built once.
- **Cons:**
  - Site admins need an identity the hub accepts. CILogon covers most research institutions, plus ORCID and Google.
  - The console gains a second role (site contact) and becomes reachable by any signed-in user, not only operators. Authorization has to be tight.
  - The `/join` page is a phishing target, like every device flow.

### Option C: both B and the current bundle path

Keep the bundle + fingerprint for sites without a usable identity. Two security
models to explain, test, and review.

## Recommended default

**Option B, and retire the bundle path.** Choose C only if real sites turn out
to have no usable identity (open question 4). The activation key, the
invitation bundle, and fingerprint entry are removed once B works on k3s.

### Rules

- **An invitation names exactly one person** (OIDC subject) and one site name.
  No "anyone at university.edu" invitations.
- **Operator-direct invitations by email** (for someone who hasn't signed in
  yet) are claimed on first sign-in by a matching *verified* email, and then
  bound to that subject. The operator sees who claimed it before approving.
- **The confirming person becomes the site's first contact.** Contacts can see
  their site, confirm its later rejoin, and leave the pool. They cannot approve
  anything and see nothing of other sites.
- **OIDC only.** Every sign-in (operators, site contacts, researchers) is
  OpenID Connect: authorization code + PKCE in the browser, the device grant in
  the CLI. No LDAP binds, SAML, or local passwords at the hub. CILogon speaks
  OIDC (<https://www.cilogon.org/oidc>) and fronts the institutional SAML IdPs
  itself, so the hub never has to.
- **MFA comes with the CILogon integration.** The hub will then require the
  REFEDS MFA profile in the ID token (`acr`/`amr`) for operator actions and for
  confirming a cluster. Until then there is no MFA check and no banner; Dex is
  the development stand-in. TODO(verify) at integration time: how CILogon
  requests and reports REFEDS MFA, and which IdPs assert it.
- **Device codes:** 8 characters from the RFC 8628 consonant alphabet
  (`BCDFGHJKLMNPQRSTVWXZ`, about 34 bits), shown as `XXXX-XXXX`, single use,
  10-minute lifetime, stored hashed. Entry attempts are rate-limited per user
  and globally. An expired code is replaced by the agent with the same key.
- **No auto-approval.** Approving a hosting request is not approving a
  cluster. ADR-0013 5B (pre-approved invitations) stays open and off.

### Local development and testing

Everything is built and tested against Dex (OIDC): one operator user and one
or more site-admin users. Nothing in the flow depends on CILogon specifics, so
moving to CILogon is a values change plus the MFA check.

## Consequences

- **Invariants (site-enrollment.md) are restated:**
  1. *A join request exists only when an invited person confirms a cluster.*
     (Was: "invitation required to even ask".)
  2. Explicit operator approval, always. (Unchanged.)
  3. The device code is not a credential; it only lets an invited person bind
     one public key to their invitation.
- **Engine API:**
  - New, anonymous + DPoP: `startDeviceEnrollment` (returns user code,
    verification URI, interval, expiry), `getDeviceEnrollment` (poll).
  - New, signed-in user: `createHostingRequest`, `listMyInvitations`,
    `confirmDevice(code, invitation)`, `listMySites`, `leaveSite`.
  - Operator: `decideHostingRequest`, `createInvitation(person, site)`;
    `approveSite` no longer takes a fingerprint.
  - Removed after migration: `requestEnrollment(activationKey, …)`.
- **Hub database** (forward-only migration): `people` (subject, issuer,
  verified email, name, last sign-in), `hosting_requests`,
  `device_enrollments` (code hash, public JWK, thumbprint, agent report,
  expiry, confirmed by), `site_contacts`; `invitations` gains `owner_sub` and
  loses `key_hash`.
- **Console:** any signed-in person gets a "My sites" area; operators keep the
  operator views. Every handler checks role and ownership. The authz matrix
  gains rows for the site-contact role.
- **Agent:** `join`/`run` no longer wait for a bundle Secret. They request a
  device code, log the URL and code, and poll. Values:
  `engine.site.enrollment.activationKeySecretRef` is removed; the hub URL and
  recovery key pin come from values (the downloaded snippet).
- **Recovery key pin:** now delivered by the hub over TLS to a signed-in
  person, as the bundle effectively was. TODO: decide whether to also show it
  to the operator to read out, or accept TLS + sign-in as the channel.
- **ADR-0013:** 4A/4B (copy-paste bundle, join links with a bundle in the URL
  fragment) are superseded; 4C becomes the main path; the wizard's last step
  becomes "sign in and enter this code".
- **Threat model:**
  - T-3 is rewritten: no bearer invitation exists. A rogue join needs the
    invited person's account *and* operator approval (and MFA, once CILogon is in place).
  - New: device-code phishing (an attacker's agent code entered by a real
    site admin). Mitigations: the confirm page shows what is asking (versions,
    source address, `kube-system` UID); short-lived single-use codes; the
    operator still approves.
  - New: a compromised site-contact account. Limited to their own site; can't
    approve; MFA once CILogon is in place.
- **Testing:** hub-e2e drives the flow with two Dex users (operator,
  researcher) through a real browser login; scenarios cover a wrong user
  confirming, an expired code, a code confirmed twice, and a contact trying
  operator actions.

## Addendum (2026-11-18): who may sign in

The project lead decided that inviting someone is what admits them: with
`engine.hub.signIn: invited` (the default), only operators, people with an open
invitation, site contacts, and people whose confirmed cluster awaits approval
can sign in; `open` admits anyone the identity provider authenticates (for the
public "ask to host" path). Invitations can be emailed over SMTP (`engine.hub.email`, off by default);
otherwise the operator gets the message to send. See docs/site-enrollment.md
"Sign-in".

## Open questions / TODO(verify)

- [ ] At CILogon integration: how MFA is requested and reported, and what to do for IdPs that can't assert it.
- [ ] Can an invitation be transferred to a different person (staff turnover before install)? Recommended: no; revoke and reissue.
- [ ] Sites whose admins have no usable identity: do we need option C after all?
- [ ] ADR-0013 5B (pre-approved invitations): still wanted with this flow?
- [ ] How CI confirms a device code without a browser (a Dex user via the CLI's device login is the likely answer).

## Links

- ADR-0005 (allocation verification at login: what CILogon/ACCESS release)
- RFC 8628 OAuth 2.0 Device Authorization Grant
- CILogon OIDC: <https://www.cilogon.org/oidc>
- REFEDS MFA profile: <https://refeds.org/profile/mfa>
- docs/site-enrollment.md, docs/security/threat-model.md T-3, T-11
