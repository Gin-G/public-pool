#!/usr/bin/env bash
# Run Public Pool preflight against a local k3s (deploy/k3s-local/README.md).
#
# Prepares the cluster the way the chart will (CRDs, system namespace, identity
# map), then runs `public-pool-agent preflight`. Safe to re-run.
#
#   KUBECONFIG   default ~/.kube/k3s-local.yaml (never your current context)
#   EXTRA ARGS   passed to preflight, e.g. --output json, --check PF-NETPOL-ENFORCED
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/k3s-local.yaml}"
NS=public-pool

[[ -r "${KUBECONFIG}" ]] || { echo "no kubeconfig at ${KUBECONFIG}; see deploy/k3s-local/README.md step 2" >&2; exit 2; }
command -v go >/dev/null || { echo "go is required (see README)" >&2; exit 2; }

echo "==> target: $(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"
echo "==> CRDs"
if kubectl get crd sessions.public-pool.io >/dev/null 2>&1; then
  echo "already installed (left alone; the chart owns them after scenarios.sh)"
else
  kubectl apply -f "${REPO_ROOT}/engine/crds" -f "${REPO_ROOT}/product/crds"
fi
echo "==> system namespace and identity map"
kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "${NS}" create configmap identity-map \
  --from-file=map.yaml="${REPO_ROOT}/examples/identity-map.yaml" --dry-run=client -o yaml | kubectl apply -f -

echo "==> build"
(cd "${REPO_ROOT}" && go build -o bin/public-pool-agent ./cmd/public-pool-agent)
echo
exec "${REPO_ROOT}/bin/public-pool-agent" preflight --kubeconfig "${KUBECONFIG}" \
  --values "${HERE}/values.yaml" "$@"
