-- Results of a contest held elsewhere, imported into the ledger
-- (docs/competitions.md "Importing results"). A row of competition_imports is
-- one import: which file it was (its digest and counts, never the file), who
-- wrote it and, once taken back, who did and why. What it wrote are ledger
-- rows with source 'import:<id>' and import_id; external_rank is the place the
-- source gave a total, which breaks a tie where the Stage says so.
--
-- Every new column is NULL on the rows there are, and the release before
-- writes none of them. The ledger's append-only rule covers both columns as
-- it is, and the new table too: an import is taken back once, never edited.
--
-- The constraints over the rows there are come NOT VALID, so the ledger is
-- not held for a scan; 20261224410100 validates them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_imports (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    stage_id UUID NOT NULL,
    format TEXT NOT NULL CHECK (format IN ('csv', 'ctfd', 'codeforces_gym')),
    file_sha256 TEXT NOT NULL CHECK (file_sha256 ~ '^[0-9a-f]{64}$'),
    -- The digest of what the caller previewed and this import wrote.
    based_on TEXT NOT NULL CHECK (based_on ~ '^[0-9a-f]{64}$'),
    -- The results in the file, and how many of them the ledger got.
    row_count INTEGER NOT NULL CHECK (row_count >= 1),
    written_count INTEGER NOT NULL CHECK (written_count BETWEEN 1 AND row_count),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    recorded_by UUID REFERENCES users (id) ON DELETE SET NULL,
    actor_basis TEXT CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    request_hash TEXT CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    revoked_at TIMESTAMPTZ,
    revoked_by UUID REFERENCES users (id) ON DELETE SET NULL,
    revoke_reason TEXT CHECK (btrim(revoke_reason) <> '' AND char_length(revoke_reason) <= 1000),
    revoked_basis TEXT CHECK (revoked_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    CONSTRAINT competition_imports_revocation_check CHECK ((revoked_at IS NULL) = (revoke_reason IS NULL)
        AND (revoked_at IS NOT NULL OR (revoked_by IS NULL AND revoked_basis IS NULL))),
    CONSTRAINT competition_imports_ledger_key UNIQUE (id, competition_id, stage_id),
    FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id)
);
COMMENT ON TABLE competition_imports IS
    'Imports of external competition results (docs/competitions.md "Importing results"): digest and counts of the file, never the file.';

CREATE INDEX IF NOT EXISTS competition_imports_competition_idx ON competition_imports (competition_id, recorded_at);
-- One import per Idempotency-Key of its author in the Competition.
CREATE UNIQUE INDEX IF NOT EXISTS competition_imports_request_key
    ON competition_imports (competition_id, recorded_by, request_hash)
    WHERE request_hash IS NOT NULL AND recorded_by IS NOT NULL;

DROP TRIGGER IF EXISTS competition_imports_append_only ON competition_imports;
CREATE TRIGGER competition_imports_append_only
    BEFORE UPDATE OR DELETE ON competition_imports
    FOR EACH ROW EXECUTE FUNCTION public.competition_ledger_append_only();
DROP TRIGGER IF EXISTS competition_imports_require_active_recorder ON competition_imports;
CREATE TRIGGER competition_imports_require_active_recorder
    BEFORE INSERT OR UPDATE OF recorded_by ON competition_imports
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('recorded_by');
DROP TRIGGER IF EXISTS competition_imports_require_active_revoker ON competition_imports;
CREATE TRIGGER competition_imports_require_active_revoker
    BEFORE INSERT OR UPDATE OF revoked_by ON competition_imports
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('revoked_by');

ALTER TABLE competition_submissions
    ADD COLUMN IF NOT EXISTS import_id UUID,
    ADD COLUMN IF NOT EXISTS external_rank INTEGER;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_import_id_fkey'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_import_id_fkey
            FOREIGN KEY (import_id, competition_id, stage_id) REFERENCES competition_imports (id, competition_id, stage_id) NOT VALID;
    END IF;
    -- An imported row names its import both ways, and says something.
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_import_check'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_import_check
            CHECK (CASE WHEN import_id IS NULL THEN source NOT LIKE 'import:%'
                ELSE source = 'import:' || import_id::text AND (value IS NOT NULL OR verdict IS NOT NULL) END) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_external_rank_check'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_external_rank_check
            CHECK (external_rank IS NULL OR (external_rank >= 1 AND value IS NOT NULL)) NOT VALID;
    END IF;
END
$$;

-- squawk-ignore require-concurrent-index-creation -- no row has an import yet, so the index is empty, and the ALTER above already locks the table in this transaction
CREATE INDEX IF NOT EXISTS competition_submissions_import_idx
    ON competition_submissions (import_id) WHERE import_id IS NOT NULL;

-- One live score per Entrant and Stage, typed in or imported: an imported
-- total is corrected as a typed one is. The index keeps its name: core
-- recognizes a race of two scores by it, the release before too.
-- squawk-ignore require-concurrent-index-creation -- the table holds rows written by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competition_submissions_live_total_idx
    ON competition_submissions (stage_id, entrant_id)
    WHERE source <> 'native' AND item_id IS NULL AND revoked_at IS NULL;
-- squawk-ignore require-concurrent-index-deletion -- in one transaction with its successor, so no moment is without the rule
DROP INDEX IF EXISTS competition_submissions_live_manual_idx;
-- squawk-ignore renaming-object -- the name the released code knows
ALTER INDEX competition_submissions_live_total_idx RENAME TO competition_submissions_live_manual_idx;
