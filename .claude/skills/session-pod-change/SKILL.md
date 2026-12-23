---
name: session-pod-change
description: Change what the site agent creates in a cluster (session pods, Services, NetworkPolicies, quotas, namespaces, RoleBindings) or the admission fence that mirrors it. Use for any edit to product/sessions/native, engine/netguard, or charts/public-pool/templates/site/admission-policy.yaml and rbac.yaml.
---

# Changing session pods or the fence

The fence (a ValidatingAdmissionPolicy) allows exactly what the agent creates,
so a stolen agent token can do no more (ADR-0028 §2). If the two drift, either
every launch is refused or the fence has a hole. They change together.

Something that needs privileges isn't a session pod: see machines (ADR-0041).

1. Read `product/sessions/native/native.go` (`pod`, `ensureNamespace`,
   `networkPolicy`), `charts/public-pool/templates/site/admission-policy.yaml`,
   and the invariants in `AGENTS.md`.
2. Decide whether the change may be made at all. Stop and ask the user if it
   would loosen Pod Security `restricted`, add a volume type other than
   emptyDir, mount a token, open a private range, or let a hub order choose
   any of these. That needs an accepted ADR.
3. Make the agent change, with a test in `native_test.go`.
4. Make the smallest matching fence change. Pin exact values where the agent
   uses one; don't widen "to be safe".
5. In `deploy/k3s-local/fence-test.py`, add the escapes your change could
   allow, each of which must be refused. If the agent now creates a new shape, add it to
   `fence_fixtures_test.go`.
6. If the agent's reach grew, update `rbac.yaml` and `threat-model.md` (T-5, T-12).
7. Run `check` with `go chart`, then `deploy/k3s-local/fence.sh`. It starts
   throwaway k3s API servers in Docker and needs Go installed. If you can't
   run it, tell the user it still has to be run.
8. Chart files: see the `chart-change` skill.
