-- Series (docs/competitions.md "Series"): a standing table over the
-- published results of a team's Competitions, by named periods or by Season.
-- Only the settings are stored; the table is computed when it is read.
--
-- The release before runs on the new schema: it leaves series_id empty, and
-- every audit row it writes is a Competition's.
--
-- The constraints over the rows there are come NOT VALID, so neither table is
-- held for a scan; 20261224000100 validates them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_series (
    id UUID PRIMARY KEY,
    slug TEXT NOT NULL
        CONSTRAINT competition_series_slug_key UNIQUE
        CONSTRAINT competition_series_slug_check
        CHECK (char_length(slug) <= 100 AND slug COLLATE "C" ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    name TEXT NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 200),
    owner_team TEXT NOT NULL CHECK (btrim(owner_team) <> ''),
    aggregation TEXT NOT NULL DEFAULT 'sum'
        CHECK (aggregation IN ('sum', 'best_n', 'rank_points', 'count_awards')),
    best_n INTEGER CHECK (best_n BETWEEN 1 AND 100),
    -- The points of the first, second, ... place.
    rank_points JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(rank_points) = 'array'),
    tie_rule TEXT NOT NULL DEFAULT 'shared' CHECK (tie_rule IN ('shared', 'more_rounds')),
    -- The scores its Competitions' score form offers.
    score_presets JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(score_presets) = 'array'),
    public BOOLEAN NOT NULL DEFAULT false,
    created_by UUID REFERENCES users (id) ON DELETE SET NULL,
    archived_at TIMESTAMPTZ,
    archived_by UUID REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_series_best_n_given CHECK (aggregation <> 'best_n' OR best_n IS NOT NULL),
    CONSTRAINT competition_series_rank_points_given
        CHECK (aggregation <> 'rank_points' OR rank_points <> '[]'::jsonb)
);

CREATE INDEX IF NOT EXISTS competition_series_owner_team_idx ON competition_series (owner_team, name);

-- The periods of a Series do not overlap: core writes the whole list at once,
-- holding the Series' row.
CREATE TABLE IF NOT EXISTS competition_series_periods (
    id UUID PRIMARY KEY,
    series_id UUID NOT NULL REFERENCES competition_series (id),
    slug TEXT NOT NULL CHECK (char_length(slug) <= 100 AND slug COLLATE "C" ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    name TEXT NOT NULL CHECK (btrim(name) <> '' AND char_length(name) <= 200),
    starts_on DATE NOT NULL,
    ends_on DATE NOT NULL,
    CONSTRAINT competition_series_periods_slug_key UNIQUE (series_id, slug),
    CONSTRAINT competition_series_periods_order CHECK (ends_on >= starts_on)
);

DROP TRIGGER IF EXISTS competition_series_require_active_creator ON competition_series;
CREATE TRIGGER competition_series_require_active_creator
    BEFORE INSERT OR UPDATE OF created_by ON competition_series
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('created_by');

DROP TRIGGER IF EXISTS competition_series_require_active_archiver ON competition_series;
CREATE TRIGGER competition_series_require_active_archiver
    BEFORE INSERT OR UPDATE OF archived_by ON competition_series
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('archived_by');

ALTER TABLE competitions ADD COLUMN IF NOT EXISTS series_id UUID;

-- squawk-ignore require-concurrent-index-creation -- the table holds the few competitions opened by hand, and the ALTER above already locks it in this transaction
CREATE INDEX IF NOT EXISTS competitions_series_idx ON competitions (series_id) WHERE series_id IS NOT NULL;

-- A Series' settings have the same lifecycle record as a Competition: a row
-- is the one's or the other's.
-- squawk-ignore ban-drop-not-null -- every reader looks rows up by competition_id, so none meets a Series' row
ALTER TABLE competition_audit_events ALTER COLUMN competition_id DROP NOT NULL;
ALTER TABLE competition_audit_events ADD COLUMN IF NOT EXISTS series_id UUID;

-- squawk-ignore require-concurrent-index-creation -- the table holds the few competitions' changes, and the ALTER above already locks it in this transaction
CREATE INDEX IF NOT EXISTS competition_audit_events_series_idx
    ON competition_audit_events (series_id, at DESC, id DESC) WHERE series_id IS NOT NULL;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competitions'::regclass AND conname = 'competitions_series_id_fkey'
    ) THEN
        ALTER TABLE competitions
            ADD CONSTRAINT competitions_series_id_fkey
            FOREIGN KEY (series_id) REFERENCES competition_series (id) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_audit_events'::regclass AND conname = 'competition_audit_events_series_id_fkey'
    ) THEN
        ALTER TABLE competition_audit_events
            ADD CONSTRAINT competition_audit_events_series_id_fkey
            FOREIGN KEY (series_id) REFERENCES competition_series (id) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_audit_events'::regclass AND conname = 'competition_audit_events_subject_check'
    ) THEN
        ALTER TABLE competition_audit_events
            ADD CONSTRAINT competition_audit_events_subject_check
            CHECK (num_nonnulls(competition_id, series_id) = 1) NOT VALID;
    END IF;
END
$$;
