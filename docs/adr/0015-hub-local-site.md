# ADR-0015: The hub's own cluster joins with one approval

- **Status:** Accepted (2026-11-18, project lead: option 1).
- **Date:** 2026-11-18
- **Deciders:** project lead
- **Related:** ADR-0002, ADR-0014, docs/site-enrollment.md, threat model T-3

## Context

With `role: hub+site`, the hub and a site run in the same release on one
cluster. Under ADR-0014 that site joins like any other: the operator invites
themselves, enters the code the agent prints, and approves. All three steps are
the same person acting on a cluster they already control by installing the
chart. In practice the hub's cluster is "the hub", and every other cluster is
a spoke.

Constraints:

- **No auto-approval** (ADR-0002) stays: an operator approves every site.
- Works under GitOps (Argo CD renders with `helm template`), so the chart can't
  generate a random shared secret: `lookup` returns nothing there and the value
  would change on every sync.
- The hub has no Kubernetes API access (its ServiceAccount token isn't mounted).

## Options

1. **One approval for the hub's own cluster.** Skip the invitation and the
   code; keep the approval.
2. **Fully automatic.** The hub's cluster is a site from the first start.
3. **Unchanged.** Invitation, code, and approval, like every other cluster.

## Decision

**Option 1**, only for `role: hub+site`, and only while
`engine.site.localJoin` is true (the default). A hub on a cluster that
shouldn't be a site uses `role: hub`.

How the hub recognizes its own cluster:

1. The agent generates its key as usual and writes the key's fingerprint (RFC
   7638 thumbprint) and its site name to a Secret,
   `<release>-local-site`, in the system namespace. The admission fence lets
   the agent create only that Secret and its credential Secret.
2. The hub mounts that Secret read-only as an *optional* volume, so it starts
   before the Secret exists and sees it once the kubelet syncs it.
3. The agent calls `requestLocalEnrollment` on the agent listener with a DPoP
   proof signed by that key. The hub accepts only if the proof's key matches
   the fingerprint in the mounted file and the site name matches. Anything
   else gets the same 404 as any other refusal.
4. The result is an ordinary pending join request, marked **"this hub's own
   cluster"**. An operator approves or rejects it; the approver becomes the
   site's first contact.

Only someone who can write Secrets in the hub's namespace could plant a
fingerprint, and they already control the hub. The file holds no secret.

## Consequences

- Invariant 1 of docs/site-enrollment.md gains one exception: the hub's own
  cluster needs no invitation. Approval (invariant 2) is unchanged.
- New agent-listener operation `requestLocalEnrollment` (anonymous + DPoP, only
  answers when the hub has a local site configured). Idempotent per key: a
  rejected request stays rejected for that key; delete the credential Secret
  to ask again with a new key.
- A local join request has no invitation; it expires 7 days after it was made.
- Chart: `engine.site.localJoin` (default true); for `hub+site` the hub mounts
  the local-site Secret and the agent may create it.
- Threat model T-3: a planted fingerprint needs write access to Secrets in the
  hub's namespace, and an operator still approves.
- "Multiple hub operators": already supported by the `bootstrapOperators`
  list; adding and removing operators in the console is a separate, small
  feature. Several hubs sharing sites (federation) is out of scope.
