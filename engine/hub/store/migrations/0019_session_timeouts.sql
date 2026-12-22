-- ADR-0033: how long a session may sit idle, and run in all. One row for the
-- pool's default (site_name '') and one per site that sets its own. NULL:
-- not set here (a site inherits the pool's; the pool falls back to the hub's
-- chart, engine.hub.sessionTimeouts). 0: no limit.
CREATE TABLE engine.session_timeouts (
    site_name            text PRIMARY KEY,
    idle_seconds         integer CHECK (idle_seconds >= 0),
    max_lifetime_seconds integer CHECK (max_lifetime_seconds >= 0),
    updated_by           text NOT NULL,
    updated_at           timestamptz NOT NULL
);
