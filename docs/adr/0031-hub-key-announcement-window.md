# ADR-0031: A new hub key waits a week at every site

- **Status:** Accepted (2026-12-01)
- **Date:** 2026-12-01
- **Deciders:** project lead
- **Related:** ADR-0012 (credential lifecycle: "announced 7d ahead"),
  ADR-0023 §3 (signed orders), ADR-0027 §5 (key retirement),
  [threat model](../security/threat-model.md) T-1

## Context

Sites trust the hub's work-order key they pinned at enrollment, and each
later version that an already-trusted version endorses. The key lives in
OpenBao and can't be copied, but anyone in control of the hub can ask
OpenBao to sign. Until now a site trusted an endorsed key **at once**, so an
attacker with the hub could have OpenBao endorse a key they generated
themselves, and keep signing orders with it after the operator revoked the
hub's OpenBao role. Revoking the role wouldn't end the compromise; every site
would have to join again.

ADR-0012 planned the fix: announce a new key ahead of use, so there's time to
see and stop one nobody planned.

## Decision

1. **A site trusts a newly endorsed hub key only after the announcement
   window, 7 days**, counted from when **that site first saw it** (its own
   clock, recorded in its credential Secret, so no hub can backdate it).
   Until then the key is *pending*: orders signed by it are refused with a
   message saying when it will be accepted.
2. **A pending key the hub stops publishing is dropped.** An operator who
   recovers a compromised hub within the window cancels the attacker's key by
   rebuilding the hub, which publishes only its own key versions. Every site
   then forgets the key without ever having trusted it.
3. **The hub signs each site's orders with the newest key that site trusts.**
   Sites report the keys they trust, and those pending, in their offer. A
   routine rotation therefore never interrupts launches: the hub keeps signing
   with the previous version at each site until that site's window ends. A
   site that was offline catches up on its own schedule. An older agent that
   doesn't report gets the current version, as before. The hub publishes its
   newest 3 versions (was 2), so the version still in use stays published
   while the newest waits.
4. **Announcements are visible**, independently of the hub:
   - the agent logs a warning for every new announcement, with when it will be
     trusted, and exposes `public_pool_agent_hub_keys_pending`, so the
     site's own monitoring can alert on an announcement nobody planned;
   - the hub console shows each site's pending keys on its page, and flags in
     red, on the page and on the operators' Pool tab, any pending key the
     hub's OpenBao doesn't hold: someone signed an endorsement with the hub's
     key.
5. At most 3 keys wait at a site at once, so a flood of endorsements can't
   grow its state without bound.

ADR-0012's other rule, "at most one new key per 15 days", is not adopted: it
would let an attacker's announcement block the operator's own rotation, and
the window plus visibility already bound what an announcement can do.

## Consequences

- A compromised hub can no longer outlive the revocation of its OpenBao role
  by endorsing a key of its own, provided the operator recovers it within 7
  days. Sites' monitoring and the console show the announcement during that
  time.
- After the window, the attacker's key is trusted like any other. Revoking it
  then needs the offline recovery key's statements (ADR-0012), which aren't
  built yet; until they are, the response is the one documented today (sites
  join again).
- A new site trusts the keys it's given at enrollment immediately (the join is
  confirmed by a person and approved by an operator). A compromised hub can
  give a site joining during the compromise its own key.
- `openbao.keyRotationPeriod` (default 7 days) and the window are about the
  same, so most of the time one key is pending at every site; that is normal,
  and the console shows it plainly.
- Tests: `orderjws` `TestAnnouncementWindow` (including a stolen-key
  endorsement withdrawn in time) and `TestMaxPending`; the hub-and-agent test
  in `engine/hub/tunnel` rotates the hub key and checks launches keep running,
  signed by the old key during the window and the new one after;
  `console` `TestForeignHubKey`.
