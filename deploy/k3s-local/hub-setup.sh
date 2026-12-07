#!/usr/bin/env bash
# Stand up Public Pool as hub+site on the local k3s (deploy/k3s-local/README.md).
# Safe to re-run: every step is create-or-update. No sudo needed.
#
#   1. local image registry (localhost:5000) and the hub + agent images
#   2. a private CA and a certificate for *.k3s.localhost  (.pki/, gitignored)
#   3. CoreDNS: *.k3s.localhost inside the cluster -> Traefik, like your browser
#   4. CloudNativePG operator (the hub's Postgres)
#   5. Dex (the identity provider standing in for CILogon) and its client secret,
#      and Mailpit (catches the hub's invitation emails; https://mail.k3s.localhost)
#   6. a stand-in recovery key (dev only; real pools use `public-pool recovery-key init`)
#   7. the chart, as hub+site
#
#   KUBECONFIG   default ~/.kube/k3s-local.yaml
#   SKIP_BUILD=1 reuse the images already in the registry
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/k3s-local.yaml}"
NS=public-pool
REL=rp
PKI="${HERE}/.pki"
CNPG_CHART_VERSION=0.29.2   # operator 1.30.2
HOSTS=(pool.k3s.localhost pool-agents.k3s.localhost dex.k3s.localhost mail.k3s.localhost "*.k3s.localhost")   # * = session hosts

step() { echo; echo "== $*"; }
apply() { kubectl apply -f - >/dev/null; }

[[ -r "${KUBECONFIG}" ]] || { echo "no kubeconfig at ${KUBECONFIG}" >&2; exit 2; }
echo "target: $(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')"

step "1. registry and images"
kubectl apply -f "${HERE}/registry.yaml" >/dev/null
kubectl -n rp-dev-registry rollout status deploy/registry --timeout=120s >/dev/null
if [[ "${SKIP_BUILD:-}" != 1 ]]; then
  for c in hub agent services desktop; do
    echo "  building public-pool-${c}"
    dockerfile="${REPO_ROOT}/cmd/public-pool-${c}/Dockerfile"
    context="${REPO_ROOT}"
    [[ "${c}" == services ]] && dockerfile="${REPO_ROOT}/product/Dockerfile"
    [[ "${c}" == desktop ]] && context="${REPO_ROOT}/product/images/desktop" && dockerfile="${context}/Dockerfile"
    docker build -q -f "${dockerfile}" --build-arg VERSION="0.1.0-dev+$(git -C "${REPO_ROOT}" rev-parse --short HEAD)" \
      -t "localhost:5000/public-pool-${c}:dev" "${context}" >/dev/null 2>&1
    docker push -q --tls-verify=false "localhost:5000/public-pool-${c}:dev" >/dev/null
  done
fi

step "2. CA and certificate for ${HOSTS[*]}"
mkdir -p "${PKI}" && chmod 700 "${PKI}"
if [[ ! -f "${PKI}/ca.crt" ]]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 825 \
    -keyout "${PKI}/ca.key" -out "${PKI}/ca.crt" -subj "/CN=Public Pool k3s-local dev CA" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
fi
# Reissue when the host list changed (e.g. the agent host was renamed).
if [[ -f "${PKI}/tls.crt" ]]; then
  for h in "${HOSTS[@]}"; do
    openssl x509 -in "${PKI}/tls.crt" -noout -ext subjectAltName 2>/dev/null | tr ',' '\n' | sed 's/^ *//' | grep -qxF "DNS:${h}" || { rm -f "${PKI}/tls.crt"; break; }
  done
