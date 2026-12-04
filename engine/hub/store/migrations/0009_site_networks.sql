-- ADR-0023: networks a site's admins let its sessions reach, set in the hub
-- console. Each must fall inside the site's hubAllowedWithin (from its offer);
-- the agent re-checks every entry. Forward-only (ADR-0011).
CREATE TABLE engine.site_networks (
    site_name    text NOT NULL REFERENCES engine.sites(name),
    name         text NOT NULL,
    spec         jsonb NOT NULL,       -- engine/config AllowedNetwork
    updated_at   timestamptz NOT NULL,
    updated_by   text NOT NULL,
    PRIMARY KEY (site_name, name)
);
