# ADR-0032: Sites can pin the image versions they run

- **Status:** Accepted (2026-12-01). Since [ADR-0034](0034-sites-own-templates.md) pins apply to the site's own templates too and may name any registry.
- **Date:** 2026-12-01
- **Deciders:** project lead
- **Related:** ADR-0019 (template catalog), ADR-0026 (allowed registries),
  ADR-0028 §1 (templates pinned by digest), ADR-0030,
  [threat model](../security/threat-model.md) T-1

## Context

Since ADR-0028 the hub's operators own the template catalog, each template
one image pinned by digest, and a site allows the registries or repositories
its images may come from. Within those repositories, though, the hub chose
the version: a compromised hub could name any digest of an allowed
repository, such as an old release with a known flaw. And a site that had
validated one version (for its security review, or because a newer one broke
something) had no way to keep running it.

## Decision

1. **A site may pin its own version of any repository**:
   `publicPool.sessions.imagePins`, a list of image references pinned by
   digest, from `allowedRegistries`, at most one per repository. A template
   image from a pinned repository runs as the pin, whatever version the hub's
   template names. The agent refuses to start with an invalid pin.
2. **`publicPool.sessions.pinnedOnly`** makes pins the only images the site
   runs. The hub can then choose nothing the site didn't, compromised or not;
   templates from other repositories aren't offered there.
3. **The admission fence enforces both**: a pod image from a pinned repository
   must be exactly the pin, and with `pinnedOnly` every image must be a pin.
4. **Differences are visible, not errors.** Sites report their pins in their
   offer. The hub console highlights, on the site's Apps tab and on the
   operators' Templates tab, each template a site runs at another version, and
   the session's status records both the image that ran and the hub's.

The hub's template stays the pool's default; pins are the site's override,
in the same spirit as allowed registries: the site's last word.

## Consequences

- At a `pinnedOnly` site, a compromised hub can't run any image version the
  site didn't choose (closing that part of threat model T-1).
- When an operator updates a template, sites that pin its repository keep
  their version until their admins change the pin; the console shows them.
- Tests: `imageref` `TestPins`; the agent's `TestImagePins`; the console's
  `TestSiteImagePins`; `deploy/k3s-local/fence.sh` (with a pin and
  `pinnedOnly` in `fence-values.yaml`) refuses the hub's version of a pinned
  repository, another version in an init container, and an unpinned image,
  on Kubernetes 1.31 and 1.35.
