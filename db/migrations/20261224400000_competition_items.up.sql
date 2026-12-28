-- The questions of a Stage, its Items, and the verdicts on them
-- (docs/competitions.md "Questions and verdicts"). A verdict is a ledger row
-- with the Item, what became of the submission and the contest's time of it
-- (occurred_at, which the table has); it has no value of its own: what it is
-- worth is computed from the Stage's and the Item's settings.
--
-- Every new column is NULL on the rows there are, and the release before
-- writes none of them: the Stages it creates take scores only. The ledger's
-- append-only rule covers both as it is.
--
-- The constraints over the rows there are come NOT VALID, so the ledger is
-- not held for a scan; 20261224400100 validates them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_items (
    id UUID PRIMARY KEY,
    stage_id UUID NOT NULL REFERENCES competition_stages (id),
    position INTEGER NOT NULL CHECK (position >= 1),
    -- What the question is called in the table: A, B, C.
    key TEXT NOT NULL CHECK (key COLLATE "C" ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$'),
    name TEXT NOT NULL DEFAULT '' CHECK (char_length(name) <= 200),
    config JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(config) = 'object'),
    -- An archived question keeps its verdicts; none of them counts.
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_items_stage_key UNIQUE (id, stage_id)
);

CREATE INDEX IF NOT EXISTS competition_items_stage_idx ON competition_items (stage_id, position);

-- One live question per key, whatever its case.
CREATE UNIQUE INDEX IF NOT EXISTS competition_items_live_key_idx
    ON competition_items (stage_id, lower(key COLLATE "C")) WHERE archived_at IS NULL;

ALTER TABLE competition_submissions
    ADD COLUMN IF NOT EXISTS item_id UUID,
    ADD COLUMN IF NOT EXISTS verdict TEXT
        CONSTRAINT competition_submissions_verdict_check
        CHECK (verdict IN ('accepted', 'rejected', 'compile_error'));

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_item_id_fkey'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_item_id_fkey
            FOREIGN KEY (item_id, stage_id) REFERENCES competition_items (id, stage_id) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_verdict_has_item'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_verdict_has_item
            CHECK (verdict IS NULL OR item_id IS NOT NULL) NOT VALID;
    END IF;
    -- A manual row had to have a value; now a verdict will do. The first
    -- rule has the name Postgres gave it.
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_manual_says'
    ) THEN
        ALTER TABLE competition_submissions
            DROP CONSTRAINT competition_submissions_check,
            ADD CONSTRAINT competition_submissions_manual_says
            CHECK (source <> 'manual' OR value IS NOT NULL OR verdict IS NOT NULL) NOT VALID;
    END IF;
END
$$;

-- One live manual score per Entrant and Stage; a verdict is no score, and an
-- Entrant has as many as it made submissions. The index keeps its name: core
-- recognizes a race of two scores by it, the release before too.
-- squawk-ignore require-concurrent-index-creation -- the table holds rows written by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competition_submissions_live_score_idx
    ON competition_submissions (stage_id, entrant_id)
    WHERE source = 'manual' AND item_id IS NULL AND revoked_at IS NULL;
-- squawk-ignore require-concurrent-index-deletion -- in one transaction with its successor, so no moment is without the rule
DROP INDEX IF EXISTS competition_submissions_live_manual_idx;
-- squawk-ignore renaming-object -- the name the released code knows
ALTER INDEX competition_submissions_live_score_idx RENAME TO competition_submissions_live_manual_idx;
