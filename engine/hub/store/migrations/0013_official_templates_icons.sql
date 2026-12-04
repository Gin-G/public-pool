-- Official templates ship with each hub release: the hub refreshes them on
-- every start, and operators only turn them on or off. Every template may
-- carry an icon an operator uploaded (PNG or JPEG, small), shown on the
-- launch pages. Forward-only (ADR-0011).
ALTER TABLE engine.templates
    ADD COLUMN official  boolean NOT NULL DEFAULT false,
    ADD COLUMN icon      bytea,
    ADD COLUMN icon_type text NOT NULL DEFAULT '';
