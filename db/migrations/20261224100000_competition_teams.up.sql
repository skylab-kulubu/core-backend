-- Team Entrants (docs/competitions.md "Teams"): how many members a team
-- should have, a name of its own for each team of a Competition, the members'
-- names in a published result and the ones a person objected to, and the
-- lifecycle record's kinds for a team's changes.
--
-- The release before runs on the new schema: it makes no team, publishes no
-- member and writes the audit kinds it knows.
--
-- The constraints over the rows there are come NOT VALID, so no table is held
-- for a scan; 20261224100100 validates them.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competitions
    ADD COLUMN IF NOT EXISTS team_min INTEGER,
    ADD COLUMN IF NOT EXISTS team_max INTEGER;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competitions'::regclass AND conname = 'competitions_team_size_check'
    ) THEN
        ALTER TABLE competitions
            ADD CONSTRAINT competitions_team_size_check
            CHECK (team_min BETWEEN 1 AND 100 AND team_max BETWEEN 1 AND 100 AND team_min <= team_max) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_entrants'::regclass AND conname = 'competition_entrants_team_name_check'
    ) THEN
        ALTER TABLE competition_entrants
            ADD CONSTRAINT competition_entrants_team_name_check
            CHECK (kind <> 'team' OR (btrim(team_name) <> '' AND char_length(team_name) <= 100)) NOT VALID;
    END IF;
END
$$;

-- squawk-ignore require-concurrent-index-creation -- no team exists yet, so the index is empty, and the ALTER above already locks the table in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competition_entrants_team_name_key
    ON competition_entrants (competition_id, lower(team_name)) WHERE kind = 'team';

-- Every kind of the record so far, the ones the awards write included.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken')) NOT VALID;

-- Who was in a team when a version was published, by Ticket, with the name of
-- that moment. A person's own Entrant has none: their name is the row's.
CREATE TABLE IF NOT EXISTS competition_result_members (
    result_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    ticket_id UUID NOT NULL REFERENCES tickets (id),
    position INTEGER NOT NULL CHECK (position >= 1),
    display_name TEXT,
    name_state TEXT NOT NULL DEFAULT 'shown' CHECK (name_state IN ('shown', 'erased', 'hidden')),
    PRIMARY KEY (result_id, ticket_id),
    FOREIGN KEY (result_id, entrant_id) REFERENCES competition_result_rows (result_id, entrant_id),
    CONSTRAINT competition_result_members_name_is_shown
        CHECK ((name_state = 'shown') = (display_name IS NOT NULL))
);

-- A Ticket's rows of every version: its name goes from all of them.
CREATE INDEX IF NOT EXISTS competition_result_members_ticket_idx
    ON competition_result_members (ticket_id);

-- The one change a row takes: its name goes, once, as a result row's does.
CREATE OR REPLACE FUNCTION public.competition_result_members_append_only()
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
            USING ERRCODE = '23514', CONSTRAINT = 'competition_result_members_append_only';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS competition_result_members_append_only ON competition_result_members;
CREATE TRIGGER competition_result_members_append_only
    BEFORE UPDATE OR DELETE ON competition_result_members
    FOR EACH ROW EXECUTE FUNCTION public.competition_result_members_append_only();

-- The team members whose name no result of the Competition shows, on their
-- objection: it outlives every version and a change of team.
CREATE TABLE IF NOT EXISTS competition_hidden_members (
    competition_id UUID NOT NULL REFERENCES competitions (id),
    ticket_id UUID NOT NULL REFERENCES tickets (id),
    hidden_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (competition_id, ticket_id)
);
