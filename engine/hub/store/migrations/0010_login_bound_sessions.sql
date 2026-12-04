-- ADR-0023 §1: a session opens only for its owner's console login.
-- Forward-only (ADR-0011).

-- One-time codes are now minted by the console for the signed-in owner and
-- bound to that login and to the session proxy's state. Old tokens weren't.
DELETE FROM engine.session_tokens;
ALTER TABLE engine.session_tokens
    ADD COLUMN state_hash  bytea NOT NULL,
    ADD COLUMN web_session bytea NOT NULL;

-- Browser sessions on the sessions host live only as long as the console
-- login that opened them. Existing ones weren't bound to a login: end them.
DELETE FROM engine.route_sessions;
ALTER TABLE engine.route_sessions
    ADD COLUMN web_session bytea NOT NULL;
CREATE INDEX route_sessions_web_session ON engine.route_sessions (web_session);
