#!/usr/bin/env bash
# Run what CI runs, on this checkout as it is now (uncommitted changes
# included), without needing Go or Python tools installed: they run in
# containers. Groups run at the same time; each works on its own copy, so the
# checkout is never written to.
#
#   check.sh                 everything
#   check.sh go docs         only these groups: go python specs docs chart
#
#   RUNTIME   docker (default) or podman
#   GO_TEST   packages to test (default ./...), e.g. ./product/sessions/native
#
# Not covered (they need a cluster): deploy/k3s-local/fence.sh, dns-fence.sh,
# scenarios.sh, hub-e2e.py and deploy/kind-local/e2e.sh.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
RUNTIME="${RUNTIME:-docker}"
export GO_TEST="${GO_TEST:-./...}"
WORK="$(mktemp -d)"
ID="pp-check-$$"
cleanup() {
  "${RUNTIME}" rm -f "${ID}-db" "${ID}-go" "${ID}-py" >/dev/null 2>&1
  "${RUNTIME}" network rm "${ID}" >/dev/null 2>&1
  rm -rf "${WORK}"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# The files git would commit, tracked or new.
mkdir -p "${WORK}/src"
git -C "${ROOT}" ls-files -co --exclude-standard \
  | while IFS= read -r f; do [[ -e "${ROOT}/${f}" || -L "${ROOT}/${f}" ]] && printf '%s\n' "${f}"; done \
  | tar -C "${ROOT}" -cf - -T - | tar -C "${WORK}/src" -xf -

check_go() {
  local ver; ver="$(awk '$1 == "go" {split($2, v, "."); print v[1] "." v[2]}' "${ROOT}/go.mod")"
  "${RUNTIME}" network create "${ID}" >/dev/null || return 1
  "${RUNTIME}" run -d --name "${ID}-db" --network "${ID}" -e POSTGRES_PASSWORD=test -e POSTGRES_DB=pool \
    docker.io/library/postgres:18.6 >/dev/null || return 1
  # The image restarts Postgres once after setting it up: TCP answers only then.
  for _ in $(seq 60); do "${RUNTIME}" exec "${ID}-db" pg_isready -q -h 127.0.0.1 -U postgres && break; sleep 1; done
  for i in 0 1 2 3; do "${RUNTIME}" exec "${ID}-db" createdb -h 127.0.0.1 -U postgres "pool${i}" || return 1; done
  "${RUNTIME}" run --rm --name "${ID}-go" --network "${ID}" -v "${WORK}/src:/src:ro" -w /src \
    -v public-pool-check-go:/cache -e GOMODCACHE=/cache/mod -e GOCACHE=/cache/build -e GOFLAGS=-buildvcs=false \
    -e DB="postgres://postgres:test@${ID}-db:5432/pool" -e GO_TEST \
    "docker.io/library/golang:${ver}" bash -c '
      set -o pipefail; bad=0; quiet() { grep -vE "no test files|^go: downloading"; }
      fmt="$(gofmt -l cmd engine product)"; [ -z "$fmt" ] || { echo "gofmt: $fmt"; bad=1; }
      if grep -rn --include="*.go" "\"github.com/Gin-G/public-pool/product" engine/; then
        echo "engine/ imports product/ (ADR-0001)"; bad=1; fi
      go mod download || exit 1
      if [ "$GO_TEST" != "./..." ]; then
        go vet $GO_TEST || bad=1; PP_TEST_DATABASE_URL="${DB}0?pool_max_conns=4" go test -p 1 $GO_TEST 2>&1 | quiet || bad=1; exit $bad; fi
      # Each Postgres test wipes its database, so a database takes one package
      # at a time (-p 1): four databases, a share of the packages each. The
      # rest run beside them, and so does vet.
      db="$(grep -rl --include="*_test.go" store/storetest cmd engine product | xargs -n1 dirname | sort -u | sed "s|^|./|")"
      rest="$(go list ./... | sed "s|^github.com/Gin-G/public-pool|.|" | grep -vxF "$db")"
      go vet ./... >/tmp/vet 2>&1 & v=$!
      go test $rest 2>&1 | quiet >/tmp/rest & t=$!
      for i in 0 1 2 3; do
        PP_TEST_DATABASE_URL="${DB}${i}?pool_max_conns=4" go test -p 1 $(echo "$db" | awk "NR % 4 == $i") 2>&1 | quiet >/tmp/db$i & dbs[i]=$!
      done
      for i in 0 1 2 3; do wait ${dbs[i]} || bad=1; cat /tmp/db$i; done
      wait $t || bad=1; cat /tmp/rest
      wait $v || bad=1; cat /tmp/vet
      exit $bad'
}

check_python() {
  "${RUNTIME}" run --rm --name "${ID}-py" -v "${WORK}/src:/src:ro" -v public-pool-check-pip:/root/.cache/pip \
    docker.io/library/python:3.12-slim bash -c '
      cp -r /src /w && cd /w && bad=0
      pip install -q --root-user-action=ignore ruff==0.17.5 yamllint==1.38.0 pyyaml==6.0.3 -e "product[dev]" || exit 1
      ruff check . || bad=1
      ruff format --check . || bad=1
      yamllint --no-warnings -d "{extends: relaxed, rules: {line-length: disable}, ignore: [charts/public-pool/templates/, charts/public-pool/charts/]}" . || bad=1
      python .github/scripts/check-api-authz.py || bad=1
      python .github/scripts/check-pins.py || bad=1
      (cd product && python -m pytest -q -p no:cacheprovider) || bad=1
      exit $bad'
}

check_specs() {
  cd "${WORK}/src" && npx --yes @redocly/cli@2.79.0 lint engine/api/openapi.yaml product/api/openapi.yaml
}

check_docs() {
  local bad=0
  (cd "${WORK}/src" && npx --yes markdownlint-cli2@0.25.0 "**/*.md") || bad=1
  python3 "${ROOT}/.claude/skills/check/links.py" "${WORK}/src" || bad=1
  python3 "${ROOT}/.claude/skills/check/tooling.py" "${WORK}/src" || bad=1
  return "${bad}"
}

check_chart() {
  # Its own Helm configuration, so yours isn't changed.
  local cache="${XDG_CACHE_HOME:-${HOME}/.cache}/public-pool-check" chart="${WORK}/chart" bad=0 kv
  export HELM_REPOSITORY_CONFIG="${cache}/repositories.yaml" HELM_REPOSITORY_CACHE="${cache}/repository"
  mkdir -p "${HELM_REPOSITORY_CACHE}"
  kv="$(awk '$1 == "K8S_VERSION:" {print $2}' "${ROOT}/.github/workflows/chart.yaml")"
  cp -r "${WORK}/src/charts/public-pool" "${chart}"
  helm repo add jetstack https://charts.jetstack.io >/dev/null 2>&1
  helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1
  helm repo add kyverno https://kyverno.github.io/kyverno/ >/dev/null 2>&1
  helm repo add cnpg https://cloudnative-pg.github.io/charts >/dev/null 2>&1
  helm dependency build "${chart}" >/dev/null || return 1
  render() {
    local name="$1"; shift
    if helm lint --quiet "${chart}" "$@" &&
       helm template pp "${chart}" -n public-pool --kube-version "${kv}" "$@" >/dev/null; then echo "rendered ${name}"
    else echo "FAILED ${name}"; return 1; fi
  }
  local ex="${chart}/examples" f
  for f in "${ex}"/*.yaml; do render "$(basename "${f}")" -f "${f}" || bad=1; done
  render "fresh-kind + values-fresh" -f "${ex}/fresh-kind.yaml" -f "${chart}/values-fresh.yaml" || bad=1
  render "fresh-bare-metal + values-fresh" -f "${ex}/fresh-bare-metal.yaml" -f "${chart}/values-fresh.yaml" || bad=1
  render "fence.sh's values" -f "${ex}/existing-generic.yaml" -f "${WORK}/src/deploy/k3s-local/fence-values.yaml" || bad=1
  render "two hub replicas" -f "${ex}/hub-own-config.yaml" --set engine.hub.replicas=2 || bad=1
  render "machines.sh's values" -f "${ex}/existing-generic.yaml" -f "${WORK}/src/deploy/k3s-local/machines-values.yaml" || bad=1
  render "k3s-local" -f "${WORK}/src/deploy/k3s-local/values.yaml" || bad=1
  if helm template pp "${chart}" --kube-version "${kv}" >/dev/null 2>&1; then
    echo "FAILED: the default values alone must not render"; bad=1; fi
  return "${bad}"
}

groups=("$@"); [[ ${#groups[@]} -gt 0 ]] || groups=(go python specs docs chart)
declare -A pid
for g in "${groups[@]}"; do
  declare -F "check_${g}" >/dev/null || { echo "no such group: ${g} (go python specs docs chart)" >&2; exit 2; }
  (trap - EXIT; "check_${g}") >"${WORK}/${g}.log" 2>&1 & pid[$g]=$!
done
status=0
for g in "${groups[@]}"; do
  if wait "${pid[$g]}"; then echo "PASS ${g}"
  else status=1; echo "FAIL ${g}"; grep -E "FAIL|rror|panic|_test.go" "${WORK}/${g}.log" | head -n 20 | sed 's/^/  ! /'; tail -n 40 "${WORK}/${g}.log" | sed 's/^/  /'; fi
done
exit "${status}"
