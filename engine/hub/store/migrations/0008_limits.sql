-- ADR-0022: limits on what people may use. Forward-only (ADR-0011).
--
--   scope 'pool'        operators: per person across the whole pool
--                       (sub NULL: the default for everyone)
--   scope 'site'        a site's admins: per person at that site
--                       (sub NULL: the site's default for everyone)
--   scope 'site-total'  a site's admins: everyone together at that site
--
-- A NULL limit field means "no limit from this row".
CREATE TABLE engine.limits (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    scope         text NOT NULL CHECK (scope IN ('pool', 'site', 'site-total')),
    site_name     text REFERENCES engine.sites(name),
    sub           text,
    max_sessions  int CHECK (max_sessions >= 0),
    max_cpu       text,
    max_memory    text,
    max_gpus      int CHECK (max_gpus >= 0),
    updated_at    timestamptz NOT NULL,
    updated_by    text NOT NULL,
    CHECK ((scope = 'pool') = (site_name IS NULL)),
    CHECK (scope <> 'site-total' OR sub IS NULL)
);
CREATE UNIQUE INDEX limits_one ON engine.limits (scope, coalesce(site_name, ''), coalesce(sub, ''));
