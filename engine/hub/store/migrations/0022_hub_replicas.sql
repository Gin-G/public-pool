-- ADR-0038: more than one hub replica. Which replica holds each site's
-- tunnel, so the others can reach it, and rate limits every replica shares.
-- Forward-only (ADR-0011).

-- One row per running hub process. cert_sha256 is the fingerprint of the
-- certificate it made for itself at start: replicas accept each other by it.
-- A row not refreshed for 30 seconds is a replica that is gone.
CREATE TABLE engine.hub_replicas (
    id           text PRIMARY KEY,
    address      text NOT NULL,
    cert_sha256  bytea NOT NULL,
    seen_at      timestamptz NOT NULL
);

-- The replica that holds each site's tunnel. A tunnel opened later has a
-- higher generation and takes over; the older one is then closed.
CREATE SEQUENCE engine.tunnel_generation;
CREATE TABLE engine.site_tunnels (
    site_name   text PRIMARY KEY,
    replica_id  text NOT NULL REFERENCES engine.hub_replicas (id) ON DELETE CASCADE,
    generation  bigint NOT NULL
);

-- Token buckets: full_at is when a bucket is full again, so a row in the
-- past is an idle one and can go.
CREATE TABLE engine.rate_limits (
    scope    text NOT NULL,
    key      text NOT NULL,
    full_at  timestamptz NOT NULL,
    PRIMARY KEY (scope, key)
);
