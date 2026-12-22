SET LOCAL lock_timeout = '5s';

-- The preceding release runs on the new schema. Never drop a queued
-- message or a retained history. As for raffles, leave the audit checks
-- wide so that audit records outliving the messages remain valid.
LOCK TABLE event_messages IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM event_messages) THEN
        RAISE EXCEPTION 'refusing to drop Event messages while any remain';
    END IF;
END
$$;

DROP TABLE event_message_sends;
DROP TABLE event_messages;
DROP FUNCTION IF EXISTS public.event_messages_guard_author();
