-- ADR-0037: a site's admins approve each site user for specific templates at
-- specific sizes. '*' means every template, or every size. No row, no launch:
-- a site user without approvals may only ask. Site admins need none.
-- Forward-only (ADR-0011).
CREATE TABLE engine.template_approvals (
    site_name  text NOT NULL,
    sub        text NOT NULL,
    template   text NOT NULL,
    size       text NOT NULL,
    added_at   timestamptz NOT NULL,
    added_by   text NOT NULL,
    PRIMARY KEY (site_name, sub, template, size),
    -- Approvals go with the site role they belong to.
    FOREIGN KEY (site_name, sub) REFERENCES engine.site_users (site_name, sub) ON DELETE CASCADE
);

-- Until now a site user could launch everything. Existing ones keep that,
-- as an approval their site's admins can narrow.
INSERT INTO engine.template_approvals (site_name, sub, template, size, added_at, added_by)
SELECT site_name, sub, '*', '*', added_at, added_by FROM engine.site_users;

-- Approvals waiting for an email's first sign-in: [{"template", "size"}].
ALTER TABLE engine.pending_access ADD COLUMN approvals jsonb NOT NULL DEFAULT '[]';
UPDATE engine.pending_access SET approvals = '[{"template": "*", "size": "*"}]' WHERE role = 'user';

-- A request names what the person wants to launch. Older ones are empty.
ALTER TABLE engine.access_requests
    ADD COLUMN template text NOT NULL DEFAULT '',
    ADD COLUMN size text NOT NULL DEFAULT '';
DROP INDEX engine.access_requests_one_pending;
CREATE UNIQUE INDEX access_requests_one_pending
    ON engine.access_requests (site_name, sub, template, size) WHERE state = 'pending';
