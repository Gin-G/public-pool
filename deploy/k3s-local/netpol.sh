#!/usr/bin/env bash
# PF-NETPOL-ENFORCED against a k3s with and without NetworkPolicy enforcement
# (deploy/k3s-local/README.md "Network policy: the failing case").
#
#   netpol.sh on    k3s enforces policies (the default): the check must pass
#   netpol.sh off   k3s runs with disable-network-policy: the check must fail
#
# Each mode runs the check twice, with platform.networkPolicy.enabled true and
# false. It is Gating both times (ADR-0026): a failure degrades the site, and a
# Degraded site runs no sessions.
#
#   KUBECONFIG   default ~/.kube/k3s-local.yaml
set -uo pipefail

MODE="${1:-}"
[[ "${MODE}" == on || "${MODE}" == off ]] || { echo "usage: $0 on|off" >&2; exit 2; }

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/k3s-local.yaml}"
BIN="${REPO_ROOT}/bin/public-pool-agent"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
failures=0

pass() { echo "  PASS  $*"; }
fail() { echo "  FAIL  $*"; failures=$((failures + 1)); }

# field FILE CHECK-ID KEY  -> value of KEY for that condition ("phase" for the phase)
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

[[ -r "${KUBECONFIG}" ]] || { echo "no kubeconfig at ${KUBECONFIG}" >&2; exit 2; }
echo "target: $(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')  mode: ${MODE}"
(cd "${REPO_ROOT}" && go build -o bin/public-pool-agent ./cmd/public-pool-agent) || exit 2

if [[ "${MODE}" == on ]]; then
  want_status=True want_reason=Enforced want_gating_phase=Ready
else
  want_status=False want_reason=NotEnforced want_gating_phase=Degraded
fi

for enabled in true false; do
  # Always Gating (ADR-0026): a site whose NetworkPolicy isn't enforced runs no sessions.
  sev=Gating phase="${want_gating_phase}"
  echo; echo "== platform.networkPolicy.enabled=${enabled}"
  printf 'platform:\n  networkPolicy:\n    enabled: %s\n' "${enabled}" >"${WORK}/np.yaml"
  out="${WORK}/np-${enabled}.json"
  start=${SECONDS}
  "${BIN}" preflight --kubeconfig "${KUBECONFIG}" --values "${HERE}/values.yaml" --values "${WORK}/np.yaml" \
    --check PF-NETPOL-ENFORCED --output json >"${out}" 2>"${out}.err"
  rc=$?
  echo "  ($((SECONDS - start))s) $(field "${out}" PF-NETPOL-ENFORCED message)"
  expect "${out}" PF-NETPOL-ENFORCED severity "${sev}"
  expect "${out}" PF-NETPOL-ENFORCED status "${want_status}"
  expect "${out}" PF-NETPOL-ENFORCED reason "${want_reason}"
  expect "${out}" phase - "${phase}"
  # Network policy is never Blocking, so the CLI exits 0 either way.
  [[ "${rc}" == 0 ]] && pass "exit code 0" || fail "exit code ${rc}, want 0 ($(head -c 300 "${out}.err"))"
done

echo; echo "== cleanup"
sleep 5
live="$(kubectl get ns -l public-pool.io/component=preflight -o jsonpath='{range .items[*]}{.status.phase}{"\n"}{end}' | grep -vc Terminating)"
[[ "${live}" == 0 ]] && pass "no live preflight namespaces" || fail "${live} preflight namespaces left behind"

echo
if (( failures > 0 )); then echo "${failures} FAILED"; exit 1; fi
echo "netpol ${MODE}: all passed"
