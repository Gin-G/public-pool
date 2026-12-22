-- ADR-0021: session sizes a site's admins define in the hub console. No rows
-- for a site: it uses the sizes from its own chart values (its offer).
-- Forward-only (ADR-0011).
CREATE TABLE engine.site_sizes (
    site_name    text NOT NULL REFERENCES engine.sites(name),
    name         text NOT NULL,
    spec         jsonb NOT NULL,       -- engine/config Flavor
    position     int NOT NULL DEFAULT 0,
    updated_at   timestamptz NOT NULL,
    updated_by   text NOT NULL,
    PRIMARY KEY (site_name, name)
);
