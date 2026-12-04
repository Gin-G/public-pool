#!/bin/sh
# Public Pool quick-join bootstrap (ADR-0013). Phase 0: DRY RUN ONLY.
#
# This script only downloads and verifies the `public-pool` CLI, then hands off
# to `public-pool site quick-join`, which does the real work in Go:
# preflight, k3s install if there is no cluster, the setup wizard, Helm install,
# and the join request. It does NOT enroll or approve anything by itself: every
# site still needs an invitation and an operator's approval (ADR-0002).
#
# Read it before running it. Both of these are supported:
#   curl -fsSL https://<release-url>/install.sh | sh -s -- [BUNDLE]
#   curl -fsSLO https://<release-url>/install.sh && less install.sh && sh install.sh [BUNDLE]
#
# Environment:
#   RP_VERSION   CLI version to install (pinned default below)
#   RP_PREFIX    install directory (default /usr/local/bin)
#   RP_DRY_RUN   1 (default in Phase 0) prints the plan and exits
set -eu

RP_VERSION="${RP_VERSION:-0.1.0}"   # pinned; bumped by the release workflow
RP_PREFIX="${RP_PREFIX:-/usr/local/bin}"
RP_DRY_RUN="${RP_DRY_RUN:-1}"
REPO="Gin-G/public-pool-src"
BUNDLE="${1:-}"

say() { printf '==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "${arch}" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture ${arch} (ADR-0013 open question 2)" ;;
esac
[ "${os}" = linux ] || die "quick-join installs k3s on Linux only; on ${os}, use an existing cluster and the Helm chart (docs/quickstart.md)"

asset="public-pool_${RP_VERSION}_${os}_${arch}"
base="https://github.com/${REPO}/releases/download/v${RP_VERSION}"

say "plan"
say "  download ${base}/${asset} and ${asset}.sha256, ${asset}.sigstore.json"
say "  verify SHA-256, then the cosign keyless signature from the release workflow"
say "  install to ${RP_PREFIX}/public-pool"
say "  exec: public-pool site quick-join ${BUNDLE:+<bundle>}"

if [ "${RP_DRY_RUN}" = 1 ]; then
  say "dry run (Phase 0): nothing downloaded or installed"
  exit 0
fi

# TODO(Phase 1): download to a private temp dir, verify, install.
# TODO(Phase 1): signature check. Refuse to continue if cosign is missing and
#   no other verifier is available; never fall back to checksum-only silently.
#   TODO(verify): current cosign verify-blob keyless flags
#   (--certificate-identity / --certificate-oidc-issuer) for GitHub Actions.
# TODO(Phase 1): exec "${RP_PREFIX}/public-pool" site quick-join "${BUNDLE}"
die "not implemented in Phase 0"
