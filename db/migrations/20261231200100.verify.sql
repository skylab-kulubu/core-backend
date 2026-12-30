-- The index users_school_email_idx, built whole.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_index
    WHERE indexrelid = to_regclass('public.users_school_email_idx') AND indisvalid)
THEN 1 ELSE 0 END;
