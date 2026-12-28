-- The certificate mail resends: the table and both of its indexes, built whole.
SELECT CASE WHEN to_regclass('public.certificate_mail_resends') IS NOT NULL
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.certificate_mail_resends_request_key') AND indisvalid)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.certificate_mail_resends_recent_idx') AND indisvalid)
THEN 1 ELSE 0 END;
