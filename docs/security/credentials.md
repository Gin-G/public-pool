# Credential inventory

> Decisions behind this page: [ADR-0012](../adr/0012-credential-lifecycle.md) and
> [ADR-0023](../adr/0023-security-hardening.md), which put every signing key in
> OpenBao. Rows marked **(design)** are not built yet.
> Every credential in Public Pool must have a row here before it ships. A
> credential with no row is a bug.

**Principle: no long-lived static secrets.** Everything that can renew itself
does, in the background, on a schedule. A stolen credential is useful only for a
short, bounded time and in a narrow scope. Manual action is reserved for a
compromise.

Two questions for every row: **how long is it good for?** and **what can it do?**
Short lifetimes cap the first. Scope, the site's veto, and quotas cap the second.

## Inventory

| # | Credential | Held by | Issued by | Lifetime (default / hard max) | Renewal | If stolen, the holder can… | Revocation |
|---|---|---|---|---|---|---|---|
| C1 | Invitation: bound to one person (OIDC subject) and one site name; not a secret (ADR-0014) | Hub; shown only to its owner under My sites | Pool operator, in the console (approve a hosting request, or invite by email/subject) | 72h / 7d (`engine.hub.enrollment.invitationTTL`), single-use | none | nothing by itself: using it needs the invited person's login (C7) to confirm a join code, and the operator's approval | `revokeInvitation`; expiry; spent when a cluster's code is confirmed with it |
| C1a | Join code (device code, e.g. `WDJB-MJHT`) | Site agent log; the site admin reads it | Hub (`startDeviceEnrollment`, DPoP-signed, rate-limited) | 10m, single-use; stored hashed | agent requests a new one with the same key | nothing by itself: only an invited, signed-in person can confirm it, binding that agent's key to their invitation; the join request still needs the operator's approval | expiry; single use |
| C2 | Site key (Ed25519), an OpenBao Transit key, `exportable=false` | The site's OpenBao; the agent can only ask it to sign | OpenBao (bundled setup, or the admin for an external OpenBao) | `openbao.keyRotationPeriod` (168h) | automatic: OpenBao rotates, the agent registers the new version (`rotateSiteKey`, proofs by old and new), old one kept 10m | sign as that site **only while it can reach that OpenBao as the agent**; the key itself can't be copied | `revokeSite`; revoke the agent's OpenBao role. (design) two-holder freeze |
| C3 | ~~Site access token~~ | — | — | — | — | Superseded by ADR-0023: every request carries a DPoP proof signed in OpenBao (C2); there is no bearer token to steal. | — |
| C4 | Hub work-order signing key (Ed25519), an OpenBao Transit key, `exportable=false` | The hub's OpenBao; the hub can only ask it to sign | OpenBao | `openbao.keyRotationPeriod` (168h) | automatic: OpenBao rotates; each new version is endorsed by the one before, and each site trusts it 7 days after first seeing it, meanwhile getting orders signed with the version it trusts (`getHubKeys`, ADR-0031) | while inside the hub with its OpenBao access: sign orders, but a launch also needs the person's own recent ID token (C19), which the site verifies; stop orders need only C4 | revoke the hub's OpenBao role. (design) recovery statement (C5), `hubTrust.distrust` |
| C5 | Recovery key | Pool operator, **offline** | Pool operator (made with `openssl`; `public-pool recovery-key init` is a stub) | no expiry | manual, rare | override the hub's key set: the most powerful credential, which is why it never touches the hub | re-pin at every site (`engine.site.hubTrust.recoveryKeyFingerprint`) |
| C6 | Work order (compact JWS) | Hub → site, in transit; stored signed in the hub DB | Hub (signed with C4 when created) | 5m, single-use | none | start **that one** session at **that one** site, once | expiry; the agent's replay cache; the hub fails orders not picked up in 5m |
| C7 | Portal login session (cookie) | The person's browser | Hub after OIDC login | 8h absolute, 1h idle / 12h | re-login | act as that user: launch sessions within their quotas and allocations | logout; expiry; operator disables user |
| C8 | Operator fresh login | Operator's browser/CLI | Hub | ≤ 15m-old login required for approve, revoke, rotate | re-login | (needs C7 of an operator **and** a recent login) | expiry |
| C9 | Session sign-in code | The person's browser, once (redirect from the console to the sessions host) | Hub console, only for the session's owner, bound to their console login and the proxy's state cookie (ADR-0023) | 60s, single-use; stored hashed | none | nothing in another browser: it only works with the state cookie of the browser that asked | single use; expiry |
| C10 | Session route cookie (`__Secure-pp_s_<route>`) | The person's browser | Hub session proxy | 8h, and never beyond the console login (C7) that opened it | none (open the session again) | use that one session, while its owner's console login lasts | console logout or expiry; session stop; loss of site access |
| C11 | Auth proxy cookie key (design: the auth proxy isn't built) | Site agent → auth proxies | Site agent | 1d / 7d | automatic, 2 keys kept | forge cookies for sessions at that site | rotation; site redeploy |
| C12 | Hub-internal identity | Hub pods | Kubernetes (projected ServiceAccount token) | 1h | automatic (kubelet) | call internal operations, but only from inside the hub namespace (internal listener is never exposed) | Kubernetes |
| C13 | TLS certificates (portal, agent host, session hosts) | Ingress/Gateway | cert-manager or the site's own PKI | issuer policy | automatic (cert-manager); preflight alerts at 14d left | impersonate a host, if DNS/routing is also controlled | issuer revocation; rotation |
| C14 | Hub database credential | Hub pods, as a file (never an environment variable, ADR-0028 §6) | External Secrets/OpenBao, the Postgres operator, or the admin | per backend | automatic where the backend supports it (TODO(verify)); else manual | read/write the hub database (no mount details or UIDs are stored there) | backend rotation |
| C15 | OIDC client secret | Hub (Secret), as a file (never an environment variable, ADR-0028 §6) | The identity provider, at client registration | set by the provider | manual; prefer `private_key_jwt` (TODO(verify)) | run a phishing login flow that looks like ours; cannot log in as users | rotate at CILogon |
| C16 | Registry pull secrets | Site (Secrets, by reference) | Site admin / site secrets backend | site policy | site's own process (External Secrets recommended) | site-local data access; **never** sent to the hub | site-local |
| C17 | OpenBao static unseal key (bundled mode) | Kubernetes Secret `openbao.bundled.unsealKeySecret`, mounted only into the OpenBao pod | The admin (`openssl rand 32`) | no expiry | manual (`previous_key` rotation) | with the OpenBao volume too: decrypt OpenBao's storage, so all keys in it | rotate; for production use `openbao.mode: external` with an HSM or KMS seal |
| C18 | OpenBao login token | Hub / agent, in memory | OpenBao, for the pod's projected ServiceAccount token (audience `openbao.tokenAudience`; Kubernetes or JWT auth) | 1h | automatic (re-login) | ask OpenBao to sign with that one key (policy: `sign` and reading public keys only; no export, config or rotate) | expiry; revoke the auth role |
| C20 | Kubernetes API token of the agent, preflight and hub | Those pods, as a projected file | Kubernetes (TokenRequest, bound to the pod) | 10 min | automatic (kubelet, at 80%) | agent/preflight: only what the agent does, fenced to session-shaped objects in its own namespaces (threat model T-12); hub: TokenReview, and with `sessionRecords` its own sessions DNS records, fenced to their exact shape (T-4a) | expiry; deleting the pod; the default automounted token, which some clusters extend to a year, isn't mounted (ADR-0028 §2) |
| C21 | Hub replica certificate (ADR-0038): self-signed, trusted by its fingerprint in the hub's database | Each hub process, in memory | Itself, at start | the process | restart | open any session's stream through the replica that holds its site's tunnel, from where the peers port is reachable | the replica's row in `engine.hub_replicas`: gone 30s after it stops |
| C19 | The user's ID token, inside launch orders | Hub DB: with the console login, and inside a launch order's signed copy while it is queued (≤ 5 minutes); then in the order the site holds | The identity provider | the provider's ID token lifetime (TODO(verify) for CILogon) | the person signs in again | with the hub's key (C4): launch for that person at their sites until it expires. Its audience is the hub's client, so it opens nothing else | expiry (the hub blanks it then); logout deletes the login's copy; an order's copy is wiped when it leaves `queued` (ADR-0027) |

## How the pieces limit a bad day

| Scenario | Ceiling on damage | How fast it's cut off |
|---|---|---|
| A work order or session link leaks (logs, proxy, screenshot) | One session, already started or about to | ≤ 5 minutes; single use |
| Someone's laptop is compromised | That person's own sessions and quotas | Login expiry (≤ 8h) or operator disables the user immediately |
| A site's agent key is copied | Acts as that site: pull its orders, publish its catalog. No launches, no other sites | Minutes (two-holder detection freezes the site), at most 7 days (rotation) |
| The hub's database is copied or written | No valid orders: they must be signed in OpenBao. People's settings files (ADR-0039) can be read or changed; they aren't for secrets. ID tokens in it (C19) are useless without C4 | Rotate the database credential |
| The hub pod is compromised | Launches only for people whose recent sign-in it holds (C19), at sites that map them, prebaked templates only, within quotas; stop any session. The signing key can't be taken away (OpenBao) | Revoke the hub's OpenBao role. (design) recovery statement and `distrust` |
| The recovery key is stolen | Worst case: needs re-pinning at every site | Every site re-pins the new recovery key (`engine.site.hubTrust.recoveryKeyFingerprint`); this is why it stays offline |

## Resource limits are the other half

Lifetimes cap *how long* a credential works. What it can *consume* is capped
separately, by these layers:

- **Site flavors and quotas:** a session can only request flavors the site offers (`engine.site.capacity.flavors`), within a per-person pod-count `ResourceQuota` (`maxSessionsPerUser`). Sessions end at the idle timeout and longest run (ADR-0033).
- **Who may use how much:** whether a user may use GPUs or large flavors at all, and how much, is set by the hub's limits per person, site and size (ADR-0022), and by the site itself: `allowUsers`, or claims the identity provider must assert (`requiredClaimValues`, ADR-0030).
- **The site's veto:** every order is re-checked at the site against local policy before anything is created.

## Rules for adding a credential

1. Add a row here with lifetime, hard max, renewal, scope, and revocation.
2. Enforce the hard max in code. Values may shorten but never raise it.
3. Prefer proof of possession (key-bound) over bearer.
4. Secrets in values are references only (`existingSecret`, `*Ref`), never inline.
5. Log issuance and use to the audit log. Never log the credential itself.
