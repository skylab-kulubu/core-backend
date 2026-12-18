SET LOCAL lock_timeout = '5s';

-- A step confirmed by an event is completion proof, kept for at least three
-- years with the way it was confirmed. Ship a forward repair instead.
LOCK TABLE account_deletion_requests, account_deletion_steps, account_deletion_dispatches IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM account_deletion_steps WHERE transport = 'event' OR reply_received_at IS NOT NULL)
        OR EXISTS (SELECT 1 FROM account_deletion_dispatches) THEN
        RAISE EXCEPTION 'erasure events were published; their record is completion proof, ship a forward repair instead';
    END IF;
END
$$;

DROP TABLE account_deletion_dispatches;

ALTER TABLE account_deletion_steps
    DROP CONSTRAINT IF EXISTS account_deletion_steps_transport_check,
    DROP COLUMN IF EXISTS reply_received_at,
    DROP COLUMN IF EXISTS transport;
