-- Rolling back refuses while the lifecycle record has the kind: a row of it is
-- never deleted.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    LOCK TABLE competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_audit_events WHERE kind = 'submission_removed') THEN
        RAISE EXCEPTION 'the lifecycle record has submissions emptied on request; rolling back 20261226130000 would refuse its rows';
    END IF;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
            'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
            'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
            'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
            'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
            'award_given', 'award_taken', 'results_imported', 'import_reverted', 'emails_exported',
            'stage_added', 'stage_archived', 'stage_advanced', 'advancement_revoked',
            'submission_status', 'submission_sent'));
END
$$;
