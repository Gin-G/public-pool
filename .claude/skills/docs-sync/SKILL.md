---
name: docs-sync
description: Bring docs, ADR index, specs, guides, AGENTS.md and the Claude Code skills, agents and hooks in line with a code change in the same commit. Use after changing behavior, values, endpoints, migrations, metrics, RBAC or session pods, and before committing.
---

# Docs sync

A change isn't done while a doc says something it made untrue (`AGENTS.md`,
"Keeping docs current").

1. List the change: `git status --short` and `git diff HEAD --stat`.
2. Walk the checklist in `AGENTS.md` item by item against that diff. For each
   that applies, open the doc and fix it.
3. Search for what you changed: the old name, default, error
   text, value key and ADR number. Docs repeat facts, so expect several hits:

   ```bash
   git grep --untracked -n -i 'old thing'
   ```

4. Update "Implementation status vs. docs" in `AGENTS.md`: remove entries that
   are now built, add ones that are now known gaps.
5. **Do the same for the agent tooling.** Read the skills and agents in
   `.claude/` that touch what you changed, and fix every name, path, command,
   step and claim that is no longer true. Other agents follow them without
   checking. New recurring work gets a skill. Keep the tables in `AGENTS.md`
   ("Working with Claude Code") the same as the directories.
6. Run the `check` skill with `docs`, plus `specs python` if an API changed.
   It fails on tooling that names a missing file, but not on wrong words.

Wording:

- Say what the code does now. Mark anything unbuilt **(design)**, and any
  unverified claim about another system `TODO(verify)`.
- The person who launches a session is a **user**. The identity provider is
  "your OIDC provider". Research Pool terms (researcher, CILogon, ACCESS,
  dataset-first flows) belong only in old ADRs (ADR-0036).
- Datasets, environment profiles, allocations, batch jobs, LDAP or account-API
  mapping, and Coder or Open OnDemand backends are out: don't mention them as
  planned (ADR-0036).
- Names use `pp`/`PP_`. `rp`/`RP_` belongs only in ADRs before 0036 and
  applied migrations.
- Don't rewrite accepted ADRs. Supersede or amend them, and update their
  status and the index row.
- Guides live in `docs/`; see the `chart-change` skill.
