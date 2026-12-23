SET LOCAL lock_timeout = '5s';

-- An organizer's message is its own outbox row, retained for one year.
-- Like a raffle's drawn_by, created_by is a subject, not necessarily a
-- users row. Account erasure clears it. Never store a raw request key.
CREATE TABLE IF NOT EXISTS event_messages (
    id UUID PRIMARY KEY,
    event_id UUID NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    created_by UUID,
    request_hash TEXT CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    title TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 80 AND btrim(title) <> ''),
    body TEXT NOT NULL CHECK (char_length(body) BETWEEN 1 AND 1000 AND btrim(body) <> ''),
    audience TEXT[] NOT NULL CHECK (audience IN (
        ARRAY['active'], ARRAY['waitlisted'],
        ARRAY['active', 'waitlisted'], ARRAY['waitlisted', 'active'])),
    created_at TIMESTAMPTZ NOT NULL,
    due_at TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'sending', 'sent', 'cancelled', 'failed')),
    attempts INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    started_at TIMESTAMPTZ,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    claim_token UUID,
    claimed_until TIMESTAMPTZ,
    sent_at TIMESTAMPTZ,
    people INT NOT NULL DEFAULT 0 CHECK (people >= 0),
    guests INT NOT NULL DEFAULT 0 CHECK (guests >= 0),
    email_off INT NOT NULL DEFAULT 0 CHECK (email_off >= 0),
    CHECK (guests + email_off <= people),
    CONSTRAINT event_messages_request_author_check CHECK (request_hash IS NULL OR created_by IS NOT NULL),
    CONSTRAINT event_messages_schedule_check CHECK (
        due_at = created_at + interval '60 seconds'
        AND next_attempt_at BETWEEN due_at AND created_at + interval '2 hours'
        AND (started_at IS NULL) = (attempts = 0)
        AND (started_at IS NULL OR started_at >= due_at AND started_at < created_at + interval '2 hours')
        AND (status NOT IN ('queued', 'cancelled') OR attempts = 0)
        AND (status NOT IN ('sending', 'sent') OR attempts > 0)
        AND (status = 'sent') = (sent_at IS NOT NULL)
        AND (sent_at IS NULL OR sent_at >= started_at AND sent_at < created_at + interval '2 hours')),
    CONSTRAINT event_messages_claim_check CHECK (
        (claim_token IS NULL) = (claimed_until IS NULL)
        AND (claimed_until IS NULL OR (status = 'sending' AND claimed_until = next_attempt_at)))
);

-- Direct SQL writers take the deletion-request lock as well. A subject
-- without a local account can organize an Event. A durable erasure marker
-- still prevents reattachment after a hard purge. Detached history stays.
CREATE OR REPLACE FUNCTION public.event_messages_guard_author()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.created_by IS NULL THEN
        RETURN NEW;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(NEW.created_by::TEXT, 6001410475649093715));
    IF EXISTS (
        SELECT 1 FROM public.users WHERE id = NEW.created_by AND account_state <> 'active'
    ) OR EXISTS (
        SELECT 1 FROM public.account_deletion_requests WHERE subject_id = NEW.created_by
    ) THEN
        RAISE EXCEPTION 'account subject is not active'
            USING ERRCODE = '23514', CONSTRAINT = 'active_account_reference';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS event_messages_require_active_author ON event_messages;
CREATE TRIGGER event_messages_require_active_author
    BEFORE INSERT OR UPDATE OF created_by, request_hash ON event_messages
    FOR EACH ROW EXECUTE FUNCTION public.event_messages_guard_author();

-- A new table has the check above. Rebuild it only on a table that is there
-- without it or with another one under its name.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = to_regclass('public.event_messages')
          AND conname = 'event_messages_request_author_check' AND convalidated AND contype = 'c'
          AND regexp_replace(pg_get_constraintdef(oid), '[()[:space:]]', '', 'g')
                = 'CHECKrequest_hashISNULLORcreated_byISNOTNULL'
    ) THEN
        ALTER TABLE event_messages DROP CONSTRAINT IF EXISTS event_messages_request_author_check,
            ADD CONSTRAINT event_messages_request_author_check
                CHECK (request_hash IS NULL OR created_by IS NOT NULL);
    END IF;
END
$$;

CREATE UNIQUE INDEX IF NOT EXISTS event_messages_request_key
    ON event_messages (event_id, created_by, request_hash) WHERE request_hash IS NOT NULL;
