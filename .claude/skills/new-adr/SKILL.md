---
name: new-adr
description: Write or amend an architecture decision record for Public Pool. Use when a change adds or alters an invariant, a trust boundary, a payload, a default that users notice, or when the user asks to record a decision.
---

# New ADR

1. Check it isn't decided already: read the index in `docs/adr/README.md` and
   grep `docs/adr/` for the topic. Invariants in `AGENTS.md` change only
   through a new ADR.
2. Take the next number and copy `docs/adr/0000-template.md` to
   `docs/adr/NNNN-short-slug.md`.
3. Fill it in. Give real options with honest downsides. Under Consequences,
   say what it does to the threat model, the chart's values, the admission
   fence and installed pools.
4. **Status is Proposed.** Only the project lead accepts an ADR; write Accepted
   only when they have said so, with the date, and quote what they said.
5. If it replaces another, set that one's status to "Superseded by ADR-NNNN"
   (or name the section) and update both rows in the index.
6. Add or change the invariant in `AGENTS.md` if there is one, and in any
   skill or agent in `.claude/` that relies on the old rule, and list
   anything not built under "Implementation status vs. docs".
7. Run the `check` skill with `docs`.
