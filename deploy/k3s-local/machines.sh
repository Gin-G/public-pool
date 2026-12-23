#!/usr/bin/env bash
# Machines on a real cluster (ADR-0041).
#
# Starts a throwaway k3s node in a container, applies the chart's machine
# (machines-values.yaml: a small stand-in, no GPU), then, holding only the
# agent's own ServiceAccount, runs product/sessions/native TestMachineLive:
# launch, a second person is refused, stop, the next person gets a new pod;
# and the agent can change nothing about the machine but on and off. Last, it
# checks that the machine's screen serves noVNC.
# It doesn't test Steam, a GPU, or NetworkPolicies through the tunnel.
#
#   K3S      k3s version (default: a current one)
#   RUNTIME  docker or podman (default: docker)
# Uses Go if it's installed, else a container.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
RUNTIME="${RUNTIME:-docker}"
K3S="${K3S:-v1.35.8-k3s1}"
C="pp-machines-k3s-$$"
WORK="$(mktemp -d)"
trap '"${RUNTIME}" rm -fv "${C}" >/dev/null 2>&1 || true; rm -rf "${WORK}"' EXIT
k() { "${RUNTIME}" exec -i "${C}" kubectl "$@"; }

echo "== start k3s ${K3S}, build the test"
"${RUNTIME}" run -d --privileged --name "${C}" -p 127.0.0.1::6443 "docker.io/rancher/k3s:${K3S}" server \
  --disable=traefik,servicelb,metrics-server,local-storage,coredns --tls-san=127.0.0.1 >/dev/null
cd "${REPO_ROOT}"
if command -v go >/dev/null; then
  CGO_ENABLED=0 go test -c -o "${WORK}/native.test" ./product/sessions/native
else
  "${RUNTIME}" run --rm -v "${REPO_ROOT}:/src:ro" -v "${WORK}:/out" -v public-pool-check-go:/cache -w /src --user "$(id -u)" \
    -e CGO_ENABLED=0 -e GOMODCACHE=/cache/mod -e GOCACHE=/tmp/build -e GOFLAGS=-buildvcs=false \
    "docker.io/library/golang:$(awk '$1 == "go" {split($2, v, "."); print v[1] "." v[2]}' go.mod)" \
    go test -c -o /out/native.test ./product/sessions/native
fi

# Without the bundled dependencies, which this doesn't use and needn't fetch.
cp -r charts/public-pool "${WORK}/chart"
rm -rf "${WORK}/chart/charts" "${WORK}/chart/Chart.lock"
python3 -c 'import sys,yaml; p=sys.argv[1]; d=yaml.safe_load(open(p)); d.pop("dependencies", None); yaml.safe_dump(d, open(p, "w"))' "${WORK}/chart/Chart.yaml"
helm template pp "${WORK}/chart" -n public-pool --kube-version "${K3S%%-*}" \
  -f charts/public-pool/examples/existing-generic.yaml -f "${HERE}/machines-values.yaml" > "${WORK}/all.yaml"
python3 - "${WORK}/all.yaml" > "${WORK}/apply.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
ns = {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "public-pool"}}
mine = [d for d in docs if (d["kind"] == "Namespace" and d["metadata"]["name"] == "public-pool-machines")
        or d["metadata"].get("namespace") == "public-pool-machines"]
sa = [d for d in docs if d["kind"] == "ServiceAccount" and d["metadata"]["name"].endswith("-agent")]
# All the agent may do cluster-wide, too: nothing else it holds may help.
sa += [d for d in docs if d["kind"] in ("ClusterRole", "ClusterRoleBinding") and d["metadata"]["name"].startswith("pp-public-pool-")]
assert any(d["kind"] == "ServiceAccount" for d in sa) and any(d["kind"] == "StatefulSet" and "replicas" not in d["spec"] for d in mine)
# The cluster has no storage of its own: a volume for the machine's claim.
pv = {"apiVersion": "v1", "kind": "PersistentVolume", "metadata": {"name": "games"},
      "spec": {"capacity": {"storage": "1Gi"}, "accessModes": ["ReadWriteOnce"], "storageClassName": "test",
               "hostPath": {"path": "/games", "type": "DirectoryOrCreate"}}}
print(yaml.safe_dump_all([ns, pv] + sa + mine))
PY
for _ in $(seq 1 60); do k get nodes 2>/dev/null | grep -q ' Ready' && break; sleep 2; done
k apply -f - < "${WORK}/apply.yaml"

SA="$(python3 -c 'import sys,yaml; print(next(d["metadata"]["name"] for d in yaml.safe_load_all(open(sys.argv[1])) if d["kind"]=="ServiceAccount"))' "${WORK}/apply.yaml")"
cat > "${WORK}/kubeconfig" <<KC
apiVersion: v1
kind: Config
current-context: a
clusters: [{ name: a, cluster: { server: "https://$("${RUNTIME}" port "${C}" 6443/tcp | head -n1)", insecure-skip-tls-verify: true } }]
contexts: [{ name: a, context: { cluster: a, user: a } }]
users: [{ name: a, user: { token: "$(k -n public-pool create token "${SA}")" } }]
KC

echo "== a machine's life, as ${SA}"
if ! PP_MACHINES_KUBECONFIG="${WORK}/kubeconfig" "${WORK}/native.test" -test.v -test.run '^TestMachineLive$'; then
  k -n public-pool-machines get pods,pvc; k -n public-pool-machines get events; exit 1
fi

echo "== its screen"
k -n public-pool-machines scale statefulset machine-stand-in --replicas=1
k -n public-pool-machines wait --for=create --timeout=30s pod/machine-stand-in-0
k -n public-pool-machines wait --for=condition=Ready --timeout=60s pod/machine-stand-in-0
k -n public-pool-machines exec machine-stand-in-0 -c screen -- python3 -c '
import base64, os, socket, urllib.request
page = urllib.request.urlopen("http://127.0.0.1:6080/vnc.html").read()
assert b"noVNC" in page, page[:200]
s = socket.create_connection(("127.0.0.1", 6080), 10)
s.sendall(b"GET /websockify HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + base64.b64encode(os.urandom(16)) + b"\r\n\r\n")
got = b""
while b"RFB 003" not in got:
    more = s.recv(4096)
    assert more, got
    got += more
print("noVNC is served, and its WebSocket reaches the machine")'
echo "PASS machines"
