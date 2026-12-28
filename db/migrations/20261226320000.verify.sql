-- The raffles' request digest: its column, its check and its unique index, built whole.
SELECT CASE WHEN EXISTS (
        SELECT 1 FROM pg_catalog.pg_attribute
        WHERE attrelid = to_regclass('public.event_raffles') AND attname = 'request_hash' AND NOT attisdropped)
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_constraint
        WHERE conrelid = to_regclass('public.event_raffles') AND conname = 'event_raffles_request_hash_check')
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_index
        WHERE indexrelid = to_regclass('public.event_raffles_request_key') AND indisvalid)
THEN 1 ELSE 0 END;
