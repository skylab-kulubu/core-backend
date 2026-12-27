-- The raffles' request digest: its column, its check and its unique index, built whole.
SELECT CASE WHEN EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'event_raffles' AND column_name = 'request_hash')
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_constraint
        WHERE conrelid = to_regclass('public.event_raffles') AND conname = 'event_raffles_request_hash_check')
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.event_raffles_request_key') AND indisvalid)
THEN 1 ELSE 0 END;
