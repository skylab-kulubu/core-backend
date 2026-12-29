-- The competitors' own teams: the mark on a team, the codes' table with its
-- unique digest, and the basis of the lifecycle record.
SELECT CASE WHEN to_regclass('public.competition_team_invites') IS NOT NULL
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_attribute
        WHERE attrelid = to_regclass('public.competition_entrants') AND attname = 'opened_by_member' AND NOT attisdropped)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.competition_team_invites_code_key') AND indisvalid)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_constraint
        WHERE conrelid = to_regclass('public.competition_audit_events')
          AND conname = 'competition_audit_events_actor_basis_check'
          AND pg_get_constraintdef(oid) LIKE '%''entrant''%')
THEN 1 ELSE 0 END;
