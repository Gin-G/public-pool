# Public Pool — terminal interface base image (Phase 0 stub).
# Web terminal technology: TODO(ADR-0007). Identity overlay: TODO(ADR-0004).
#
# Rules (install/docs/identity-mapping.md F5, threat model T-7):
#  - pinned base (tag + digest); never :latest
#  - no users or group memberships for UIDs/GIDs >= 1000 (the session's mapped
#    identity must not pick up image groups)
#  - runs as an arbitrary non-root UID supplied by the pod securityContext
# TODO(verify): replace TODO digest with the current digest for this tag.
FROM docker.io/library/ubuntu:24.04@sha256:TODO

# Ubuntu 24.04 images ship a default "ubuntu" user at UID/GID 1000; remove it so
# no image identity collides with a mapped site identity.
# TODO(verify) on each base bump.
RUN userdel --remove ubuntu 2>/dev/null || true \
 && apt-get update \
 && apt-get install -y --no-install-recommends bash ca-certificates git less vim-tiny \
 && rm -rf /var/lib/apt/lists/*

# TODO(ADR-0007): install the web terminal server (pinned version) listening on localhost.
# TODO(ADR-0004): /opt/public-pool/init — renders passwd/group overlay, applies env profile.

USER 65532:65532
