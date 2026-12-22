#!/usr/bin/env bash
# Public Pool scenario tests on a local k3s (deploy/k3s-local/README.md).
#
# Installs the chart as a site and asserts what works so far, including the
# failure paths. Every scenario prints PASS or FAIL; the script exits non-zero
# if any failed.
#
#   S1  chart installs as hub+site (CRDs, least-privilege RBAC, admission fence, config, Job)
#   S2  preflight as the chart's preflight ServiceAccount: Ready, least privilege verified
#   S3  admission fence: the agent identity cannot escape session namespaces
#   S4  failure paths: bad identity map, missing storage/ingress class, skipped dependency
#   S5  in-cluster preflight Job (needs the agent image imported into k3s; see README)
#   S6  no leftover test namespaces
#
#   KUBECONFIG   default ~/.kube/k3s-local.yaml
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/k3s-local.yaml}"
NS=public-pool
REL=pp
FULL=pp-public-pool
AGENT_SA=system:serviceaccount:${NS}:${FULL}-agent
BIN="${REPO_ROOT}/bin/public-pool-agent"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
failures=0

pass() { echo "  PASS  $*"; }
fail() { echo "  FAIL  $*"; failures=$((failures + 1)); }
section() { echo; echo "== $*"; }

# field FILE CHECK-ID KEY  -> value of KEY for that condition in a JSON report
field() {
  python3 - "$@" <<'PY'
import json, sys
path, check, key = sys.argv[1:4]
rep = json.load(open(path))
if check == "phase":
    print(rep["phase"]); sys.exit()
for c in rep["conditions"]:
    if c["type"] == check:
        print(c.get(key, "")); sys.exit()
print("<absent>")
PY
}

expect() { # expect FILE CHECK KEY WANT
  local got; got="$(field "$1" "$2" "$3")"
  if [[ "${got}" == "$4" ]]; then pass "$2 ${3}=${4}"; else fail "$2 ${3}=${got}, want $4"; fi
}

preflight() { # preflight OUT [args...]; records exit code in OUT.rc
  local out="$1"; shift
  "${BIN}" preflight "$@" --output json >"${out}" 2>"${out}.err"
  echo $? >"${out}.rc"
}

expect_rc() {
  local got; got="$(cat "$1.rc")"
  if [[ "${got}" == "$2" ]]; then pass "exit code ${2}"; else fail "exit code ${got}, want $2 ($(head -c 300 "$1.err"))"; fi
}

[[ -r "${KUBECONFIG}" ]] || { echo "no kubeconfig at ${KUBECONFIG}" >&2; exit 2; }
echo "target: $(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
(cd "${REPO_ROOT}" && go build -o bin/public-pool-agent ./cmd/public-pool-agent) || exit 2

#################################################################################
section "S1 chart install"
# CRDs applied by hand earlier (preflight.sh) aren't owned by Helm; let the chart take them over.
for crd in $(kubectl get crd -o name | grep public-pool.io); do
  if [[ "$(kubectl get "${crd}" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')" != "Helm" ]]; then
    kubectl delete "${crd}" >/dev/null && echo "  (removed unmanaged ${crd})"
  fi
done
kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
kubectl -n "${NS}" create configmap identity-map --from-file=map.yaml="${REPO_ROOT}/examples/identity-map.yaml" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
if helm upgrade --install "${REL}" "${REPO_ROOT}/charts/public-pool" -n "${NS}" \
     -f "${HERE}/values.yaml" --wait=false >"${WORK}/helm.log" 2>&1; then
  pass "helm upgrade --install"
else
  fail "helm install: $(tail -3 "${WORK}/helm.log")"
fi
n=$(kubectl get crd -l app.kubernetes.io/managed-by=Helm -o name | grep -c public-pool.io)
[[ "${n}" == 5 ]] && pass "5 CRDs installed by the chart" || fail "${n} chart-owned CRDs, want 5"
kubectl wait --for=condition=Established crd -l app.kubernetes.io/instance=${REL} --timeout=60s >/dev/null && pass "CRDs established" || fail "CRDs not established"
kubectl get validatingadmissionpolicy "${FULL}-agent-fence" >/dev/null 2>&1 && pass "admission fence present" || fail "admission fence missing"
kubectl -n "${NS}" get configmap "${FULL}-agent-config" -o jsonpath='{.data.values\.yaml}' >"${WORK}/agent-values.yaml"
grep -q "sessionClusterRole: ${FULL}-session" "${WORK}/agent-values.yaml" && pass "agent config carries the session role" || fail "agent config incomplete"

