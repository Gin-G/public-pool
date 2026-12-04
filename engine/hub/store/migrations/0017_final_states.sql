-- ADR-0028 §4: a work order only moves forward (queued → delivered →
-- running → stopped/failed), and a stopped or failed order never changes
-- again, whatever code path (or site report) tries. Only a new launch starts
-- a new session. Forward-only (ADR-0011).

CREATE FUNCTION engine.order_state_rank(s text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE s WHEN 'queued' THEN 0 WHEN 'delivered' THEN 1 WHEN 'running' THEN 2
                  WHEN 'stopped' THEN 3 WHEN 'failed' THEN 3 END
$$;

CREATE FUNCTION engine.forward_only_order() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state IN ('stopped', 'failed')
       AND (NEW.state IS DISTINCT FROM OLD.state OR NEW.status IS DISTINCT FROM OLD.status) THEN
        RAISE EXCEPTION 'work order % has ended (%): it cannot change', OLD.id, OLD.state
            USING ERRCODE = 'check_violation';
    END IF;
    IF engine.order_state_rank(NEW.state) < engine.order_state_rank(OLD.state) THEN
        RAISE EXCEPTION 'work order % cannot go back from % to %', OLD.id, OLD.state, NEW.state
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER work_orders_forward_only
    BEFORE UPDATE ON engine.work_orders
    FOR EACH ROW EXECUTE FUNCTION engine.forward_only_order();
