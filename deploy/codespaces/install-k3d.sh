#!/usr/bin/env bash
# Install k3d (k3s in Docker), pinned and checksum-verified. Idempotent.
set -euo pipefail

K3D_VERSION=v5.8.3
declare -A SHA256=(
  [amd64]=dbaa79a76ace7f4ca230a1ff41dc7d8a5036a8ad0309e9c54f9bf3836dbe853e
  [arm64]=0b8110f2229631af7402fb828259330985918b08fefd38b7f1b788a1c8687216
)
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

if command -v k3d >/dev/null && k3d version 2>/dev/null | grep -q "k3d version ${K3D_VERSION}"; then
  exit 0
fi
tmp="$(mktemp)"
curl -fsSL -o "${tmp}" "https://github.com/k3d-io/k3d/releases/download/${K3D_VERSION}/k3d-linux-${arch}"
echo "${SHA256[$arch]}  ${tmp}" | sha256sum -c --quiet - || { echo "k3d checksum mismatch" >&2; rm -f "${tmp}"; exit 1; }
sudo install -m 0755 "${tmp}" /usr/local/bin/k3d
rm -f "${tmp}"
k3d version
