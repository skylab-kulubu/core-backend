-- The lifecycle record keeps who was made a judge and taken off, whose scores an
-- organizer left out or took back in, and what a judge did beyond scoring
-- (docs/competition-judging.md): that they recused themselves, and that they
-- changed a score, never the points. A judge writes on their own basis, 'judge'.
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
        'submission_status', 'submission_sent', 'submission_removed',
        'judge_assigned', 'judge_revoked', 'judge_recused', 'judge_rescored',
        'judge_scores_excluded', 'judge_scores_restored')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider basis check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_actor_basis_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff', 'judge')) NOT VALID;
