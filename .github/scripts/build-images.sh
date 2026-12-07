#!/usr/bin/env bash
# Build and push the Public Pool images (linux/amd64 + linux/arm64):
# public-pool-hub, -agent (Go, cross-compiled), -services (Python, wheels
# fetched for the target platform), -desktop (Debian, XFCE, noVNC; the
# built-in desktop template, ADR-0034).
# Used by .github/workflows/images.yaml and release.yaml.
#
#   build-images.sh VERSION OUT_FILE TAG...
#
# VERSION   goes into the binaries (-X main.version)
# OUT_FILE  receives one line per image: "<component> <repository> <digest>"
# TAG...    tags to push for every image, e.g. sha-0123456789ab 1.2.0
#
# Needs IMAGE_PREFIX (e.g. ghcr.io/gin-g) and a logged-in docker.
# The Dockerfiles cross-compile Go on the runner's platform and the final
# stage only copies the binary, so no emulation is needed. Each image carries
# an SBOM and SLSA provenance attestation (BuildKit); the workflows sign the
# image index digest with cosign (ADR-0027 §6).
set -euo pipefail

version="$1"
out="$2"
shift 2
[[ $# -gt 0 ]] || { echo "at least one tag is required" >&2; exit 2; }
: "${IMAGE_PREFIX:?IMAGE_PREFIX is required, e.g. ghcr.io/gin-g}"
for t in "$@"; do
  [[ "$t" != latest ]] || { echo "the tag 'latest' is not allowed" >&2; exit 2; }
done

docker buildx inspect rp-builder >/dev/null 2>&1 || docker buildx create --use --name rp-builder >/dev/null
docker buildx use rp-builder

: > "$out"
for component in hub agent services desktop; do
  repo="${IMAGE_PREFIX}/public-pool-${component}"
  dockerfile="cmd/public-pool-${component}/Dockerfile"
  context=.
  [[ "${component}" == services ]] && dockerfile="product/Dockerfile"
  [[ "${component}" == desktop ]] && dockerfile="product/images/desktop/Dockerfile" && context=product/images/desktop
  args=()
  for t in "$@"; do args+=(--tag "${repo}:${t}"); done
  meta="$(mktemp)"
  docker buildx build --platform linux/amd64,linux/arm64 \
    --file "${dockerfile}" \
    --build-arg "VERSION=${version}" \
    --label "org.opencontainers.image.source=${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-Gin-G/public-pool-src}" \
    --label "org.opencontainers.image.revision=${GITHUB_SHA:-$(git rev-parse HEAD)}" \
    --label "org.opencontainers.image.version=${version}" \
    --metadata-file "$meta" \
    --sbom=true --provenance=mode=max \
    "${args[@]}" --push "${context}"
  digest="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["containerimage.digest"])' "$meta")"
  [[ "$digest" == sha256:* ]] || { echo "no digest for ${component}" >&2; exit 1; }
  echo "${component} ${repo} ${digest}" >> "$out"
  rm -f "$meta"
done

if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  {
    echo "### Images (${version})"
    while read -r component repo digest; do
      for t in "$@"; do echo "- \`${repo}:${t}\`"; done
      echo "  - digest \`${digest}\`"
    done < "$out"
  } >> "$GITHUB_STEP_SUMMARY"
fi
