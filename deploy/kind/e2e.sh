#!/usr/bin/env bash
# Public Pool Phase 1 end-to-end test on kind: one hub + two sites.
#
# It follows ONLY install/docs/quickstart.md, times every step against the budget, and
# writes timings to $RP_E2E_OUT (JSON). Topology:
#   rp-hub      role: hub   (Dex as generic OIDC provider, bundled deps)
#   rp-site-a   role: site  (direct ingress)
#   rp-site-b   role: site  (hubTunnel: no inbound access, simulates NAT)
#
# Enrollment is NOT bypassed: per site, the test invites a Dex site-admin user,
# that user confirms the agent's join code at the hub's /join page, and the
# operator approves each join request explicitly, exactly as humans would
# (ADR-0014).
#
# Modes:
#   (default)   dry run: print the plan and exit 0. Used in Phase 0.
#   RP_E2E=1    run for real. Steps not implemented yet exit 2 with
#               "not implemented in Phase 0".
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
CHART="${REPO_ROOT}/charts/public-pool"
NS=public-pool
RP_E2E="${RP_E2E:-0}"
RP_E2E_OUT="${RP_E2E_OUT:-${HERE}/e2e-timings.json}"
DEX_CHART_VERSION="0.26.0"     # dex/dex; TODO(verify) bump
WORK="${RP_E2E_WORK:-$(mktemp -d)}"
CLIENT_SECRET="${RP_E2E_CLIENT_SECRET:-e2e-not-a-secret}"

# Budget per quickstart step, in seconds (install/docs/quickstart.md "Time budget").
# Step 1 (CILogon registration) is replaced by Dex in CI.
declare -A BUDGET=(
  [0-prereqs]=900 [2-dns-tls]=1800 [3-dataset-identity]=2700 [4-values]=1800
  [5-preflight]=900 [6-install]=900 [7-enroll]=900 [8-first-session]=900
)
TOTAL_BUDGET=11700   # 3h15m hands-on

declare -A TOOK=()
step_order=()

not_implemented() { echo "NOT IMPLEMENTED in Phase 0: $*" >&2; exit 2; }

run_step() {
  local name="$1"; shift
  step_order+=("${name}")
  echo "==> ${name} (budget ${BUDGET[$name]}s)"
  if [[ "${RP_E2E}" != "1" ]]; then
    echo "    dry run: $*"
    TOOK[$name]=0
    return 0
  fi
  local start end
  start=$(date +%s)
  "$@"
  end=$(date +%s)
  TOOK[$name]=$((end - start))
  echo "    took ${TOOK[$name]}s"
  if (( TOOK[$name] > BUDGET[$name] )); then
    echo "    OVER BUDGET" >&2
  fi
}

ctx() { echo "kind-$1"; }

write_timings() {
  local total=0 first=1
  {
    echo '{'
    echo '  "steps": {'
    for s in "${step_order[@]}"; do
      total=$((total + TOOK[$s]))
      [[ $first -eq 1 ]] || echo ','
      printf '    "%s": {"seconds": %d, "budget": %d}' "$s" "${TOOK[$s]}" "${BUDGET[$s]}"
      first=0
    done
    echo
    echo '  },'
    printf '  "totalSeconds": %d,\n  "totalBudget": %d,\n  "dryRun": %s\n' \
      "$total" "$TOTAL_BUDGET" "$([[ "${RP_E2E}" == 1 ]] && echo false || echo true)"
    echo '}'
  } > "${RP_E2E_OUT}"
  echo "timings written to ${RP_E2E_OUT}"
  if [[ "${RP_E2E}" == "1" ]] && (( total > TOTAL_BUDGET )); then
    echo "total ${total}s exceeds budget ${TOTAL_BUDGET}s" >&2
    return 1
  fi
}

# TODO(Phase 1): derive OPERATOR_SUB from the Dex static operator user (Dex encodes sub from user ID + connector).
subst() { sed -e "s/HUB_DOMAIN/${HUB_DOMAIN}/g" -e "s/SITE_DOMAIN/${SITE_DOMAIN:-}/g" -e "s/OPERATOR_SUB/${OPERATOR_SUB:-e2e-operator}/g" "$1"; }

# --- steps -------------------------------------------------------------------

s0_prereqs() {
  for t in kind kubectl helm docker; do command -v "$t" >/dev/null || { echo "missing $t" >&2; exit 1; }; done
  cd "${HERE}"   # kind extraMounts use paths relative to here (./sample-data)
  kind create cluster --config kind-hub.yaml
  kind create cluster --config kind-site-a.yaml
  kind create cluster --config kind-site-b.yaml
  local hub_ip site_ip
  hub_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' rp-hub-control-plane)
  site_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' rp-site-a-control-plane)
  # TODO(verify): nip.io (public wildcard DNS) availability in CI; alternative is CoreDNS rewrites.
  export HUB_DOMAIN="${hub_ip}.nip.io" SITE_DOMAIN="${site_ip}.nip.io"
  for c in rp-hub rp-site-a rp-site-b; do kubectl --context "$(ctx $c)" get storageclass; done
}

s2_dns_tls() {
  # Bundled cert-manager via values-fresh.yaml on the hub; a self-signed ClusterIssuer
  # is created here because the chart never creates cluster-scoped issuers.
  not_implemented "create public-pool-selfsigned ClusterIssuer on rp-hub and rp-site-a; export hub CA as ConfigMap hub-ca on each site"
}

