-- The Team audit record takes the deletion of a person and the end of their sessions.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_constraint
    WHERE conrelid = to_regclass('public.team_audit_records')
      AND conname = 'team_audit_records_action_check'
      AND pg_get_constraintdef(oid) LIKE '%''user.delete''%''user.logout''%')
THEN 1 ELSE 0 END;