#################################################################################
section "S2 preflight as the chart's preflight ServiceAccount"
sa_kubeconfig() { # sa_kubeconfig SA FILE
  local token; token="$(kubectl -n "${NS}" create token "$1" --duration 15m)"
  kubectl config view --raw --minify >"$2"
  local user; user="$(kubectl --kubeconfig "$2" config view -o jsonpath='{.users[0].name}')"
  kubectl --kubeconfig "$2" config unset "users.${user}" >/dev/null
  kubectl --kubeconfig "$2" config set-credentials sa --token="${token}" >/dev/null
  kubectl --kubeconfig "$2" config set-context --current --user=sa >/dev/null
}
sa_kubeconfig "${FULL}-preflight" "${WORK}/preflight-sa.kubeconfig"
preflight "${WORK}/s2.json" --kubeconfig "${WORK}/preflight-sa.kubeconfig" --values "${WORK}/agent-values.yaml" --namespace "${NS}"
expect "${WORK}/s2.json" phase - Ready
expect "${WORK}/s2.json" PF-RBAC reason LeastPrivilege
for c in PF-K8S-VERSION PF-CRDS PF-STORAGE-PROVISION PF-INGRESS-CLASS PF-NETPOL-ENFORCED PF-IDMAP-LOAD; do
  expect "${WORK}/s2.json" "${c}" status True
done
expect_rc "${WORK}/s2.json" 0

#################################################################################
section "S3 admission fence (as the agent ServiceAccount)"
sa_kubeconfig "${FULL}-agent" "${WORK}/agent-sa.kubeconfig"
ak() { kubectl --kubeconfig "${WORK}/agent-sa.kubeconfig" "$@"; }
denied() { # denied DESCRIPTION WANT-IN-MESSAGE CMD...  (proves WHICH layer denied it)
  local d="$1" want="$2"; shift 2
  if out="$("$@" 2>&1)"; then fail "${d}: was allowed"
  elif grep -q -- "${want}" <<<"${out}"; then pass "${d}: denied by ${want}"
  else fail "${d}: denied, but not by '${want}': ${out}"; fi
}
allowed() {
  local d="$1"; shift
  if out="$("$@" 2>&1)"; then pass "${d}: allowed"; else fail "${d}: ${out}"; fi
}
rb() { # rb NAMESPACE CLUSTERROLE [SUBJECT] -> RoleBinding manifest (default subject: the agent itself)
  cat <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: { name: pp-fence-test, namespace: $1 }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: $2 }
subjects: [${3:-"{ kind: ServiceAccount, name: ${FULL}-agent, namespace: ${NS} }"}]
YAML
}
sessionns() { # sessionns NAME [PSS-LEVEL] -> a namespace labelled as the agent's own (ADR-0026)
  cat <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: $1
  labels: { public-pool.io/sessions: "true", pod-security.kubernetes.io/enforce: ${2:-restricted} }
YAML
}
FENCE="ValidatingAdmissionPolicy"   # denial from the admission fence
RBAC="cannot "                       # denial from RBAC ("... cannot create resource ...")
allowed "create namespace pp-s-fence-test"        ak create --dry-run=server -f - < <(sessionns pp-s-fence-test)
denied  "create namespace not-a-session"           "${FENCE}" ak create namespace not-a-session --dry-run=server
denied  "create an unlabelled pp-s- namespace"     "${FENCE}" ak create namespace pp-s-plain --dry-run=server
denied  "create a baseline session namespace"      "${FENCE}" ak create --dry-run=server -f - < <(sessionns pp-s-baseline baseline)
denied  "delete namespace ${NS}"                    "${FENCE}" ak delete namespace "${NS}" --dry-run=server
# A prefixed namespace someone else made is out of the agent's reach (ADR-0026).
kubectl create namespace pp-s-not-the-agents >/dev/null 2>&1
denied  "delete someone else's pp-s- namespace"    "${FENCE}" ak delete namespace pp-s-not-the-agents --dry-run=server
denied  "bind in someone else's pp-s- namespace"   "${FENCE}" ak create --dry-run=server -f - < <(rb pp-s-not-the-agents "${FULL}-session")
kubectl delete namespace pp-s-not-the-agents --wait=false >/dev/null 2>&1
denied  "bind session role in kube-system"          "${FENCE}" ak create --dry-run=server -f - < <(rb kube-system "${FULL}-session")
denied  "create pod in default"                     "${RBAC}"  ak run fence-test -n default --image=busybox --restart=Never --dry-run=server
denied  "read secrets in kube-system"               "${RBAC}"  ak get secrets -n kube-system
denied  "create a Secret other than its credential" "${FENCE}" ak -n "${NS}" create secret generic not-the-credential --from-literal=x=y --dry-run=server
denied  "create a Secret in kube-system"            "${RBAC}"  ak -n kube-system create secret generic x --from-literal=x=y --dry-run=server
denied  "read the hub's OIDC client secret"         "${RBAC}"  ak -n "${NS}" get secret hub-oidc
# Real (not dry-run) round trip through the allowed path, then clean up.
if ak create -f - < <(sessionns pp-s-fence-test) >/dev/null 2>&1 && ak create -f - < <(rb pp-s-fence-test "${FULL}-session") >/dev/null 2>&1; then
  sleep 2
  allowed "create pod inside its own session namespace" ak run fence-test -n pp-s-fence-test --image=busybox --restart=Never --dry-run=server
  # Even inside its own namespace, it can bind only the session role, only to itself.
  denied "bind cluster-admin in its own session namespace" "not currently held" ak create --dry-run=server -f - < <(rb pp-s-fence-test cluster-admin)
  denied "bind the session role to system:authenticated" "${FENCE}" ak create --dry-run=server -f - < <(rb pp-s-fence-test "${FULL}-session" "{ kind: Group, name: 'system:authenticated', apiGroup: rbac.authorization.k8s.io }")
  denied "bind the session role to another ServiceAccount" "${FENCE}" ak create --dry-run=server -f - < <(rb pp-s-fence-test "${FULL}-session" "{ kind: ServiceAccount, name: default, namespace: kube-system }")
