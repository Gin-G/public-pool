# ADR-0020: Readable session namespaces, and the owner's email at sites

- **Status:** Accepted (2026-11-19). Choice by the project lead: the hub
  sends every site the owner's email with each session, and nothing else
  about the person.
- **Date:** 2026-11-19
- **Deciders:** project lead
- **Related:** ADR-0004 (identity mapping), ADR-0016 (sessions), ADR-0017
  (people and roles), docs/identity-mapping.md

## Context

Session namespaces were named `<prefix><hash of the OIDC subject>`. A site
admin answering "`jdoe@example.org` is having trouble" had no way to find that
person's workloads with `kubectl` short of decoding hashes. Sites using
automatic uids also named people `rp<uid>`. Sites knew only an opaque
subject, so a misbehaving session had no contact attached.

## Decision

- **The hub sends the owner's email** in every session work order
  (`payload.owner.email`), and nothing else: no name, no other claims. The
  project lead's reasoning is that sites need a direct contact when a
  workload misbehaves.
- **Namespaces are named after the person's account at the site:**
  `<prefix><username>`, e.g. `rp-s-jdoe`.
  - With a static map, the username is the site's real account.
  - With automatic uids, it comes from the email's local part
    (`jdoe@example.org` becomes `jdoe`; a clash becomes `jdoe2`; names that
    would shadow system accounts, such as `root` or `jovyan`, are never
    used). Someone allocated before emails were sent keeps their uid and gets
    a readable name on their next launch. A settled name never changes.
- **Every session namespace carries:**
  - labels `public-pool.io/user=<username>` and `public-pool.io/owner=<id>`
    (a short hash of the subject, used to check ownership);
  - annotations `public-pool.io/email`, `subject`, `username` and `uid`.

  So `kubectl get ns -l public-pool.io/user=jdoe` finds a person's
  namespace, and `kubectl get ns rp-s-jdoe -o yaml` shows who they are.
- **Someone else's namespace is never reused.** If the readable name belongs
  to a different owner, the owner id is appended (`rp-s-jdoe-1a2b3c4d5e6f`).
  A stop order only deletes in the owner's own namespaces: those carrying
  their owner label, and their old hash-named one.

## Consequences

- Every site in the pool sees the email of everyone who launches there.
  That's the intended trade: contact over minimal disclosure. A per-site
  opt-in remains possible later if the pool's policy changes.
- Namespaces created before this keep their hash names; their sessions stop
  normally, and new sessions go to the readable namespace.
- The agent can't update namespaces (RBAC), so labels and annotations are
  set when a namespace is created. A changed email shows up only in new
  namespaces.
