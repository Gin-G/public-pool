-- ADR-0014: site admins sign in. Invitations belong to a person, a cluster
-- gets a short device code, and the invited person confirms it. The
-- activation key (key_hash) is retired. Forward-only (ADR-0011).

-- Everyone who has signed in to the console, operators or not.
CREATE TABLE engine.people (
    sub             text PRIMARY KEY,
    email           text NOT NULL DEFAULT '',
    email_verified  boolean NOT NULL DEFAULT false,
    name            text NOT NULL DEFAULT '',
    first_seen      timestamptz NOT NULL,
    last_seen       timestamptz NOT NULL
);
CREATE INDEX people_email ON engine.people (lower(email)) WHERE email_verified;

-- "I'd like to host a site": any signed-in person may ask; an operator decides.
CREATE TABLE engine.hosting_requests (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    sub             text NOT NULL REFERENCES engine.people(sub),
    site_name       text NOT NULL,
    organization    text NOT NULL DEFAULT '',
    note            text NOT NULL DEFAULT '',
    state           text NOT NULL CHECK (state IN ('pending', 'approved', 'declined')),
    requested_at    timestamptz NOT NULL,
    decided_at      timestamptz,
    decided_by      text,
    decision_note   text NOT NULL DEFAULT ''
);
CREATE INDEX hosting_requests_pending ON engine.hosting_requests (requested_at) WHERE state = 'pending';

-- Invitations now belong to a person: owner_sub once known, or owner_email
-- until that person signs in with that verified email and claims it.
ALTER TABLE engine.invitations
    ALTER COLUMN key_hash DROP NOT NULL,
    ADD COLUMN owner_sub text REFERENCES engine.people(sub),
    ADD COLUMN owner_email text NOT NULL DEFAULT '',
    ADD COLUMN hosting_request_id uuid REFERENCES engine.hosting_requests(id);
-- Activation-key invitations can no longer be used: retire any still open.
UPDATE engine.invitations SET revoked_at = now(), revoked_by = 'migration-0002'
    WHERE key_hash IS NOT NULL AND used_at IS NULL AND revoked_at IS NULL;
ALTER TABLE engine.invitations ADD CONSTRAINT invitations_owner
    CHECK (key_hash IS NOT NULL OR owner_sub IS NOT NULL OR owner_email <> '');

-- A cluster asking for a code. Nothing here is visible to operators until
-- an invited person confirms it, which creates the join request.
CREATE TABLE engine.device_enrollments (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code_hash           bytea NOT NULL UNIQUE,
    site_name           text NOT NULL,
    public_jwk          jsonb NOT NULL,
    thumbprint          text NOT NULL,
    agent_version       text NOT NULL DEFAULT '',
    kubernetes_version  text NOT NULL DEFAULT '',
    cluster_id          text NOT NULL DEFAULT '',
    preflight           jsonb,
    source              text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL,
    expires_at          timestamptz NOT NULL,
    confirmed_at        timestamptz,
    confirmed_by        text,
    enrollment_id       uuid REFERENCES engine.enrollments(id)
);
CREATE INDEX device_enrollments_expiry ON engine.device_enrollments (expires_at);

ALTER TABLE engine.enrollments
    ADD COLUMN confirmed_by text,
    ADD COLUMN confirmed_at timestamptz,
    ADD COLUMN kubernetes_version text NOT NULL DEFAULT '',
    ADD COLUMN cluster_id text NOT NULL DEFAULT '',
    ADD COLUMN source text NOT NULL DEFAULT '';

-- People responsible for a site. The person who confirmed the cluster is the first.
CREATE TABLE engine.site_contacts (
    site_name   text NOT NULL REFERENCES engine.sites(name),
    sub         text NOT NULL REFERENCES engine.people(sub),
    added_at    timestamptz NOT NULL,
    added_by    text NOT NULL,
    PRIMARY KEY (site_name, sub)
);
