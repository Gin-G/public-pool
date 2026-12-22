#!/usr/bin/env bash
# Run the hub e2e (deploy/k3s-local/hub-e2e.py) on a throwaway kind cluster,
# without touching any other cluster on this machine.
#
#   deploy/kind-local/e2e.sh          create the cluster, set up, test, delete it
#   deploy/kind-local/e2e.sh --keep   leave the cluster running afterwards
#   deploy/kind-local/e2e.sh --down   just delete the cluster
#
# Sets up the same pieces as deploy/k3s-local/hub-setup.sh (dev CA, Dex,
# Mailpit, CloudNativePG, the chart as hub+site) under *.kind.localhost, plus
# Traefik, which kind doesn't ship. The cluster's kubeconfig stays in this
# directory (.kubeconfig), never in ~/.kube/config.
#
#   KIND             kind binary (default: kind on PATH)
#   KIND_EXPERIMENTAL_PROVIDER=podman   when `docker` is Podman (set automatically)
#   SKIP_BUILD=1     reuse the images already loaded into the node
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
K3S="${REPO_ROOT}/deploy/k3s-local"
CLUSTER=pp-e2e
KIND="${KIND:-kind}"
DOMAIN=kind.localhost
NS=public-pool
REL=pp
PKI="${HERE}/.pki"
CNPG_CHART_VERSION=0.29.2   # operator 1.30.2, as in k3s-local
TRAEFIK_CHART="${REPO_ROOT}/charts/public-pool/charts/traefik-42.4.0.tgz"   # vendored dependency, pinned
HOSTS=("pool.${DOMAIN}" "pool-agents.${DOMAIN}" "dex.${DOMAIN}" "mail.${DOMAIN}" "*.${DOMAIN}")   # * = session hosts
export KUBECONFIG="${HERE}/.kubeconfig"
if docker --version 2>/dev/null | grep -qi podman; then
  export KIND_EXPERIMENTAL_PROVIDER="${KIND_EXPERIMENTAL_PROVIDER:-podman}"
fi

step() { echo; echo "== $*"; }
apply() { kubectl apply -f - >/dev/null; }
down() { "${KIND}" delete cluster --name "${CLUSTER}" >/dev/null 2>&1 || true; rm -f "${KUBECONFIG}"; }

case "${1:-}" in
  --down) down; echo "deleted kind cluster ${CLUSTER}"; exit 0 ;;
  --keep|"") ;;
  *) echo "usage: $0 [--keep|--down]" >&2; exit 2 ;;
esac
command -v "${KIND}" >/dev/null || { echo "kind not found (set KIND=/path/to/kind)" >&2; exit 2; }

step "1. kind cluster ${CLUSTER}"
if ! "${KIND}" get clusters 2>/dev/null | grep -qx "${CLUSTER}"; then
  "${KIND}" create cluster --name "${CLUSTER}" --config "${HERE}/kind-config.yaml" --kubeconfig "${KUBECONFIG}" >/dev/null
else
  "${KIND}" export kubeconfig --name "${CLUSTER}" --kubeconfig "${KUBECONFIG}" >/dev/null
fi
echo "target: $(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}') (${KUBECONFIG})"

step "2. images"
if [[ "${SKIP_BUILD:-}" != 1 ]]; then
  for c in hub agent services desktop; do
    echo "  building public-pool-${c}"
    dockerfile="${REPO_ROOT}/cmd/public-pool-${c}/Dockerfile"
    context="${REPO_ROOT}"
    [[ "${c}" == services ]] && dockerfile="${REPO_ROOT}/product/Dockerfile"
    [[ "${c}" == desktop ]] && context="${REPO_ROOT}/product/images/desktop" && dockerfile="${context}/Dockerfile"
    docker build -q -f "${dockerfile}" \
      --build-arg VERSION="0.1.0-e2e+$(git -C "${REPO_ROOT}" rev-parse --short HEAD)" \
      -t "localhost/public-pool-${c}:e2e" "${context}" >/dev/null 2>&1
    archive="$(mktemp --suffix=.tar)"
    docker save -o "${archive}" "localhost/public-pool-${c}:e2e" >/dev/null
    "${KIND}" load image-archive "${archive}" --name "${CLUSTER}" >/dev/null
    rm -f "${archive}"
  done
fi

step "3. Traefik on NodePort 30443 (host port 8443)"
helm upgrade --install traefik "${TRAEFIK_CHART}" -n traefik --create-namespace --wait \
  --set service.spec.type=NodePort --set ports.websecure.nodePort=30443 \
  --set ingressClass.isDefaultClass=true >/dev/null

step "4. CA and certificate for ${HOSTS[*]}"
mkdir -p "${PKI}" && chmod 700 "${PKI}"
if [[ ! -f "${PKI}/ca.crt" ]]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
    -keyout "${PKI}/ca.key" -out "${PKI}/ca.crt" -subj "/CN=Public Pool kind e2e CA" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
fi
if [[ -f "${PKI}/tls.crt" ]]; then   # reissue when the host list changed
  for h in "${HOSTS[@]}"; do
    openssl x509 -in "${PKI}/tls.crt" -noout -ext subjectAltName 2>/dev/null | tr ',' '\n' | sed 's/^ *//' | grep -qxF "DNS:${h}" || { rm -f "${PKI}/tls.crt"; break; }
  done
