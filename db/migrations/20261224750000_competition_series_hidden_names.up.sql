-- A person's name hidden in a whole Series (docs/competitions.md "Series",
-- "A hidden name"). The mark is on the person's Entrants, so no account or
-- e-mail is kept for it: who else is the same person is read from the Tickets,
-- and is forgotten with them.
--
-- The release before runs on the new schema: it leaves the mark false and
-- writes the audit kinds it knows.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_entrants
    ADD COLUMN IF NOT EXISTS name_hidden_in_series BOOLEAN NOT NULL DEFAULT false;

-- squawk-ignore require-concurrent-index-creation -- no Entrant is marked yet, so the index is empty, and the ALTER above already locks the table in this transaction
CREATE INDEX IF NOT EXISTS competition_entrants_hidden_in_series_idx
    ON competition_entrants (competition_id) WHERE name_hidden_in_series;

-- Every kind of the record so far, the teams' and the awards' included;
-- 20261224750100 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken')) NOT VALID;
