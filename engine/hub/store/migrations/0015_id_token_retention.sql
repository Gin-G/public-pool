-- ADR-0027: an ID token stays at the hub only as long as it's needed.
-- A signed launch order carries the owner's ID token; once the order leaves
-- 'queued' (delivered, failed, stopped) nobody needs the JWS again, so it is
-- wiped, whatever code path changes the state. Forward-only (ADR-0011).

CREATE FUNCTION engine.wipe_spent_order() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state <> 'queued' THEN
        NEW.signed := '';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER work_orders_wipe_spent
    BEFORE INSERT OR UPDATE ON engine.work_orders
    FOR EACH ROW EXECUTE FUNCTION engine.wipe_spent_order();

-- Orders already spent: wipe them now (the trigger does it on this UPDATE).
UPDATE engine.work_orders SET signed = '' WHERE state <> 'queued' AND signed <> '';

-- Console sign-ins whose ID token has expired keep no token.
UPDATE engine.web_sessions SET id_token = '' WHERE id_token <> '' AND id_token_expires_at < now();
