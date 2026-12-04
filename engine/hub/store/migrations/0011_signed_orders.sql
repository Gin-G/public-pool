-- ADR-0023 §3: work orders are signed by the hub's key (in OpenBao) when
-- they are created; launch orders carry the owner's ID token from their
-- console login. Forward-only (ADR-0011).

-- The compact JWS the site verifies. Orders made before this were unsigned:
-- sites now refuse them, so fail any still waiting.
ALTER TABLE engine.work_orders ADD COLUMN signed text NOT NULL DEFAULT '';
UPDATE engine.work_orders SET state = 'failed', updated_at = now(),
    status = '{"state":"failed","reason":"Unsigned","message":"made before work orders were signed; launch again"}'
    WHERE state = 'queued';

-- The raw ID token from the console sign-in, and when it expires. Deleted
-- with the login.
ALTER TABLE engine.web_sessions
    ADD COLUMN id_token text NOT NULL DEFAULT '',
    ADD COLUMN id_token_expires_at timestamptz;

-- Site keys rotate in OpenBao (ADR-0023 §4): after a rotation the previous
-- key keeps working for a short overlap.
ALTER TABLE engine.sites
    ADD COLUMN previous_thumbprint text NOT NULL DEFAULT '',
    ADD COLUMN previous_until timestamptz;
