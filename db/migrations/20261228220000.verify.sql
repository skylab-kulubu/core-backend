-- The flags, the hints with their openings, and the attempts with their counts.
SELECT CASE WHEN to_regclass('public.competition_item_secrets') IS NOT NULL
    AND to_regclass('public.competition_item_hints_item_idx') IS NOT NULL
    AND to_regclass('public.competition_hint_openings_entrant_idx') IS NOT NULL
    AND to_regclass('public.competition_flag_attempts_entrant_idx') IS NOT NULL
    AND to_regclass('public.competition_flag_counts') IS NOT NULL
    AND EXISTS (
        SELECT 1 FROM pg_catalog.pg_constraint
        WHERE conrelid = to_regclass('public.competition_item_secrets') AND conname = 'competition_item_secrets_secret_check' AND convalidated)
THEN 1 ELSE 0 END;
