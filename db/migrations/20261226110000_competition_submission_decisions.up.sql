-- The lifecycle record keeps what an organizer handed in for an Entrant and
-- their decision on what an Entrant handed in (docs/competition-submissions.md):
-- which version of which Entrant, not what is in it nor the reason.
SET LOCAL lock_timeout = '5s';

-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken', 'results_imported', 'import_reverted', 'emails_exported',
        'stage_added', 'stage_archived', 'stage_advanced', 'advancement_revoked',
        'submission_status', 'submission_sent')) NOT VALID;
