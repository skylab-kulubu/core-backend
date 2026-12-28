-- A Competition's published results (docs/competitions.md "Result
-- publication"): each publication is a version of its own, a snapshot of the
-- standings with the names as they were. A correction is a new version with
-- its reason; no version is edited or deleted. standings_hash is the digest
-- of the places and scores, to tell a version that would change nothing.
-- tie_keys and breakdown keep what the place and the score came from.
--
-- competitions.public_results is whether the public pages may show the last
-- version. competition_entrants.name_hidden is a person's objection to their
-- name in the published results: it outlives every version. Both defaults are
-- constant, so no row is rewritten. New tables and two columns: the release
-- before runs on the new schema and writes neither.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competitions
    ADD COLUMN IF NOT EXISTS public_results BOOLEAN NOT NULL DEFAULT true;

ALTER TABLE competition_entrants
    ADD COLUMN IF NOT EXISTS name_hidden BOOLEAN NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS competition_results (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    version INTEGER NOT NULL CHECK (version >= 1),
    stage_id UUID NOT NULL,
    strategy TEXT NOT NULL CHECK (strategy ~ '^[a-z][a-z_]{0,31}$'),
    -- The moment of the row, not of its transaction: a version published
    -- after another waited for the same Competition is the later one.
    published_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    published_by UUID REFERENCES users (id) ON DELETE SET NULL,
    actor_basis TEXT NOT NULL
        CONSTRAINT competition_results_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    reason TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 1000),
    standings_hash TEXT NOT NULL CHECK (standings_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT competition_results_correction_has_reason
        CHECK (version = 1 OR btrim(reason) <> ''),
    CONSTRAINT competition_results_version_key UNIQUE (competition_id, version),
    FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id)
);

CREATE TABLE IF NOT EXISTS competition_result_rows (
    result_id UUID NOT NULL REFERENCES competition_results (id),
    position INTEGER NOT NULL CHECK (position >= 1),
    rank INTEGER NOT NULL CHECK (rank >= 1),
    entrant_id UUID NOT NULL REFERENCES competition_entrants (id),
    display_name TEXT,
    name_state TEXT NOT NULL DEFAULT 'shown' CHECK (name_state IN ('shown', 'erased', 'hidden')),
    team_name TEXT CHECK (char_length(team_name) <= 200),
    score BIGINT NOT NULL,
    tie_keys JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(tie_keys) = 'object'),
    breakdown JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(breakdown) = 'object'),
    PRIMARY KEY (result_id, position),
    CONSTRAINT competition_result_rows_entrant_key UNIQUE (result_id, entrant_id),
    CONSTRAINT competition_result_rows_name_is_shown
        CHECK ((name_state = 'shown') = (display_name IS NOT NULL))
);

-- An Entrant's rows of every version: its name goes from all of them.
CREATE INDEX IF NOT EXISTS competition_result_rows_entrant_idx
    ON competition_result_rows (entrant_id);

-- A version is never edited or deleted. The one change it takes: its
-- publisher is forgotten when their account is erased.
CREATE OR REPLACE FUNCTION public.competition_results_append_only()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE'
        OR (to_jsonb(NEW) - 'published_by') IS DISTINCT FROM (to_jsonb(OLD) - 'published_by')
        OR NEW.published_by IS NOT NULL
    THEN
        RAISE EXCEPTION 'a published competition result is never changed'
            USING ERRCODE = '23514', CONSTRAINT = 'competition_results_append_only';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS competition_results_append_only ON competition_results;
CREATE TRIGGER competition_results_append_only
    BEFORE UPDATE OR DELETE ON competition_results
    FOR EACH ROW EXECUTE FUNCTION public.competition_results_append_only();

-- The one change a row takes: its name goes, once, with the person's
-- account or on their objection. Its place and score stay.
CREATE OR REPLACE FUNCTION public.competition_result_rows_append_only()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    changeable CONSTANT TEXT[] := ARRAY['display_name', 'name_state'];
BEGIN
    IF TG_OP = 'DELETE'
        OR (to_jsonb(NEW) - changeable) IS DISTINCT FROM (to_jsonb(OLD) - changeable)
        OR OLD.name_state <> 'shown'
        OR NEW.name_state = 'shown'
        OR NEW.display_name IS NOT NULL
    THEN
        RAISE EXCEPTION 'a published competition result only loses a name'
            USING ERRCODE = '23514', CONSTRAINT = 'competition_result_rows_append_only';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS competition_result_rows_append_only ON competition_result_rows;
CREATE TRIGGER competition_result_rows_append_only
    BEFORE UPDATE OR DELETE ON competition_result_rows
    FOR EACH ROW EXECUTE FUNCTION public.competition_result_rows_append_only();

DROP TRIGGER IF EXISTS competition_results_require_active_publisher ON competition_results;
CREATE TRIGGER competition_results_require_active_publisher
    BEFORE INSERT OR UPDATE OF published_by ON competition_results
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('published_by');
