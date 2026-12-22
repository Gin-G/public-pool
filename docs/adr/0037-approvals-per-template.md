# ADR-0037: A site's admins approve people for specific templates and sizes

- **Status:** Accepted (project lead, 2026-12-21)
- **Date:** 2026-12-21
- **Deciders:** project lead
- **Related:** ADR-0017 (roles and site access), ADR-0021 (sizes), ADR-0022
  (limits), ADR-0030 (the hub can't widen access), ADR-0034 (sites own their
  templates), ADR-0036, threat model T-1

## Context

Until now access was per site: a site user could launch every template the
site offers, at every size. Limits (ADR-0022) cap how much someone runs, not
what.

The project lead (2026-12-21): "Users basically would get approval from site
owners for specific templates. So a yes this user can use VScode with 2 CPU
and 8GB of memory, no this user can not run steam, etc." The same decision
drops the dataset, environment-profile and allocation designs (ADR-0036 §4).

## Decision

1. **An approval is a person, a site, a template and a size**
   (`engine.template_approvals`). `*` stands for every template, or every
   size, including ones added later. A size is a name; what it holds (2 CPU,
   8 GB) is the site's definition of it.
2. **Default deny.** A site user with nothing approved can sign in, see the
   site and ask. Existing site users got `*`/`*` in the migration, so nobody
   lost access; their site's admins can narrow it.
3. **Only the site's admins approve.** Pool operators can still make someone a
   site user or a site admin (ADR-0017), and decline requests, but can't
   approve a template. An operator who needs to can make themselves a site
   admin, unless a site admin removed them; that is audited and visible on
   the site's page.
4. **Site admins launch anything at their site**, and need no approvals. So do
   pool operators by default, unless a site admin removed them (unchanged
   from ADR-0017).
5. **People ask for one template at one size.** The form lists what active
   sites offer. Approving gives exactly that. This shows every signed-in
   person which templates and sizes each site offers.
6. **The hub enforces it at launch**, whatever the launch pages sent, and again
   under the launch lock. Narrowing someone's approvals, or removing them,
   takes the same lock and stops the sessions no longer covered, so a launch
   racing the change is refused or stopped.
7. **Approvals go when what they were for goes.** Losing the site role deletes
   them, and being added back starts with none. Deleting a console template
   deletes its approvals and requests, so another template of the same name
   doesn't inherit them. A site admin who is made a site user keeps only the
   approvals they had as one, if any.

## Options considered

- **Per template only, with limits for the size.** Simpler to tick, but limits
  are per person and site, so "small VS Code, large notebook" can't be said.
- **Named groups or tiers of apps.** Less ticking for a large site. It can be
  added later on the same table; wildcards cover the common cases now.
- **In the site's chart values, enforced by the agent.** The strongest: a
  compromised hub couldn't widen it. But every approval would be a
  `helm upgrade` at the site. See the open question.

## Consequences

- The site page's Access tab has a table of apps by sizes for each person.
  My sites has the form to ask. The launch pages show only what is approved.
- Internal API: `resolveWebSession` also returns `launchApps`.
  `createWorkOrder` answers 403 for anything not approved.
- **What it doesn't do:** the agent doesn't check approvals. A compromised hub
  could launch a template the site offers for someone who isn't approved for
  it. It still needs that person's fresh sign-in and can't go past the
  site's own `allowUsers`, `denyUsers`, `requiredClaimValues`, templates,
  sizes and caps (ADR-0030). Threat model T-1 says so.
- Editing a console template (its image, say) keeps its approvals.

## Open questions

- [ ] Should a site be able to enforce approvals itself, for example with
  template rules in `engine.site.policy`?
- [ ] Should approvals expire?
- [ ] Should approvals come from an identity provider's group claims?
