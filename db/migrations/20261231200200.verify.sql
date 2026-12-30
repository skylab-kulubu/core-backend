-- The index tickets_guest_email_idx, built whole.
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM pg_catalog.pg_index
    WHERE indexrelid = to_regclass('public.tickets_guest_email_idx') AND indisvalid)
THEN 1 ELSE 0 END;
