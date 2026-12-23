-- Rolling back drops the column. It refuses while a row has something in it:
-- nothing else says what a submission got from its question's subtasks.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'competition_submissions' AND column_name = 'subtasks'
    ) THEN
        RETURN;
    END IF;
    LOCK TABLE competition_submissions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_submissions WHERE subtasks IS NOT NULL) THEN
        RAISE EXCEPTION 'verdicts with subtask points exist; rolling back 20261224400200 would lose them';
    END IF;
    -- Its constraint goes with it.
    ALTER TABLE competition_submissions DROP COLUMN subtasks;
END
$$;
