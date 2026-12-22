-- ADR-0027 §4: join codes are capped per source network (an IPv4 address,
-- or an IPv6 /56), so one network can't fill the hub-wide cap. Forward-only.
ALTER TABLE engine.device_enrollments ADD COLUMN source_net text NOT NULL DEFAULT '';
CREATE INDEX device_enrollments_live_by_net ON engine.device_enrollments (source_net, expires_at)
    WHERE confirmed_at IS NULL;
