-- ADR-0034: sites own their templates. The hub keeps no catalog of its own:
-- a site's chart templates come in its offer; this table holds the site's
-- settings for them (on/off, sizes, icon) and the templates its admins add
-- in the console (spec set). Pool operators keep a ban list.
-- Forward-only (ADR-0011).
DROP TABLE engine.template_suggestions;
DROP TABLE engine.site_templates;
DROP TABLE engine.templates;
DELETE FROM engine.hub_markers WHERE key = 'templates.seeded';

CREATE TABLE engine.site_templates (
    site_name   text NOT NULL REFERENCES engine.sites(name),
    name        text NOT NULL,
    -- A console template: {kind, image, title, description, port, stripPrefix}.
    -- NULL: the site's settings for one of its chart templates.
    spec        jsonb,
    enabled     boolean NOT NULL DEFAULT true,
    sizes       text[] NOT NULL DEFAULT '{}',
    icon        bytea,
    icon_type   text NOT NULL DEFAULT '',
    updated_at  timestamptz NOT NULL,
    updated_by  text NOT NULL,
    PRIMARY KEY (site_name, name)
);

-- Hidden from the pool: one site's template, or every template whose image
-- is from a repository (at one site, or all when site_name is NULL).
CREATE TABLE engine.template_bans (
    id          bigserial PRIMARY KEY,
    site_name   text REFERENCES engine.sites(name),
    template    text,
    repository  text,
    reason      text NOT NULL,
    created_at  timestamptz NOT NULL,
    created_by  text NOT NULL,
    CHECK ((template IS NOT NULL AND site_name IS NOT NULL AND repository IS NULL)
        OR (template IS NULL AND repository IS NOT NULL))
);
