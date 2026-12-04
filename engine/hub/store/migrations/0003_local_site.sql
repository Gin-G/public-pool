-- ADR-0015: the hub's own cluster (role hub+site) asks to join without an
-- invitation; an operator still approves. Forward-only (ADR-0011).
ALTER TABLE engine.enrollments
    ALTER COLUMN invitation_id DROP NOT NULL,
    ADD COLUMN local boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT enrollments_invitation_or_local CHECK (invitation_id IS NOT NULL OR local);
