-- Rolling back drops the Award certificates' columns. It refuses while one
-- was issued or asked for: a certificate someone holds may not turn into a
-- participation one, nor stop verifying.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_certificates') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE certificates, certificate_batches, certificate_template_bindings, competition_certificates IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM certificates WHERE kind <> 'participation')
        OR EXISTS (SELECT 1 FROM certificate_batches WHERE award_id IS NOT NULL)
        OR EXISTS (SELECT 1 FROM competition_certificates)
    THEN
        RAISE EXCEPTION 'award certificates exist; rolling back 20261224700000 would lose them';
    END IF;
    DELETE FROM certificate_template_bindings WHERE scope IN ('competition', 'award');
    DELETE FROM certificate_templates WHERE id = '7a1e0b9e-8b79-4f84-a6d2-2cf2bd4e8f02';

    ALTER TABLE certificate_template_bindings DROP CONSTRAINT IF EXISTS certificate_template_bindings_scope_check;
    ALTER TABLE certificate_template_bindings ADD CONSTRAINT certificate_template_bindings_scope_check
        CHECK (scope IN ('club', 'ownerTeam', 'event'));

    ALTER TABLE certificate_batches DROP CONSTRAINT IF EXISTS certificate_batches_reason_check;
    ALTER TABLE certificate_batches DROP CONSTRAINT IF EXISTS certificate_batches_template_source_check;
    ALTER TABLE certificate_batches DROP CONSTRAINT IF EXISTS certificate_batches_award_check;
    DROP INDEX IF EXISTS certificate_batches_competition_idx;
    ALTER TABLE certificate_batches
        DROP COLUMN IF EXISTS competition_id,
        DROP COLUMN IF EXISTS competition_result_id,
        DROP COLUMN IF EXISTS award_id,
        ADD CONSTRAINT certificate_batches_reason_check
            CHECK (reason IN ('finalization', 'manual', 'reissue', 'rescan')),
        ADD CONSTRAINT certificate_batches_template_source_check
            CHECK (template_source IN ('event', 'ownerTeam', 'clubDefault'));

    CREATE UNIQUE INDEX IF NOT EXISTS certificates_event_ticket_active_idx
        ON certificates (event_id, ticket_id) WHERE revoked_at IS NULL;
    DROP INDEX IF EXISTS certificates_event_ticket_participation_key;
    DROP INDEX IF EXISTS certificates_award_ticket_key;
    DROP INDEX IF EXISTS certificates_competition_idx;
    ALTER TABLE certificates DROP CONSTRAINT IF EXISTS certificates_award_check;
    ALTER TABLE certificates
        DROP COLUMN IF EXISTS kind,
        DROP COLUMN IF EXISTS competition_id,
        DROP COLUMN IF EXISTS competition_result_id,
        DROP COLUMN IF EXISTS award_id,
        DROP COLUMN IF EXISTS award_title,
        DROP COLUMN IF EXISTS award_rank,
        DROP COLUMN IF EXISTS competition_name,
        DROP COLUMN IF EXISTS team_name,
        DROP COLUMN IF EXISTS superseded_by_result_id;
END
$$;

DROP TABLE IF EXISTS competition_certificates;