else
  fail "could not set up pp-s-fence-test through the allowed path"
fi
ak delete namespace pp-s-fence-test --wait=false >/dev/null 2>&1

#################################################################################
section "S4 failure paths (admin CLI)"
# 4a: invalid identity map -> blocking failure, exit 1
kubectl -n "${NS}" create configmap identity-map --from-literal=map.yaml="$(printf 'apiVersion: public-pool.io/v1alpha1\nkind: StaticIdentityMap\nversion: bad\nusers: [{sub: x, username: root, uid: 0, gid: 0}]\n')" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null
preflight "${WORK}/s4a.json" --kubeconfig "${KUBECONFIG}" --values "${HERE}/values.yaml" --check PF-IDMAP-LOAD
expect "${WORK}/s4a.json" PF-IDMAP-LOAD reason Invalid
expect "${WORK}/s4a.json" phase - NotReady
expect_rc "${WORK}/s4a.json" 1
kubectl -n "${NS}" create configmap identity-map --from-file=map.yaml="${REPO_ROOT}/examples/identity-map.yaml" \
  --dry-run=client -o yaml | kubectl apply -f - >/dev/null

# 4b: storage and ingress classes that don't exist -> gating failures, dependent skipped, exit 0
cat >"${WORK}/broken.yaml" <<'YAML'
platform:
  storage: { classes: { default: no-such-class } }
  ingress: { className: no-such-ingress }
YAML
preflight "${WORK}/s4b.json" --kubeconfig "${KUBECONFIG}" --values "${HERE}/values.yaml" --values "${WORK}/broken.yaml" \
  --check PF-STORAGE-PROVISION --check PF-INGRESS-CLASS
expect "${WORK}/s4b.json" PF-STORAGE-CLASS reason NotFound
expect "${WORK}/s4b.json" PF-STORAGE-PROVISION reason DependencyNotPassed
expect "${WORK}/s4b.json" PF-INGRESS-CLASS reason NotFound
expect "${WORK}/s4b.json" phase - Degraded
expect_rc "${WORK}/s4b.json" 0

# 4c: skipping a blocking check skips its dependents and blocks the site
preflight "${WORK}/s4c.json" --kubeconfig "${KUBECONFIG}" --values "${HERE}/values.yaml" --skip PF-K8S-VERSION --check PF-CRDS
expect "${WORK}/s4c.json" PF-K8S-VERSION reason SkippedByAdmin
expect "${WORK}/s4c.json" PF-CRDS reason DependencyNotPassed
expect_rc "${WORK}/s4c.json" 1

# 4d: no explicit cluster -> refuses to run
if env -u KUBECONFIG "${BIN}" preflight --values "${HERE}/values.yaml" >/dev/null 2>&1; then
  fail "ran without an explicit cluster"
else
  pass "refuses to run without an explicit cluster"
fi

#################################################################################
section "S5 in-cluster preflight Job"
# The Job's name ends in a hash of its spec (a changed image or config gets a new Job); find it by label.
job="$(kubectl -n "${NS}" get job -l app.kubernetes.io/component=preflight,app.kubernetes.io/instance="${REL}" \
  --sort-by=.metadata.creationTimestamp -o name | tail -1)"
image="$(kubectl -n "${NS}" get "${job}" -o jsonpath='{.spec.template.spec.containers[0].image}')"
if kubectl wait -n "${NS}" --for=condition=complete "${job}" --timeout=180s >/dev/null 2>&1; then
  kubectl -n "${NS}" logs "${job}" >"${WORK}/s5.json"
  expect "${WORK}/s5.json" phase - Ready
  expect "${WORK}/s5.json" PF-RBAC reason LeastPrivilege
else
  reason="$(kubectl -n "${NS}" get pods -l app.kubernetes.io/component=preflight -o jsonpath='{.items[0].status.containerStatuses[0].state.waiting.reason}' 2>/dev/null)"
  if [[ "${reason}" == ErrImagePull || "${reason}" == ImagePullBackOff ]]; then
    echo "  SKIP  image ${image} is not in k3s yet; see README 'Agent image', then re-run"
  else
    fail "preflight Job did not complete (${reason:-unknown}); kubectl -n ${NS} logs ${job}"
  fi
fi

#################################################################################
section "S6 cleanup"
sleep 5
left="$(kubectl get ns -l public-pool.io/component=preflight -o name | wc -l)"
terminating="$(kubectl get ns -l public-pool.io/component=preflight -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -vc Terminating)"
[[ "${terminating}" == 0 ]] && pass "no live preflight namespaces (${left} still terminating)" || fail "${terminating} preflight namespaces left behind"

echo
if (( failures > 0 )); then echo "${failures} FAILED"; exit 1; fi
echo "all scenarios passed"
