#!/usr/bin/env bash
# Write a GitHub Release's notes: how to install it, how to verify it, its images.
#
#   release-notes.sh VERSION CHART_DIGEST IMAGES_FILE IDENTITY > notes.md
#
# IMAGES_FILE is build-images.sh's: "<component> <repository> <digest>" lines.
# IDENTITY is the signing workflow (cosign --certificate-identity).
set -euo pipefail
[[ $# -eq 4 && -s "$3" && "$2" == sha256:* ]] || { echo "usage: $0 VERSION CHART_DIGEST IMAGES_FILE IDENTITY" >&2; exit 2; }
version="$1" chart_digest="$2" images="$3" identity="$4"
read -r _ first _ < "${images}"
prefix="${first%/*}"
cat <<EOF
## Install

\`\`\`bash
helm install pp oci://${prefix}/public-pool --version ${version} \\
  -n public-pool --create-namespace -f my-values.yaml
\`\`\`

## Verify before installing

The chart and every image are signed by the release workflow, keyless
(Sigstore), and the images carry SBOM and provenance attestations.

\`\`\`bash
cosign verify ${prefix}/public-pool@${chart_digest} \\
  --certificate-identity ${identity} \\
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
\`\`\`

The same command verifies each image. To install exactly what you verified,
use \`oci://${prefix}/public-pool@${chart_digest}\`.

## Images

The chart's values pin these by digest.

EOF
while read -r _ repo digest; do
  echo "- \`${repo}:${version}\` (\`${digest}\`)"
done < "${images}"
