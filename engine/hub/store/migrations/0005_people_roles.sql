-- ADR-0017: people, roles, and site access. Forward-only (ADR-0011).
--
-- Hub roles: operator (engine.operators), member (engine.members), and
-- suspended (people.suspended_at). Site roles: site admin (engine.site_contacts,
-- named "site admin" in the console) and site user (engine.site_users).

ALTER TABLE engine.people
    ADD COLUMN suspended_at timestamptz,
    ADD COLUMN suspended_by text;

-- Members may sign in under engine.hub.signIn=invited without any site role.
CREATE TABLE engine.members (
    sub       text PRIMARY KEY REFERENCES engine.people(sub),
    added_at  timestamptz NOT NULL,
    added_by  text NOT NULL
);

-- People who may launch sessions at a site (site admins may too).
CREATE TABLE engine.site_users (
    site_name  text NOT NULL REFERENCES engine.sites(name),
    sub        text NOT NULL REFERENCES engine.people(sub),
    added_at   timestamptz NOT NULL,
    added_by   text NOT NULL,
    PRIMARY KEY (site_name, sub)
);

-- A site admin removed this person from their site. Until a site admin adds
-- them back, operators can't (the site's veto).
CREATE TABLE engine.site_denials (
    site_name  text NOT NULL REFERENCES engine.sites(name),
    sub        text NOT NULL,
    denied_at  timestamptz NOT NULL,
    denied_by  text NOT NULL,
    PRIMARY KEY (site_name, sub)
);

-- Access given to an email address before anyone signed in with it. Claimed
-- (turned into the roles above) at sign-in with a verified email.
CREATE TABLE engine.pending_access (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email       text NOT NULL,
    site_name   text REFERENCES engine.sites(name),
    role        text NOT NULL CHECK (role IN ('member', 'user', 'admin')),
    added_at    timestamptz NOT NULL,
    added_by    text NOT NULL,
    expires_at  timestamptz NOT NULL,
    CHECK ((role = 'member') = (site_name IS NULL))
);
CREATE UNIQUE INDEX pending_access_one ON engine.pending_access (lower(email), coalesce(site_name, ''), role);

-- "I'd like to use this site": a signed-in person asks; a site admin or an
-- operator decides.
CREATE TABLE engine.access_requests (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_name      text NOT NULL REFERENCES engine.sites(name),
    sub            text NOT NULL REFERENCES engine.people(sub),
    note           text NOT NULL DEFAULT '',
    state          text NOT NULL CHECK (state IN ('pending', 'approved', 'declined')),
    requested_at   timestamptz NOT NULL,
    decided_at     timestamptz,
    decided_by     text,
    decision_note  text NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX access_requests_one_pending ON engine.access_requests (site_name, sub) WHERE state = 'pending';

-- Until now operators could launch at every site. Keep that for existing
-- sites as explicit, removable grants (new sites start with none).
INSERT INTO engine.site_users (site_name, sub, added_at, added_by)
SELECT s.name, o.sub, now(), 'migration'
FROM engine.sites s CROSS JOIN engine.operators o
WHERE s.state = 'active' AND EXISTS (SELECT 1 FROM engine.people p WHERE p.sub = o.sub)
ON CONFLICT DO NOTHING;
