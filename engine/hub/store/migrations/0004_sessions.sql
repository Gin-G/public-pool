-- ADR-0016: offers (site heartbeat), work orders, and session routes through
-- the hub tunnel. Forward-only (ADR-0011).

-- The latest offer each site published, and when (its heartbeat).
ALTER TABLE engine.sites
    ADD COLUMN offer jsonb,
    ADD COLUMN last_seen timestamptz;

-- Intent-only work orders for one site (session.v1, session-stop.v1).
CREATE TABLE engine.work_orders (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_name    text NOT NULL REFERENCES engine.sites(name),
    type         text NOT NULL CHECK (type IN ('session.v1', 'session-stop.v1')),
    owner_sub    text NOT NULL,
    payload      jsonb NOT NULL,
    -- For session.v1: the route through the hub tunnel (unguessable).
    route_id     text UNIQUE,
    -- For session-stop.v1: the session.v1 order it stops.
    stops        uuid REFERENCES engine.work_orders(id),
    state        text NOT NULL CHECK (state IN ('queued', 'delivered', 'running', 'stopped', 'failed')),
    status       jsonb NOT NULL DEFAULT '{}',
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    delivered_at timestamptz
);
CREATE INDEX work_orders_pending ON engine.work_orders (site_name, created_at) WHERE state = 'queued';
CREATE INDEX work_orders_owner ON engine.work_orders (owner_sub, created_at) WHERE type = 'session.v1';

-- One-time tokens a session's owner exchanges on the session host (60s).
CREATE TABLE engine.session_tokens (
    token_hash  bytea PRIMARY KEY,
    route_id    text NOT NULL,
    owner_sub   text NOT NULL,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz
);

-- Browser sessions on session hosts (host-only cookie __Host-rp_s).
CREATE TABLE engine.route_sessions (
    id_hash     bytea PRIMARY KEY,
    route_id    text NOT NULL,
    owner_sub   text NOT NULL,
    expires_at  timestamptz NOT NULL
);
