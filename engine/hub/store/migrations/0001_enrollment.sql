-- Enrollment: operators, invitations, join requests, sites, audit, and the
-- operator console's sessions. Forward-only (ADR-0011).

CREATE SCHEMA IF NOT EXISTS engine;

-- Pool operators by OIDC subject. Seeded once from engine.hub.bootstrapOperators.
CREATE TABLE engine.operators (
    sub        text PRIMARY KEY,
    added_at   timestamptz NOT NULL DEFAULT now(),
    added_by   text NOT NULL
);

-- An invitation lets exactly one agent ask to join under one site name.
-- Only a SHA-256 of the activation key is stored; the key is shown once.
CREATE TABLE engine.invitations (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_name   text NOT NULL,
    key_hash    bytea NOT NULL UNIQUE,
    note        text NOT NULL DEFAULT '',
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    revoked_at  timestamptz,
    revoked_by  text
);

-- A join request: the invitation bound to the agent's public key. It stays
-- pending until an operator approves or rejects it; there is no other way out.
CREATE TABLE engine.enrollments (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invitation_id   uuid NOT NULL UNIQUE REFERENCES engine.invitations(id),
    site_name       text NOT NULL,
    public_jwk      jsonb NOT NULL,
    thumbprint      text NOT NULL,
    state           text NOT NULL CHECK (state IN ('pending', 'approved', 'rejected')),
    agent_version   text NOT NULL DEFAULT '',
    preflight       jsonb,
    requested_at    timestamptz NOT NULL,
    decided_at      timestamptz,
    decided_by      text,
    decision_note   text NOT NULL DEFAULT '',
    delivered_at    timestamptz
);
CREATE INDEX enrollments_pending ON engine.enrollments (requested_at) WHERE state = 'pending';

-- Approved sites. One row per name; a revoked name can be re-enrolled.
CREATE TABLE engine.sites (
    name           text PRIMARY KEY,
    id             uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    state          text NOT NULL CHECK (state IN ('active', 'suspended', 'revoked')),
    thumbprint     text NOT NULL,
    public_jwk     jsonb NOT NULL,
    enrollment_id  uuid NOT NULL REFERENCES engine.enrollments(id),
    enrolled_at    timestamptz NOT NULL,
    approved_by    text NOT NULL
);

-- Proof JTIs seen recently, so a captured proof can't be replayed.
CREATE TABLE engine.proof_jtis (
    jti         text PRIMARY KEY,
    expires_at  timestamptz NOT NULL
);

-- Append-only audit log. alert=true is shown to operators prominently.
CREATE TABLE engine.audit (
    id      bigserial PRIMARY KEY,
    at      timestamptz NOT NULL DEFAULT now(),
    actor   text NOT NULL,
    action  text NOT NULL,
    target  text NOT NULL DEFAULT '',
    alert   boolean NOT NULL DEFAULT false,
    detail  jsonb NOT NULL DEFAULT '{}'
);

-- Operator console sessions. Only a SHA-256 of the cookie value is stored.
CREATE TABLE engine.web_sessions (
    id_hash     bytea PRIMARY KEY,
    sub         text NOT NULL,
    email       text NOT NULL DEFAULT '',
    name        text NOT NULL DEFAULT '',
    csrf        text NOT NULL,
    login_at    timestamptz NOT NULL,
    last_seen   timestamptz NOT NULL,
    expires_at  timestamptz NOT NULL
);
