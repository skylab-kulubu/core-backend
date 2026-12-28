-- What a rejected submission got from each subtask of its question
-- (docs/competitions.md "The IOI rules"), in thousandths of a point as value
-- is, in the subtasks' order. An accepted one got all of them and has none.
--
-- NULL on the rows there are, and the release before writes none. The
-- ledger's append-only rule covers it as it is.
--
-- The constraint comes NOT VALID, so the ledger is not held for a scan;
-- 20261224400300 validates it.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_submissions ADD COLUMN IF NOT EXISTS subtasks BIGINT[];

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_subtasks_check'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_subtasks_check
            CHECK (subtasks IS NULL OR (
                verdict IS NOT DISTINCT FROM 'rejected'
                AND cardinality(subtasks) BETWEEN 1 AND 50
                AND array_position(subtasks, NULL) IS NULL
                AND 0 <= ALL (subtasks)
            )) NOT VALID;
    END IF;
END
$$;
