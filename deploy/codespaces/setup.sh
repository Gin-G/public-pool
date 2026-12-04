#!/usr/bin/env bash
# postCreate: install k3d, start k3s, and (if RP_HUB_URL is set) install
# Public Pool with role: site.
#
#   RP_CHART_SOURCE=release (default): the released chart from Harbor at the
#     version in deploy/codespaces/chart-version (kept current by the release
#     workflow), with its released images; values from that release's tag.
#   RP_CHART_SOURCE=checkout: the chart in this checkout, with the agent image
#     built from it (to test unreleased changes).
#   RP_CHART_VERSION: override the release version.
# Needs nothing secret: the agent prints a join code to confirm at the hub's
# /join page (ADR-0014). Run join.sh next.
#
# Without RP_HUB_URL, k3s still comes up (a test cluster to work with); run
# this again with RP_HUB_URL set to install the site.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CHART="${REPO_ROOT}/charts/public-pool"
NAMESPACE=public-pool


# Unique, DNS-safe site name per codespace.
raw="codespace-${CODESPACE_NAME:-$(hostname)}"
SITE_NAME="$(echo "${raw}" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9-\n' '-' | cut -c1-63 | sed 's/-*$//')"
echo "${SITE_NAME}" > "${REPO_ROOT}/deploy/codespaces/.site-name"

bash "${REPO_ROOT}/deploy/codespaces/install-k3d.sh"
bash "${REPO_ROOT}/deploy/codespaces/start-k3s.sh"

SOURCE="${RP_CHART_SOURCE:-release}"
VERSION="${RP_CHART_VERSION:-$(tr -d '[:space:]' < "${REPO_ROOT}/deploy/codespaces/chart-version")}"
RELEASED_CHART=oci://ghcr.io/gin-g/public-pool
if [[ "${SOURCE}" == checkout ]]; then
  # The agent image, built from this checkout and loaded straight into k3s.
  AGENT_IMAGE=localhost/public-pool-agent:codespace
  docker build -q -f "${REPO_ROOT}/cmd/public-pool-agent/Dockerfile" \
    --build-arg VERSION="0.1.0-codespace+$(git -C "${REPO_ROOT}" rev-parse --short HEAD)" \
    -t "${AGENT_IMAGE}" "${REPO_ROOT}" >/dev/null
  k3d image import "${AGENT_IMAGE}" -c rp >/dev/null
fi

if [[ -z "${RP_HUB_URL:-}" ]]; then
  cat <<NOHUB

k3s is running (kubectl context k3d-rp). To install a Public Pool site that
joins your hub, set the RP_HUB_URL Codespaces secret (the hub's agent URL, e.g.
https://pool-agents.example.org) and run: bash deploy/codespaces/setup.sh
NOHUB
  exit 0
fi

kubectl get namespace "${NAMESPACE}" >/dev/null 2>&1 || kubectl create namespace "${NAMESPACE}"

# The site key lives in a bundled OpenBao (ADR-0023); its unseal key is made
# here once and never leaves the codespace's cluster.
if ! kubectl -n "${NAMESPACE}" get secret rp-openbao-unseal >/dev/null 2>&1; then
  kubectl -n "${NAMESPACE}" create secret generic rp-openbao-unseal --from-file=key=<(openssl rand 32) >/dev/null
fi

# Identity: automatic uids (provider allocate) unless RP_IDENTITY_MAP holds a
# StaticIdentityMap for this site's real accounts.
identity=()
if [[ -n "${RP_IDENTITY_MAP:-}" ]]; then
  map_file="$(mktemp)"
  printf '%s\n' "${RP_IDENTITY_MAP}" > "${map_file}"
  kubectl -n "${NAMESPACE}" create configmap identity-map --from-file=map.yaml="${map_file}" \
    --dry-run=client -o yaml | kubectl apply -f -
  rm -f "${map_file}"
  identity=(--set publicPool.identityMapping.provider=static
    --set publicPool.identityMapping.static.ref.kind=ConfigMap
    --set publicPool.identityMapping.static.ref.name=identity-map
    --set publicPool.identityMapping.static.ref.key=map.yaml)
fi

# Metrics are always served; these pod annotations let an annotation-based
# Prometheus find them (install/docs/metrics.md).
common=(-n "${NAMESPACE}"
  --set-string global.clusterName="${SITE_NAME}"
  --set-string engine.site.name="${SITE_NAME}"
  --set-string engine.site.hubURL="${RP_HUB_URL}"
  --set platform.monitoring.podAnnotations=true
  "${identity[@]}")
# The site checks each launch's sign-in itself (ADR-0023): the hub's identity
# provider and client ID, shown with your invitation.
if [[ -n "${RP_TRUST_ISSUER:-}" && -n "${RP_TRUST_AUDIENCE:-}" ]]; then
  common+=(--set-string "engine.site.trust.oidc.issuers[0]=${RP_TRUST_ISSUER}"
    --set-string "engine.site.trust.oidc.audiences[0]=${RP_TRUST_AUDIENCE}")
else
  echo "RP_TRUST_ISSUER and RP_TRUST_AUDIENCE are not set: using the example's (shown with your invitation under My sites)" >&2
fi
if [[ -n "${RP_HUB_FINGERPRINT:-}" ]]; then
  common+=(--set-string engine.site.hubTrust.recoveryKeyFingerprint="${RP_HUB_FINGERPRINT}")
fi

if [[ "${SOURCE}" == checkout ]]; then
  # The chart's optional bundled dependencies (versions pinned in Chart.lock).
  helm repo add jetstack https://charts.jetstack.io >/dev/null 2>&1 || true
  helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1 || true
  helm repo add kyverno https://kyverno.github.io/kyverno/ >/dev/null 2>&1 || true
  helm repo add cnpg https://cloudnative-pg.github.io/charts >/dev/null 2>&1 || true
  helm dependency build "${CHART}" >/dev/null
  helm upgrade --install rp "${CHART}" "${common[@]}" \
    -f "${CHART}/examples/codespaces-site.yaml" \
    --set-string images.agent.repository=localhost/public-pool-agent \
    --set-string images.agent.tag=codespace --set-string images.agent.pullPolicy=Never
else
  # The released chart doesn't carry the examples: take the values from the
  # install repository (submodule install/) as pinned at that release's tag,
  # so they match its schema.
  values="$(mktemp)"
  git -C "${REPO_ROOT}" fetch -q --depth=1 origin tag "v${VERSION}" 2>/dev/null || true
  pinned="$(git -C "${REPO_ROOT}" rev-parse "v${VERSION}:install" 2>/dev/null || true)"
  if [[ -z "${pinned}" ]] || ! { git -C "${REPO_ROOT}/install" fetch -q --depth=1 origin "${pinned}" 2>/dev/null || true; \
      git -C "${REPO_ROOT}/install" show "${pinned}:charts/public-pool/examples/codespaces-site.yaml" > "${values}" 2>/dev/null; }; then
    cp "${CHART}/examples/codespaces-site.yaml" "${values}"
  fi
  helm upgrade --install rp "${RELEASED_CHART}" --version "${VERSION}" "${common[@]}" -f "${values}"
  rm -f "${values}"
fi

cat <<NEXT

Site "${SITE_NAME}" is installed ($( [[ "${SOURCE}" == release ]] && echo "chart ${VERSION}" || echo "chart from this checkout" )). To join, you need an invitation for site
"${SITE_NAME}" under "My sites" in the hub console (ask to host it there, or ask
the pool operator to invite you). Then run
  bash deploy/codespaces/join.sh
to get the agent's join code and the /join URL.
NEXT
