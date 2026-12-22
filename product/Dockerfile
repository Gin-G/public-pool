# Public Pool hub product services image (public-pool-services, ADR-0006).
# Build from the repo root:
#   docker build -f product/Dockerfile -t public-pool-services:dev .
# The build stage runs on the builder's own platform and downloads wheels for
# the target platform (no emulation for multi-arch builds). Every dependency,
# transitive ones included, is pinned with hashes in product/requirements.lock
# (pip-compile --generate-hashes; see docs/releasing.md); pip refuses anything
# else. Our own package is copied, not built, so no build backend is fetched.
# Bases pinned by digest (multi-arch index); bump tag and digest together.
FROM --platform=$BUILDPLATFORM docker.io/library/python:3.13.18-slim-trixie@sha256:7249d5587b78209a006dc4a3b5340678f84ea729239193aa559962cd8c1fce50 AS build
ARG TARGETARCH
WORKDIR /src
COPY product/requirements.lock product/requirements.lock
RUN set -eu; \
    case "${TARGETARCH:-amd64}" in \
      amd64) arch=x86_64 ;; \
      arm64) arch=aarch64 ;; \
      *) echo "unsupported TARGETARCH ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    plats=""; for t in manylinux_2_28 manylinux_2_17 manylinux2014; do plats="$plats --platform ${t}_${arch}"; done; \
    pip install --no-cache-dir --target /deps $plats --python-version 3.13 --implementation cp \
      --only-binary=:all: --require-hashes --no-deps -r product/requirements.lock
COPY product/services/public_pool /deps/public_pool

FROM docker.io/library/python:3.13.18-slim-trixie@sha256:7249d5587b78209a006dc4a3b5340678f84ea729239193aa559962cd8c1fce50
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PYTHONPATH=/deps PATH=/deps/bin:$PATH
COPY --from=build /deps /deps
USER 10001:10001
EXPOSE 8000
ENTRYPOINT ["python3", "-m", "uvicorn", "--factory", "public_pool.app:main", "--host", "0.0.0.0", "--port", "8000", "--no-server-header"]
