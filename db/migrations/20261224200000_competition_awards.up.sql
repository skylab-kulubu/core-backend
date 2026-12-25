-- Awards (docs/competitions.md "Awards"): a Competition's titles, by a range
-- of places or given to an Entrant by hand. competition_result_rows.awards
-- keeps the ones a published row got, [{id, title}], with their titles at the
-- publication; the row's guard lets nobody change it.
--
-- The release before runs on the new schema: it publishes rows without an
-- award, and writes no kind that is new here.
--
-- The checks over the rows there are come NOT VALID, so neither table is held
-- for a scan; 20261224200100 validates them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_awards (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL REFERENCES competitions (id),
    title TEXT NOT NULL CHECK (btrim(title) <> '' AND char_length(title) <= 200),
    kind TEXT NOT NULL CHECK (kind IN ('rank_range', 'manual')),
    -- The first and last place of a rank_range one.
    rank_from INTEGER,
    rank_to INTEGER,
    position INTEGER NOT NULL CHECK (position >= 1),
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_awards_competition_key UNIQUE (id, competition_id),
    CONSTRAINT competition_awards_ranks_check CHECK (
        CASE kind
            WHEN 'manual' THEN num_nonnulls(rank_from, rank_to) = 0
            ELSE num_nonnulls(rank_from, rank_to) = 2 AND rank_from >= 1 AND rank_to >= rank_from
        END)
);

CREATE INDEX IF NOT EXISTS competition_awards_competition_idx ON competition_awards (competition_id, position);

-- Who a manual award is given to. Who gave it is in the lifecycle record.
CREATE TABLE IF NOT EXISTS competition_award_recipients (
    award_id UUID NOT NULL,
    competition_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    given_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (award_id, entrant_id),
    FOREIGN KEY (award_id, competition_id) REFERENCES competition_awards (id, competition_id),
    FOREIGN KEY (entrant_id, competition_id) REFERENCES competition_entrants (id, competition_id)
);

ALTER TABLE competition_result_rows ADD COLUMN IF NOT EXISTS awards JSONB NOT NULL DEFAULT '[]'::jsonb;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_result_rows'::regclass AND conname = 'competition_result_rows_awards_check'
    ) THEN
        ALTER TABLE competition_result_rows
            ADD CONSTRAINT competition_result_rows_awards_check CHECK (jsonb_typeof(awards) = 'array') NOT VALID;
    END IF;
END
$$;

-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken')) NOT VALID;
