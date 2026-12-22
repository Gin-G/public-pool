-- ADR-0028 §1: the hub operator owns the template catalog; a site's admins
-- suggest changes (a new template, or a new image, title or description for
-- one of the pool's own), and an operator merges or declines each one, like a
-- pull request. Nothing in the catalog changes until it is merged.
-- Forward-only (ADR-0011).

CREATE TABLE engine.template_suggestions (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    template_name  text NOT NULL,
    kind           text NOT NULL,
    image          text NOT NULL,
    title          text NOT NULL,
    description    text NOT NULL DEFAULT '',
    note           text NOT NULL DEFAULT '',
    site_name      text NOT NULL,
    suggested_by   text NOT NULL,
    created_at     timestamptz NOT NULL,
    state          text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'merged', 'declined')),
    decided_by     text,
    decided_at     timestamptz,
    decision_note  text NOT NULL DEFAULT ''
);

CREATE INDEX template_suggestions_pending ON engine.template_suggestions (created_at) WHERE state = 'pending';
CREATE INDEX template_suggestions_by ON engine.template_suggestions (suggested_by, created_at);
