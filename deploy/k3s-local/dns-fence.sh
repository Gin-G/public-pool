#!/usr/bin/env bash
# The hub's sessions DNS records fence on real API servers (ADR-0029 §6).
#
# For each Kubernetes version, starts a throwaway k3s API server in a
# container (no nodes), installs a DNSEndpoint CRD with ExternalDNS's schema,
# applies the chart's hub ServiceAccount, Role and fence rendered with
# dns-values.yaml, then as the hub's ServiceAccount:
#   1. runs the real reconciler (engine/hub/dnsrecords TestLiveFence): create,
#      steady state, a site leaving and one joining, all admitted;
#   2. tries every record a stolen hub token might write (dns-fence-test.py):
#      all must be refused, by the fence or by RBAC;
#   3. removes the fence's binding: a record pointed elsewhere is then
#      admitted (so it was the fence, not something else, refusing it).
# Exits non-zero on any failure.
#
#   VERSIONS   k3s images to test (default: the oldest supported, 1.31, and a current one)
#   RUNTIME    docker or podman (default: docker)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
VERSIONS="${VERSIONS:-v1.31.4-k3s1 v1.35.8-k3s1}"
RUNTIME="${RUNTIME:-docker}"
C="pp-dns-fence-k3s-$$"   # so that several can run at once
WORK="$(mktemp -d)"
trap '"${RUNTIME}" rm -f "${C}" >/dev/null 2>&1 || true; rm -rf "${WORK}"' EXIT

cd "${REPO_ROOT}"
helm template pp charts/public-pool -n public-pool \
  -f charts/public-pool/examples/single-node.yaml -f "${HERE}/dns-values.yaml" \
  --set namespaces.system=public-pool > "${WORK}/all.yaml"
python3 - "${WORK}/all.yaml" "${WORK}" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
out = [{"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "public-pool"}}]
for d in docs:
    n = d["metadata"]["name"]
    if (d["kind"] == "ServiceAccount" and n.endswith("-hub")) or n.endswith("-dns-records") or n.endswith("-dns-fence"):
        out.append(d)
    if d["kind"] == "ConfigMap" and n.endswith("-hub-config"):
        open(sys.argv[2] + "/hub.yaml", "w").write(d["data"]["hub.yaml"])
assert len(out) == 6, [d["metadata"]["name"] for d in out]
yaml.safe_dump_all(out, open(sys.argv[2] + "/apply.yaml", "w"))
PY

for v in ${VERSIONS}; do
  echo "== Kubernetes ${v}"
  "${RUNTIME}" rm -f "${C}" >/dev/null 2>&1 || true
  "${RUNTIME}" run -d --privileged --name "${C}" -p 127.0.0.1::6443 "docker.io/rancher/k3s:${v}" server --disable-agent \
    --disable=traefik,servicelb,metrics-server,coredns,local-storage >/dev/null
  for _ in $(seq 1 60); do "${RUNTIME}" exec "${C}" kubectl get --raw /readyz >/dev/null 2>&1 && break; sleep 2; done
  "${RUNTIME}" exec -i "${C}" kubectl apply -f - < "${HERE}/testdata/dnsendpoint-crd.yaml" >/dev/null
  "${RUNTIME}" exec "${C}" kubectl wait --for=condition=Established crd/dnsendpoints.externaldns.k8s.io >/dev/null
  "${RUNTIME}" exec -i "${C}" kubectl apply -f - < "${WORK}/apply.yaml" >/dev/null
  sleep 5   # the API server loads the policy

  port="$("${RUNTIME}" port "${C}" 6443/tcp | head -1 | sed 's/.*://')"
  token="$("${RUNTIME}" exec "${C}" kubectl create token pp-public-pool-hub -n public-pool --duration=600s)"
  "${RUNTIME}" exec "${C}" cat /etc/rancher/k3s/k3s.yaml | python3 -c '
import sys, yaml
k = yaml.safe_load(sys.stdin)
k["users"][0]["user"] = {"token": sys.argv[1]}
k["clusters"][0]["cluster"]["server"] = "https://127.0.0.1:" + sys.argv[2]
print(yaml.safe_dump(k))' "${token}" "${port}" > "${WORK}/hub.kubeconfig"
  PP_DNS_KUBECONFIG="${WORK}/hub.kubeconfig" PP_DNS_VALUES="${WORK}/hub.yaml" \
    go test -count=1 -run TestLiveFence -v ./engine/hub/dnsrecords/ | grep -E '^(--- |ok|FAIL)' \
    || { echo "FAIL the hub's own records"; exit 1; }
  echo "ok   the reconciler's records are admitted"
  python3 "${HERE}/dns-fence-test.py" "${C}" "${RUNTIME}"

  "${RUNTIME}" exec "${C}" kubectl delete validatingadmissionpolicybinding pp-public-pool-hub-dns-fence >/dev/null
  sleep 3
  python3 - "${C}" "${RUNTIME}" <<'PY' || { echo "FAIL without the fence, the hijack is still refused: the test proves nothing"; exit 1; }
import subprocess, sys, yaml
o = {"apiVersion": "externaldns.k8s.io/v1alpha1", "kind": "DNSEndpoint",
     "metadata": {"name": "pp-public-pool-hub-sessions-x", "namespace": "public-pool",
                  "labels": {"public-pool.io/sessions-record": "x"}},
     "spec": {"endpoints": [{"dnsName": "pool.home.example.org", "recordType": "A", "targets": ["203.0.113.7"]}]}}
p = subprocess.run([sys.argv[2], "exec", "-i", sys.argv[1], "kubectl",
                    "--as=system:serviceaccount:public-pool:pp-public-pool-hub",
                    "create", "--dry-run=server", "-f", "-"], input=yaml.safe_dump(o), capture_output=True, text=True)
sys.exit(p.returncode)
PY
  echo "ok   without the fence's binding, a hijack is admitted: the fence is what refuses it"
done
echo "dns-fence: all passed"