CREATE INDEX IF NOT EXISTS event_messages_event_idx ON event_messages (event_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS event_messages_ready_idx ON event_messages (next_attempt_at, id)
    WHERE status IN ('queued', 'sending');
CREATE INDEX IF NOT EXISTS event_messages_age_idx ON event_messages (created_at);

-- started_at freezes the Ticket creation cutoff on first claim. The ledger
-- records each Ticket of a recipient together, never an address, link or sub.
CREATE TABLE IF NOT EXISTS event_message_sends (
    message_id UUID NOT NULL REFERENCES event_messages (id) ON DELETE CASCADE,
    ticket_id UUID NOT NULL REFERENCES tickets (id) ON DELETE CASCADE,
    -- Temporary personal data only while a reply is uncertain: digest of
    -- the message-scoped key, plus NUL and the normalized address for a
    -- guest, and the e-mail choice. A definitive result clears both. The
    -- two-hour expiry sweep removes unfinished attempts even when disabled.
    pending_hash BYTEA CHECK (octet_length(pending_hash) = 32),
    -- A reused key counts the first attempt's e-mail choice.
    pending_email_off BOOLEAN,
    -- Only the reserving attempt may release a known unsent request.
    pending_attempt INT CHECK (pending_attempt > 0),
    -- SkyNotify accepted the delivery. The holder's list shows an unfinished
    -- or failed message only where this is true for one of their Tickets.
    delivered BOOLEAN NOT NULL DEFAULT false,
    CHECK ((pending_hash IS NULL) = (pending_email_off IS NULL)
        AND (pending_hash IS NULL) = (pending_attempt IS NULL)
        AND (pending_hash IS NULL OR NOT delivered)),
    PRIMARY KEY (message_id, ticket_id)
);
CREATE INDEX IF NOT EXISTS event_message_sends_ticket_idx ON event_message_sends (ticket_id);

-- Keep all previous actions and bases, including raffles and door staff.
-- Every row there is holds the wider checks: they are NOT VALID (no scan
-- under the ALTER's lock), new and changed rows are checked. 20261219161000
-- validates them in a transaction of its own.
-- squawk-ignore ban-drop-constraint -- the wider action check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_action_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_action_check CHECK (action IN (
    'member.add', 'member.remove', 'leader.add', 'leader.remove',
    'team.create', 'team.code', 'team.profile', 'team.move', 'team.delete',
    'group.roles', 'group.attributes', 'app.assign', 'app.unassign',
    'membership.term.extend', 'membership.term.handover', 'membership.term.expired',
    'ticket.resend', 'ticket.link.renew', 'ticket.cancel', 'ticket.restore', 'ticket.promote',
    'ticket.import', 'ticket.import.preview', 'ticket.walk_in', 'ticket.export',
    'raffle.draw', 'raffle.forfeit', 'event.message.send', 'event.message.cancel',
    'co_organizer.add', 'co_organizer.remove', 'co_organizer.change',
    'user.enable', 'user.disable', 'user.password.set', 'user.password.mail',
    'user.email.change', 'user.email.verify', 'user.email.mail', 'user.email.primary',
    'user.required_actions', 'user.credential.remove', 'user.idp.unlink',
    'user.lockout.clear', 'user.profile', 'user.roles',
    'keycloak.client', 'keycloak.role')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider actor_basis check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_actor_basis_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_actor_basis_check CHECK (
    (actor_basis = 'privileged' AND actor_via_group_id IS NULL)
    OR (actor_basis = 'leader' AND actor_via_group_id IS NOT NULL)
    OR (actor_basis = 'none' AND actor_via_group_id IS NULL AND outcome = 'denied')
    OR (actor_basis = 'system' AND actor_via_group_id IS NULL
        AND actor_id = '00000000-0000-0000-0000-000000000000'
        AND action IN ('membership.term.expired', 'member.remove'))
    OR (actor_basis = 'event_editor' AND actor_via_group_id IS NOT NULL
        AND action IN ('ticket.cancel', 'ticket.restore', 'ticket.promote', 'ticket.import', 'ticket.import.preview',
            'ticket.export', 'ticket.resend', 'ticket.link.renew', 'co_organizer.add',
            'raffle.draw', 'raffle.forfeit'))
    OR (actor_basis = 'event_editor' AND action IN ('event.message.send', 'event.message.cancel')
        AND (group_id IS NULL) = (actor_via_group_id IS NULL))
    OR (actor_basis = 'door_staff' AND actor_via_group_id IS NOT NULL AND action = 'ticket.walk_in')
    OR (actor_basis = 'console' AND actor_via_group_id IS NULL AND via = 'console' AND outcome = 'ok')) NOT VALID;

-- A club Event has no Owner team. Only these two additional actions may omit it.
-- squawk-ignore ban-drop-constraint -- the wider group_id check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_group_id_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_group_id_check CHECK (
    group_id IS NOT NULL
    OR (action = 'team.create' AND outcome <> 'ok')
    OR (action IN ('app.assign', 'app.unassign') AND target_user_id IS NOT NULL)
    OR (action LIKE 'user.%' AND target_user_id IS NOT NULL)
    OR action LIKE 'keycloak.%'
    OR action LIKE 'co_organizer.%'
    OR action IN ('event.message.send', 'event.message.cancel')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider group_path check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_audit_records DROP CONSTRAINT IF EXISTS team_audit_records_group_path_check;
ALTER TABLE team_audit_records ADD CONSTRAINT team_audit_records_group_path_check CHECK (
    (action NOT LIKE 'user.%' AND action NOT LIKE 'keycloak.%' AND group_path LIKE '/%' AND char_length(group_path) <= 1024
        AND ((action NOT LIKE 'co_organizer.%' AND action NOT IN ('event.message.send', 'event.message.cancel'))
            OR group_id IS NOT NULL))
    OR (action IN ('app.assign', 'app.unassign') AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'user.%' OR action LIKE 'keycloak.%') AND group_path = '' AND group_id IS NULL)
    OR ((action LIKE 'co_organizer.%' OR action IN ('event.message.send', 'event.message.cancel'))
        AND group_path = '' AND group_id IS NULL)) NOT VALID;
