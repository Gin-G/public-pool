#!/usr/bin/env bash
# Show the join code the agent printed, and where to enter it (ADR-0014).
# Nothing secret is pasted into the codespace. You sign in at the hub's /join
# page, enter the code, check the cluster's details, and confirm. That creates
# a join request, which stays PENDING until a pool operator approves it in the
# hub console. There is no auto-approval.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
NAMESPACE=public-pool
AGENT="deploy/rp-public-pool-agent"   # release "rp", installed by setup.sh
SITE_NAME="$(cat "${REPO_ROOT}/deploy/codespaces/.site-name" 2>/dev/null || echo unknown)"
WAIT_SECONDS="${RP_JOIN_WAIT_SECONDS:-300}"

line=""
deadline=$((SECONDS + WAIT_SECONDS))
echo "Waiting for the agent to print a join code (up to ${WAIT_SECONDS}s)..."
while (( SECONDS < deadline )); do
  # The agent logs (slog text): msg="to join the pool, sign in at <hub>/join ..." code=XXXX-XXXX site=...
  line="$(kubectl -n "${NAMESPACE}" logs "${AGENT}" --tail=500 2>/dev/null \
    | grep -E 'code=|confirmed this cluster|this site is now part of the pool|joined the pool' | tail -n 1 || true)"
  [[ -n "${line}" ]] && break
  sleep 5
done
if [[ -z "${line}" ]]; then
  echo "No join code yet. Check the agent and its preflight:" >&2
  echo "  kubectl -n ${NAMESPACE} logs ${AGENT}" >&2
  exit 1
fi

if [[ "${line}" != *code=* ]]; then
  echo "Nothing to enter: the code was already confirmed. The agent's latest status:"
  echo "  ${line}"
  exit 0
fi
code="$(grep -o 'code=[A-Z0-9-]*' <<<"${line}" | head -n 1 | cut -d= -f2)"
url="$(grep -o 'https\?://[^ "]*/join' <<<"${line}" | head -n 1 || true)"
[[ -n "${url}" ]] || url="the hub's /join page"

cat <<NEXT

Join code for site "${SITE_NAME}":  ${code}

1. Open ${url} and sign in.
   You need an invitation for site "${SITE_NAME}" under "My sites" (ask to
   host it there, or ask the pool operator to invite you).
2. Enter the code, check the cluster's details, and confirm. The page shows
   the kube-system namespace UID; compare it with:
     kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'
3. A pool operator approves the join request in the hub console.

A code lasts 10 minutes. If it expired, the agent prints a new one: run this
script again.
NEXT
