-- Site lifecycle and maintenance windows (ADR-0024). Forward-only (ADR-0011).
--
-- A site is cordoned while a maintenance window with action cordon or drain
-- is in force: no new sessions, but the agent stays connected and running
-- sessions keep going (drain stops them when the window starts). Removing a
-- site moves it to 'left'; deleting it drops its row and everything the hub
-- keeps for it except the audit log.

ALTER TABLE engine.sites DROP CONSTRAINT sites_state_check;
ALTER TABLE engine.sites ADD CONSTRAINT sites_state_check
    CHECK (state IN ('active', 'suspended', 'revoked', 'left'));
ALTER TABLE engine.sites
    ADD COLUMN left_at timestamptz,
    ADD COLUMN left_by text;

CREATE TABLE engine.maintenance_windows (
    id           bigserial PRIMARY KEY,
    -- NULL: the whole pool (a notice only).
    site_name    text REFERENCES engine.sites(name) ON DELETE CASCADE,
    message      text NOT NULL CHECK (length(message) BETWEEN 1 AND 500),
    action       text NOT NULL CHECK (action IN ('notice', 'cordon', 'drain')),
    starts_at    timestamptz NOT NULL,
    -- NULL: until someone ends it.
    ends_at      timestamptz,
    created_by   text NOT NULL,
    -- Set by a pool operator: the site's admins can't end it.
    by_operator  boolean NOT NULL,
    created_at   timestamptz NOT NULL,
    -- When the hub applied the action (drain: stopped the sessions).
    started_at   timestamptz,
    -- When it ended: its end time passed, or someone ended it early.
    ended_at     timestamptz,
    ended_by     text,
    CHECK (site_name IS NOT NULL OR action = 'notice'),
    CHECK (ends_at IS NULL OR ends_at > starts_at)
);
CREATE INDEX maintenance_windows_open ON engine.maintenance_windows (starts_at) WHERE ended_at IS NULL;
