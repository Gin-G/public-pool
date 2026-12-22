-- Quick launch: the app (catalog template), site and size each person
-- starred on the launch pages. Launching one still goes through every check
-- a launch does (access, catalog, sizes, limits). Forward-only (ADR-0011).
CREATE TABLE engine.favorites (
    sub        text NOT NULL REFERENCES engine.people(sub) ON DELETE CASCADE,
    site_name  text NOT NULL,
    template   text NOT NULL,
    flavor     text NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (sub, site_name, template, flavor)
);
