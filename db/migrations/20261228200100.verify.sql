-- The lifecycle record's basis check takes a competitor's own and is valid.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_constraint
    WHERE conrelid = to_regclass('public.competition_audit_events')
      AND conname = 'competition_audit_events_actor_basis_check'
      AND convalidated
      AND pg_get_constraintdef(oid) LIKE '%''entrant''%')
THEN 1 ELSE 0 END;
