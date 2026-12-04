#!/usr/bin/env bash
# Leave the pool cleanly before deleting the codespace (ADR-0024): drain and
# remove the site in the hub console, then uninstall. If the codespace just
# disappears instead, the hub shows the site Unreachable until someone removes
# it (forced, since its sessions can't report back).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SITE="$(cat "${REPO_ROOT}/deploy/codespaces/.site-name" 2>/dev/null || echo '<site>')"
HUB="${RP_HUB_PUBLIC_URL:-<the hub console>}"

cat <<NEXT
To leave the pool with site ${SITE}:

  1. In the hub console (${HUB}/sites/${SITE}?tab=maintenance), schedule a
     drain starting now (or later, to warn people first).
  2. When no sessions are left, Remove ${SITE} there (type its name).
  3. Then press Enter here to uninstall the release.
NEXT
read -r -p "Uninstall the release now? [Enter to continue, Ctrl-C to stop] " _
helm uninstall rp -n public-pool
