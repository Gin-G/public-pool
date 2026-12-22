---
name: chart-change
description: Change the Helm chart in charts/public-pool: its values, schema, admission policy, RBAC, CRD copies or examples, and the guides that describe them. Use whenever a change touches any of them.
---

# Changes to the chart

One change, one commit: chart, code, guides and docs together. Run `check`
with `chart go docs`; Go tests read the chart's `values.yaml` and CRD copies.

- **CRDs:** edit `engine/crds/` or `product/crds/`, then copy the file over
  `charts/public-pool/files/crds/`. A test fails if they differ.
- **Values:** `values.yaml`, `values.schema.json`, `docs/chart-values.md`
  and, if code reads them, `engine/config` or `product/config`.
- **Admission policy, RBAC, session pods:** the `session-pod-change` skill.
- **Guides are for people installing a release.** Say what they need to know in
  the guide itself; they shouldn't have to read an ADR to follow a step.
- Something a pool or site must do to upgrade (a renamed value, a changed
  default) goes in the commit message, for the release notes.
