-- Files of predictions scored against an answer key
-- (docs/competition-predictions.md): a Stage's key, and one row of
-- competition_predictions for each file an Entrant sent. Not the ledger
-- (competition_submissions): nothing here reads or writes it.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

-- split_seed decides which rows of the key are the public ones. It is as
-- secret as the key: who knows it can tell the two parts apart. metric is the
-- one the key was read for; the names of its columns and how many rows it has
-- are no secret, every file of predictions has them.
CREATE TABLE IF NOT EXISTS competition_metric_keys (
    stage_id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    media_id UUID NOT NULL REFERENCES media (id),
    split_seed BYTEA NOT NULL,
    metric TEXT NOT NULL,
    id_column TEXT NOT NULL,
    value_column TEXT NOT NULL,
    row_count INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_metric_keys_seed_check CHECK (octet_length(split_seed) = 32),
    CONSTRAINT competition_metric_keys_metric_check CHECK (metric IN ('accuracy', 'f1_macro', 'rmse', 'mae')),
    CONSTRAINT competition_metric_keys_columns_check
        CHECK (octet_length(id_column) BETWEEN 1 AND 200 AND octet_length(value_column) BETWEEN 1 AND 200),
    CONSTRAINT competition_metric_keys_rows_check CHECK (row_count BETWEEN 2 AND 200000),
    CONSTRAINT competition_metric_keys_stage_fkey
        FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS competition_metric_keys_media_key ON competition_metric_keys (media_id);

-- A queued row waits for the scorer, which claims it until claimed_until;
-- outages are the attempts that found the private storage down. The
-- scores are in thousandths. final_at: the Entrant chose it for the result.
-- A row outlives its file (media_id NULL: the account's erasure or the
-- retention sweep took it) and keeps its scores.
CREATE TABLE IF NOT EXISTS competition_predictions (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    stage_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    media_id UUID REFERENCES media (id),
    submitted_by UUID REFERENCES users (id) ON DELETE SET NULL,
    submitted_at TIMESTAMPTZ NOT NULL,
    state TEXT NOT NULL DEFAULT 'queued',
    failure TEXT,
    failure_line INTEGER,
    public_score BIGINT,
    private_score BIGINT,
    final_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0,
    outages INTEGER NOT NULL DEFAULT 0,
    claimed_until TIMESTAMPTZ,
    CONSTRAINT competition_predictions_state_check CHECK (state IN ('queued', 'scored', 'failed')),
    CONSTRAINT competition_predictions_file_check CHECK (state <> 'queued' OR media_id IS NOT NULL),
    CONSTRAINT competition_predictions_scores_check
        CHECK ((state = 'scored') = (public_score IS NOT NULL) AND (state = 'scored') = (private_score IS NOT NULL)),
    CONSTRAINT competition_predictions_failure_check
        CHECK ((state = 'failed') = (failure IS NOT NULL) AND char_length(failure) <= 32 AND (failure_line IS NULL OR state = 'failed')),
    CONSTRAINT competition_predictions_stage_fkey
        FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id),
    CONSTRAINT competition_predictions_entrant_fkey
        FOREIGN KEY (entrant_id, competition_id) REFERENCES competition_entrants (id, competition_id)
);
COMMENT ON TABLE competition_predictions IS
    'A file of predictions an Entrant sent for a Stage and what it was worth (docs/competition-predictions.md). private_score is nobody''s but the organizers'' before the result.';
-- A Competition's, an Entrant's in a Stage in their order, a person's own (for
-- account erasure), the scorer's queue and the lookups by Media.
CREATE INDEX IF NOT EXISTS competition_predictions_entrant_idx
    ON competition_predictions (competition_id, stage_id, entrant_id, submitted_at);
CREATE INDEX IF NOT EXISTS competition_predictions_submitter_idx
    ON competition_predictions (submitted_by) WHERE submitted_by IS NOT NULL;
CREATE INDEX IF NOT EXISTS competition_predictions_queue_idx
    ON competition_predictions (submitted_at, id) WHERE state = 'queued';
CREATE UNIQUE INDEX IF NOT EXISTS competition_predictions_media_key
    ON competition_predictions (media_id) WHERE media_id IS NOT NULL;

-- A current-identity link.
CREATE OR REPLACE TRIGGER competition_predictions_require_active_submitter
    BEFORE INSERT OR UPDATE OF submitted_by ON competition_predictions
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('submitted_by');

-- Both files are private Media of the purpose with their role's name
-- (config/media-purposes.json); the Stage owns the key's link, a prediction
-- its own.
CREATE OR REPLACE TRIGGER competition_metric_keys_attachments_insert
    AFTER INSERT ON competition_metric_keys REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_answer_key', 'competition_answer_key', 'stage_id', 'media_id');
CREATE OR REPLACE TRIGGER competition_metric_keys_attachments_update
    AFTER UPDATE ON competition_metric_keys REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_answer_key', 'competition_answer_key', 'stage_id', 'media_id');
CREATE OR REPLACE TRIGGER competition_metric_keys_attachments_delete
    AFTER DELETE ON competition_metric_keys REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_answer_key', 'competition_answer_key', 'stage_id', 'media_id');
CREATE OR REPLACE TRIGGER competition_predictions_attachments_insert
    AFTER INSERT ON competition_predictions REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_prediction', 'competition_prediction', 'id', 'media_id');
CREATE OR REPLACE TRIGGER competition_predictions_attachments_update
    AFTER UPDATE ON competition_predictions REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_prediction', 'competition_prediction', 'id', 'media_id');
CREATE OR REPLACE TRIGGER competition_predictions_attachments_delete
    AFTER DELETE ON competition_predictions REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_prediction', 'competition_prediction', 'id', 'media_id');

-- Keep every existing purpose and reject legacy uploads for the new roles.
DO $roles$
DECLARE
    pairs TEXT;
    strict_roles TEXT;
BEGIN
    SELECT string_agg(format('(%L, %L, %L)', t.owner_service, t.role, t.purpose), E',\n        '
               ORDER BY t.owner_service, t.role, t.purpose)
    INTO pairs
    FROM (
        SELECT f.owner_service, f.role, f.purpose FROM media_role_purposes() f
        UNION
        VALUES ('core', 'competition_answer_key', 'competition_answer_key'), ('core', 'competition_prediction', 'competition_prediction')
    ) t (owner_service, role, purpose);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_role_purposes()
RETURNS TABLE (owner_service TEXT, role TEXT, purpose TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, pairs);

    SELECT string_agg(format('(%L, %L)', t.owner_service, t.role), E',\n        ' ORDER BY t.owner_service, t.role)
    INTO strict_roles
    FROM (
        SELECT f.owner_service, f.role FROM media_roles_without_legacy() f
        UNION
        VALUES ('core', 'competition_answer_key'), ('core', 'competition_prediction')
    ) t (owner_service, role);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_roles_without_legacy()
RETURNS TABLE (owner_service TEXT, role TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, strict_roles);
END
$roles$;
