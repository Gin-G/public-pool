# Public Pool site agent image: ghcr.io/gin-g/public-pool-agent
# Build from the repo root:
#   docker build -f cmd/public-pool-agent/Dockerfile -t ghcr.io/gin-g/public-pool-agent:0.1.0 .
# Static binary on distroless, numeric non-root user (Pod Security "restricted"
# needs a numeric UID to verify runAsNonRoot). Bases pinned by digest (multi-arch index); bump
# tag and digest together.
# The build stage runs on the builder's own platform and cross-compiles for
# the target (multi-arch builds: linux/amd64, linux/arm64).
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.4@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY engine/ engine/
COPY product/ product/
ARG VERSION=0.1.0
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/public-pool-agent ./cmd/public-pool-agent

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/public-pool-agent /usr/local/bin/public-pool-agent
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/public-pool-agent"]