s3_dataset_identity() {
  for c in rp-site-a rp-site-b; do
    kubectl --context "$(ctx $c)" create namespace "${NS}" --dry-run=client -o yaml | kubectl --context "$(ctx $c)" apply -f -
    # OpenBao's unseal key (ADR-0023).
    kubectl --context "$(ctx $c)" -n "${NS}" get secret rp-openbao-unseal >/dev/null 2>&1 \
      || kubectl --context "$(ctx $c)" -n "${NS}" create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32)
    # Map the Dex test user (sub depends on Dex's sub encoding; TODO(verify)).
    kubectl --context "$(ctx $c)" -n "${NS}" create configmap identity-map \
      --from-file=map.yaml="${REPO_ROOT}/examples/identity-map.yaml" --dry-run=client -o yaml \
      | kubectl --context "$(ctx $c)" apply -f -
  done
}

s4_values() {
  # Quickstart step 4: offline recovery key; only the public half goes on the cluster.
  # TODO(Phase 1): `public-pool recovery-key init` exists only as a stub today.
  public-pool recovery-key init --out "${WORK}/recovery" --no-passphrase   # CI only; humans use a passphrase
  kubectl --context "$(ctx rp-hub)" -n "${NS}" create configmap public-pool-recovery-key \
    --from-file=recovery.pub="${WORK}/recovery/recovery.pub"
  subst values-hub.yaml    > ${WORK}/rp-values-hub.yaml
  subst values-site-a.yaml > ${WORK}/rp-values-site-a.yaml
  subst values-site-b.yaml > ${WORK}/rp-values-site-b.yaml
  subst dex-values.yaml    > ${WORK}/rp-dex-values.yaml
}

s5_preflight() {
  for c in rp-site-a rp-site-b; do
    helm template rp "${CHART}" -n "${NS}" -f "${WORK}/rp-values-${c#rp-}.yaml" \
      --show-only templates/site/preflight-job.yaml | kubectl --context "$(ctx $c)" -n "${NS}" apply -f -
  done
  not_implemented "wait for preflight Jobs and assert all checks pass"
}

s6_install() {
  helm dependency build "${CHART}"
  helm repo add dex https://charts.dexidp.io >/dev/null
  helm --kube-context "$(ctx rp-hub)" upgrade --install dex dex/dex --version "${DEX_CHART_VERSION}" \
    -n dex --create-namespace -f ${WORK}/rp-dex-values.yaml \
    --set "envVars[0].name=RP_E2E_CLIENT_SECRET" --set-string "envVars[0].value=${CLIENT_SECRET}"
  kubectl --context "$(ctx rp-hub)" create namespace "${NS}" --dry-run=client -o yaml | kubectl --context "$(ctx rp-hub)" apply -f -
  kubectl --context "$(ctx rp-hub)" -n "${NS}" get secret rp-openbao-unseal >/dev/null 2>&1 \
    || kubectl --context "$(ctx rp-hub)" -n "${NS}" create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32)
  kubectl --context "$(ctx rp-hub)" -n "${NS}" create secret generic hub-oidc \
    --from-literal=client-id=public-pool --from-literal=client-secret="${CLIENT_SECRET}" \
    --dry-run=client -o yaml | kubectl --context "$(ctx rp-hub)" apply -f -
  helm --kube-context "$(ctx rp-hub)" upgrade --install rp "${CHART}" -n "${NS}" \
    -f "${CHART}/examples/fresh-kind.yaml" -f "${CHART}/values-fresh.yaml" -f ${WORK}/rp-values-hub.yaml
  for c in rp-site-a rp-site-b; do
    helm --kube-context "$(ctx $c)" upgrade --install rp "${CHART}" -n "${NS}" -f "${WORK}/rp-values-${c#rp-}.yaml"
  done
  not_implemented "wait for hub and agents to become ready"
}

s7_enroll() {
  # Explicit invitation, confirmation, and approval per site. No bypass, no
  # auto-approve. Done in the hub console (the operator CLI is not built yet).
  for site in kind-site-a kind-site-b; do
    echo "console (operator): invite the Dex site-admin user for site ${site}"
    echo "kubectl --context $(ctx rp-${site#kind-}) -n ${NS} logs deploy/rp-public-pool-agent | grep code"
    echo "console (site admin): /join, enter the code, check kube-system UID, confirm"
    echo "console (operator): approve the join request for ${site}"
  done
  not_implemented "drive the hub console with two Dex users (operator, site admin) through a browser login"
}

s8_first_session() {
  not_implemented "log in via Dex, find kind-sample-a, launch terminal + code-server on each site, assert id/ls output, stop"
}

cleanup() {
  [[ "${RP_E2E}" == "1" && "${RP_E2E_KEEP:-0}" != "1" ]] || return 0
  for c in rp-hub rp-site-a rp-site-b; do kind delete cluster --name "$c" || true; done
}

main() {
  cd "${HERE}"
  export HUB_DOMAIN="${HUB_DOMAIN:-hub.invalid}" SITE_DOMAIN="${SITE_DOMAIN:-site.invalid}"
  trap 'write_timings || true; cleanup' EXIT
  run_step 0-prereqs          s0_prereqs
  run_step 2-dns-tls          s2_dns_tls
  run_step 3-dataset-identity s3_dataset_identity
  run_step 4-values           s4_values
  run_step 5-preflight        s5_preflight
  run_step 6-install          s6_install
  run_step 7-enroll           s7_enroll
  run_step 8-first-session    s8_first_session
}

main "$@"
