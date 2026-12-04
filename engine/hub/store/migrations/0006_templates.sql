-- ADR-0019: the hub's template catalog and each site's selection from it.
-- Forward-only (ADR-0011).

-- What may run in this pool. The operator manages it in the console; it is
-- seeded once from engine.hub.templates. kind is what a site's agent knows how
-- to run (opaque to the engine); image is pinned (tag or digest, never latest).
CREATE TABLE engine.templates (
    name         text PRIMARY KEY,
    kind         text NOT NULL,
    image        text NOT NULL,
    title        text NOT NULL,
    description  text NOT NULL DEFAULT '',
    enabled      boolean NOT NULL DEFAULT true,
    updated_at   timestamptz NOT NULL,
    updated_by   text NOT NULL
);

-- A site's choices: a hub template turned off here, or limited to some of the
-- site's sizes. No row: on, with every size the site offers.
CREATE TABLE engine.site_templates (
    site_name    text NOT NULL REFERENCES engine.sites(name),
    template     text NOT NULL REFERENCES engine.templates(name) ON DELETE CASCADE,
    enabled      boolean NOT NULL,
    sizes        text[] NOT NULL DEFAULT '{}',
    updated_at   timestamptz NOT NULL,
    updated_by   text NOT NULL,
    PRIMARY KEY (site_name, template)
);

-- One-time markers (e.g. the catalog was seeded), so emptying the catalog in
-- the console doesn't bring the seed back on restart.
CREATE TABLE engine.hub_markers (
    key   text PRIMARY KEY,
    at    timestamptz NOT NULL
);