fi
if [[ ! -f "${PKI}/tls.crt" ]]; then
  san="$(printf 'DNS:%s,' "${HOSTS[@]}")"
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "${PKI}/tls.key" -out "${PKI}/tls.csr" \
    -subj "/CN=pool.${DOMAIN}" 2>/dev/null
  openssl x509 -req -in "${PKI}/tls.csr" -CA "${PKI}/ca.crt" -CAkey "${PKI}/ca.key" -CAcreateserial -days 30 \
    -out "${PKI}/tls.crt" -extfile <(printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\n' "${san%,}") 2>/dev/null
fi
for ns in "${NS}" dex pp-dev-mail; do
  kubectl create namespace "${ns}" --dry-run=client -o yaml | apply
  kubectl -n "${ns}" create secret tls k3s-local-tls --cert="${PKI}/tls.crt" --key="${PKI}/tls.key" --dry-run=client -o yaml | apply
done
kubectl -n "${NS}" create configmap k3s-local-ca --from-file=ca.crt="${PKI}/ca.crt" --dry-run=client -o yaml | apply

step "5. CoreDNS: *.${DOMAIN} -> Traefik inside the cluster"
corefile="$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
if ! grep -q "${DOMAIN}" <<<"${corefile}"; then
  rule="    rewrite name regex ^(.+\\.)?kind\\.localhost\\.\$ traefik.traefik.svc.cluster.local. answer auto"
  corefile="$(awk -v rule="${rule}" '{print} /^ *ready/ && !done {print rule; done=1}' <<<"${corefile}")"
  kubectl -n kube-system create configmap coredns --from-literal=Corefile="${corefile}" --dry-run=client -o yaml | apply
  kubectl -n kube-system rollout restart deploy/coredns >/dev/null
  kubectl -n kube-system rollout status deploy/coredns --timeout=120s >/dev/null
fi

step "6. CloudNativePG operator ${CNPG_CHART_VERSION}"
helm repo add cnpg https://cloudnative-pg.github.io/charts >/dev/null 2>&1 || true
helm repo update cnpg >/dev/null
helm upgrade --install cnpg cnpg/cloudnative-pg --version "${CNPG_CHART_VERSION}" -n cnpg-system --create-namespace --wait >/dev/null

step "7. Dex and Mailpit (k3s-local manifests, *.${DOMAIN})"
if ! kubectl -n "${NS}" get secret hub-oidc >/dev/null 2>&1; then
  kubectl -n "${NS}" create secret generic hub-oidc --from-literal=client-id=public-pool-hub \
    --from-literal=client-secret="$(openssl rand -hex 24)" >/dev/null
fi
secret="$(kubectl -n "${NS}" get secret hub-oidc -o jsonpath='{.data.client-secret}' | base64 -d)"
kubectl -n dex create secret generic dex-hub-client --from-literal=client-secret="${secret}" --dry-run=client -o yaml | apply
# OpenBao's unseal key (ADR-0023): 32 random bytes, made once, kept here.
if ! kubectl -n "${NS}" get secret pp-openbao-unseal >/dev/null 2>&1; then
  kubectl -n "${NS}" create secret generic pp-openbao-unseal --from-file=key=<(openssl rand 32) >/dev/null
fi
sed "s/k3s\.localhost/${DOMAIN}/g" "${K3S}/dex.yaml" | apply
sed "s/k3s\.localhost/${DOMAIN}/g" "${K3S}/mail.yaml" | apply
kubectl -n dex rollout status deploy/dex --timeout=180s >/dev/null
kubectl -n pp-dev-mail rollout status deploy/mailpit --timeout=180s >/dev/null

step "8. recovery key (dev stand-in) and identity map"
if [[ ! -f "${PKI}/recovery.pub" ]]; then
  openssl genpkey -algorithm ed25519 -out "${PKI}/recovery.key" 2>/dev/null
  openssl pkey -in "${PKI}/recovery.key" -pubout -out "${PKI}/recovery.pub"
fi
kubectl -n "${NS}" create configmap pp-recovery --from-file=recovery.pub="${PKI}/recovery.pub" --dry-run=client -o yaml | apply
kubectl -n "${NS}" create configmap identity-map --from-file=map.yaml="${K3S}/identity-map.yaml" \
  --dry-run=client -o yaml | apply

step "9. chart (hub+site)"
helm upgrade --install "${REL}" "${REPO_ROOT}/charts/public-pool" -n "${NS}" \
  -f "${K3S}/values.yaml" -f "${HERE}/values.yaml" >/dev/null
kubectl -n "${NS}" rollout restart "deploy/${REL}-public-pool-hub" "deploy/${REL}-public-pool-agent" "deploy/${REL}-public-pool-services" >/dev/null
kubectl -n "${NS}" wait --for=condition=Ready "cluster.postgresql.cnpg.io/${REL}-public-pool-db" --timeout=600s >/dev/null
kubectl -n "${NS}" rollout status "deploy/${REL}-public-pool-hub" --timeout=300s >/dev/null
kubectl -n "${NS}" rollout status "deploy/${REL}-public-pool-agent" --timeout=180s >/dev/null
kubectl -n "${NS}" rollout status "deploy/${REL}-public-pool-services" --timeout=180s >/dev/null

step "10. hub e2e"
status=0
PP_E2E_DOMAIN="${DOMAIN}" PP_E2E_PORT=8443 PP_E2E_CA="${PKI}/ca.crt" PP_E2E_VALUES="${HERE}/values.yaml" \
  python3 "${K3S}/hub-e2e.py" || status=$?

if [[ "${1:-}" == --keep ]]; then
  echo; echo "cluster kept: KUBECONFIG=${KUBECONFIG}; delete it with $0 --down"
else
  down; echo; echo "deleted kind cluster ${CLUSTER}"
fi
exit "${status}"
