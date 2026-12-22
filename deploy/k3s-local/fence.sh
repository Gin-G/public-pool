#!/usr/bin/env bash
# The agent's admission fence on real API servers (ADR-0028 §2).
#
# For each Kubernetes version, starts a throwaway k3s API server in a
# container (no nodes: nothing runs, admission is all we need), applies the
# chart's site RBAC and fence rendered with fence-values.yaml, then as the
# agent's ServiceAccount:
#   1. creates exactly what the agent creates for a session (written by
#      product/sessions/native TestFenceFixtures): all must be admitted;
#   2. tries every variation that escapes (fence-test.py): all must be refused;
#   3. runs preflight's PF-POD-SECURITY and PF-ADMISSION-FENCE: both Pass;
#   4. removes the fence's binding: PF-ADMISSION-FENCE must Fail.
# Exits non-zero on any failure.
#
#   VERSIONS   k3s images to test (default: the oldest supported, 1.31, and a current one)
#   RUNTIME    docker or podman (default: docker)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
VERSIONS="${VERSIONS:-v1.31.4-k3s1 v1.35.8-k3s1}"
RUNTIME="${RUNTIME:-docker}"
C="pp-fence-k3s-$$"   # so that several can run at once, e.g. one per version
WORK="$(mktemp -d)"
trap '"${RUNTIME}" rm -f "${C}" >/dev/null 2>&1 || true; rm -rf "${WORK}"' EXIT

cd "${REPO_ROOT}"
TEST_IMAGE="$(python3 -c 'import sys,yaml; print(yaml.safe_load(open(sys.argv[1]))["preflight"]["testImage"])' charts/public-pool/values.yaml)"

echo "== fixtures: what the agent creates"
mkdir -p "${WORK}/fixtures"
PP_FENCE_FIXTURES="${WORK}/fixtures" go test -count=1 -run TestFenceFixtures ./product/sessions/native/ >/dev/null
CGO_ENABLED=0 go build -o "${WORK}/agent" ./cmd/public-pool-agent

helm template pp charts/public-pool -n public-pool \
  -f charts/public-pool/examples/existing-generic.yaml -f "${HERE}/fence-values.yaml" > "${WORK}/all.yaml"
python3 - "${WORK}/all.yaml" "${WORK}" <<'EOF'
import sys, yaml
keep = {"ServiceAccount", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding",
        "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"}
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
out = [{"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "public-pool"}}]
out += [d for d in docs if d["kind"] in keep]
yaml.safe_dump_all(out, open(sys.argv[2] + "/apply.yaml", "w"))
for d in docs:
    if d["kind"] == "ConfigMap" and d["metadata"]["name"].endswith("agent-config"):
        open(sys.argv[2] + "/values.yaml", "w").write(d["data"]["values.yaml"])
EOF

for v in ${VERSIONS}; do
  echo "== Kubernetes ${v}"
  "${RUNTIME}" rm -f "${C}" >/dev/null 2>&1 || true
  "${RUNTIME}" run -d --privileged --name "${C}" "docker.io/rancher/k3s:${v}" server --disable-agent \
    --disable=traefik,servicelb,metrics-server,coredns,local-storage >/dev/null
  for _ in $(seq 1 60); do "${RUNTIME}" exec "${C}" kubectl get --raw /readyz >/dev/null 2>&1 && break; sleep 2; done
  "${RUNTIME}" exec -i "${C}" kubectl apply -f - < "${WORK}/apply.yaml" >/dev/null
  sleep 5   # the API server loads the policy
  python3 "${HERE}/fence-test.py" "${WORK}/fixtures" "${TEST_IMAGE}" "${C}"

  # Preflight, as the agent: both security checks pass, then the fence check
  # fails once the fence is unbound.
  token="$("${RUNTIME}" exec "${C}" kubectl create token pp-public-pool-agent -n public-pool --duration=600s)"
  "${RUNTIME}" exec "${C}" cat /etc/rancher/k3s/k3s.yaml | python3 -c 'import sys,yaml; k=yaml.safe_load(sys.stdin); k["users"][0]["user"]={"token":sys.argv[1]}; print(yaml.safe_dump(k))' "${token}" > "${WORK}/agent.kubeconfig"
  for f in agent agent.kubeconfig values.yaml; do "${RUNTIME}" cp "${WORK}/${f}" "${C}:/${f}"; done
  pf() { "${RUNTIME}" exec "${C}" /agent preflight --kubeconfig=/agent.kubeconfig --values=/values.yaml \
    --namespace=public-pool --session-cluster-role=pp-public-pool-session "$@" 2>&1; }
  out="$(pf --check PF-POD-SECURITY --check PF-ADMISSION-FENCE)"
  grep -Eq 'PF-POD-SECURITY +Gating +Pass' <<<"${out}" && grep -Eq 'PF-ADMISSION-FENCE +Gating +Pass' <<<"${out}" \
    || { echo "${out}"; echo "FAIL preflight security checks"; exit 1; }
  echo "ok   preflight: PF-POD-SECURITY and PF-ADMISSION-FENCE pass"
  "${RUNTIME}" exec "${C}" kubectl delete validatingadmissionpolicybinding pp-public-pool-agent-fence >/dev/null
  sleep 3
  out="$(pf --check PF-ADMISSION-FENCE || true)"
  grep -Eq 'PF-ADMISSION-FENCE +Gating +Fail +NotEnforced' <<<"${out}" \
    || { echo "${out}"; echo "FAIL PF-ADMISSION-FENCE passed without the fence"; exit 1; }
  echo "ok   preflight: PF-ADMISSION-FENCE fails without the fence (the site runs no sessions)"
done
echo "fence: all passed"
