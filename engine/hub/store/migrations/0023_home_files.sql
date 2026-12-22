-- ADR-0039: the settings files a person keeps at the hub, written into the
-- home directory of every session they launch. Forward-only (ADR-0011).
CREATE TABLE engine.home_files (
    sub         text NOT NULL REFERENCES engine.people (sub) ON DELETE CASCADE,
    path        text NOT NULL,
    content     text NOT NULL,
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (sub, path)
);
