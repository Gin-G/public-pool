# Public Pool — code-server interface base image (Phase 0 stub).
# Same rules as ../terminal/Dockerfile (pinned, no identities >= 1000, non-root).
# TODO(verify): base digest, code-server version, and the release asset checksum.
FROM docker.io/library/ubuntu:24.04@sha256:TODO

ARG CODE_SERVER_VERSION=4.96.4
# TODO(verify): CODE_SERVER_VERSION is current and the .deb asset name/URL pattern below.

RUN userdel --remove ubuntu 2>/dev/null || true \
 && apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates curl git \
 && rm -rf /var/lib/apt/lists/*

# TODO: download https://github.com/coder/code-server/releases/download/v${CODE_SERVER_VERSION}/code-server_${CODE_SERVER_VERSION}_amd64.deb,
#       verify its sha256 against a pinned value, install, and remove curl.
# TODO: bind to 127.0.0.1 only; auth is handled by the public-pool auth-proxy sidecar (auth: none).
# TODO(ADR-0004): /opt/public-pool/init.

USER 65532:65532