fi
if [[ ! -f "${PKI}/tls.crt" ]]; then
  san="$(printf 'DNS:%s,' "${HOSTS[@]}")"
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "${PKI}/tls.key" -out "${PKI}/tls.csr" \
    -subj "/CN=pool.k3s.localhost" 2>/dev/null
  openssl x509 -req -in "${PKI}/tls.csr" -CA "${PKI}/ca.crt" -CAkey "${PKI}/ca.key" -CAcreateserial -days 397 \
    -out "${PKI}/tls.crt" -extfile <(printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\n' "${san%,}") 2>/dev/null
fi
for ns in "${NS}" dex rp-dev-mail; do
  kubectl create namespace "${ns}" --dry-run=client -o yaml | apply
  kubectl -n "${ns}" create secret tls k3s-local-tls --cert="${PKI}/tls.crt" --key="${PKI}/tls.key" --dry-run=client -o yaml | apply
done
kubectl -n "${NS}" create configmap k3s-local-ca --from-file=ca.crt="${PKI}/ca.crt" --dry-run=client -o yaml | apply

step "3. CoreDNS: *.k3s.localhost -> Traefik inside the cluster"
kubectl apply -f - >/dev/null <<'YAML'
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
data:
  k3s-localhost.override: |
    rewrite name regex ^(.+\.)?k3s\.localhost\.$ traefik.kube-system.svc.cluster.local. answer auto
YAML

step "4. CloudNativePG operator ${CNPG_CHART_VERSION}"
helm repo add cnpg https://cloudnative-pg.github.io/charts >/dev/null 2>&1 || true
helm repo update cnpg >/dev/null
helm upgrade --install cnpg cnpg/cloudnative-pg --version "${CNPG_CHART_VERSION}" -n cnpg-system --create-namespace --wait >/dev/null

step "5. Dex and the hub's OIDC client"
if ! kubectl -n "${NS}" get secret hub-oidc >/dev/null 2>&1; then
  secret="$(openssl rand -hex 24)"
  kubectl -n "${NS}" create secret generic hub-oidc --from-literal=client-id=public-pool-hub --from-literal=client-secret="${secret}" >/dev/null
fi
secret="$(kubectl -n "${NS}" get secret hub-oidc -o jsonpath='{.data.client-secret}' | base64 -d)"
kubectl -n dex create secret generic dex-hub-client --from-literal=client-secret="${secret}" --dry-run=client -o yaml | apply
# OpenBao's unseal key (ADR-0023): 32 random bytes, made once, kept here.
if ! kubectl -n "${NS}" get secret rp-openbao-unseal >/dev/null 2>&1; then
  kubectl -n "${NS}" create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32) >/dev/null
fi
kubectl apply -f "${HERE}/dex.yaml" >/dev/null
kubectl -n dex rollout restart deploy/dex >/dev/null   # picks up a changed client secret
kubectl -n dex rollout status deploy/dex --timeout=120s >/dev/null
kubectl apply -f "${HERE}/mail.yaml" >/dev/null
kubectl -n rp-dev-mail rollout status deploy/mailpit --timeout=120s >/dev/null

step "6. stand-in recovery key (dev only)"
if [[ ! -f "${PKI}/recovery.pub" ]]; then
  openssl genpkey -algorithm ed25519 -out "${PKI}/recovery.key" 2>/dev/null
  openssl pkey -in "${PKI}/recovery.key" -pubout -out "${PKI}/recovery.pub"
fi
kubectl -n "${NS}" create configmap rp-recovery --from-file=recovery.pub="${PKI}/recovery.pub" --dry-run=client -o yaml | apply

step "7. chart (hub+site)"
kubectl -n "${NS}" create configmap identity-map --from-file=map.yaml="${HERE}/identity-map.yaml" \
  --dry-run=client -o yaml | apply
# CRDs applied by hand earlier (preflight.sh) aren't owned by Helm; let the chart take them over.
for crd in $(kubectl get crd -o name | grep public-pool.io || true); do
  if [[ "$(kubectl get "${crd}" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')" != "Helm" ]]; then
    kubectl delete "${crd}" >/dev/null
  fi
done
helm upgrade --install "${REL}" "${REPO_ROOT}/charts/public-pool" -n "${NS}" -f "${HERE}/values.yaml" >/dev/null
# Same tag, new image: restart so pods pull it (pullPolicy Always).
kubectl -n "${NS}" rollout restart deploy/${REL}-public-pool-hub deploy/${REL}-public-pool-agent deploy/${REL}-public-pool-services >/dev/null
echo "  waiting for the database and the hub (first run: a minute or two)"
kubectl -n "${NS}" wait --for=condition=Ready "cluster.postgresql.cnpg.io/${REL}-public-pool-db" --timeout=300s >/dev/null
kubectl -n "${NS}" rollout status deploy/${REL}-public-pool-hub --timeout=180s >/dev/null
kubectl -n "${NS}" rollout status deploy/${REL}-public-pool-agent --timeout=120s >/dev/null

cat <<EOF

Hub is up.
  Console:   https://pool.k3s.localhost      (sign in: operator@example.org / public-pool-dev)
  CA cert:   ${PKI}/ca.crt                   (trust it in your browser to avoid warnings)
  Mail:      https://mail.k3s.localhost          (invitation emails the hub sends)
  Agent log: kubectl -n ${NS} logs -f deploy/${REL}-public-pool-agent

Walkthrough: deploy/k3s-local/README.md "Hub: invite and approve this cluster".
EOF
