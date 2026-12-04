#!/usr/bin/env bash
# Start (or resume) k3s inside the codespace, as a k3d cluster named "rp".
# Idempotent: runs on every codespace start (postStartCommand).
# k3s enforces NetworkPolicy out of the box, which preflight checks.
set -euo pipefail

CLUSTER=rp
K3S_IMAGE="docker.io/rancher/k3s:${RP_K3S_VERSION:-v1.35.8-k3s1}"

# Docker (docker-in-docker) can take a moment after the codespace starts.
for _ in $(seq 1 30); do docker info >/dev/null 2>&1 && break; sleep 2; done
docker info >/dev/null 2>&1 || { echo "Docker isn't running" >&2; exit 1; }

if k3d cluster list -o json 2>/dev/null | grep -q "\"name\":\"${CLUSTER}\""; then
  k3d cluster start "${CLUSTER}" >/dev/null
else
  k3d cluster create "${CLUSTER}" --image "${K3S_IMAGE}" --servers 1 --agents 0 \
    --kubeconfig-update-default --kubeconfig-switch-context --wait --timeout 300s
fi
kubectl config use-context "k3d-${CLUSTER}" >/dev/null
kubectl wait --for=condition=Ready node --all --timeout=180s >/dev/null

# Sample dataset on the k3s node (hostPath, matches examples/codespaces-site.yaml).
docker exec "k3d-${CLUSTER}-server-0" sh -c 'mkdir -p /data/public-pool-sample && \
  echo "Public Pool Codespaces sample dataset" > /data/public-pool-sample/README.txt && \
  chmod -R a+rX /data/public-pool-sample'

echo "k3s is up: $(kubectl version -o json 2>/dev/null | grep -m1 gitVersion | tr -d ' ",' | cut -d: -f2) (context k3d-${CLUSTER})"
