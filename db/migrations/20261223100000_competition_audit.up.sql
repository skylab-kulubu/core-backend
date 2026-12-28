-- A Competition's lifecycle record (docs/competitions.md "History"): who
-- created, edited, moved, archived or copied it, on what right and when.
-- Scores are not in it, their ledger is their own record; the Team audit
-- record is a Group's, not a Competition's, so this is a table of its own.
-- actor_basis is NULL for a change that came with the Event's (its
-- cancellation, its copy). The kinds an Entrant's withdrawal, publication,
-- staff and Series will write are listed already.
--
-- A new table: the release before runs on the new schema and writes no row.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_audit_events (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL REFERENCES competitions (id),
    kind TEXT NOT NULL,
    actor_id UUID REFERENCES users (id) ON DELETE SET NULL,
    actor_basis TEXT,
    -- The moment of the row, not of its transaction: the changes one
    -- transaction makes keep their order, and so do two that waited for the
    -- same Competition.
    at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    data JSONB NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'copied_from')),
    CONSTRAINT competition_audit_events_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    CONSTRAINT competition_audit_events_data_check CHECK (jsonb_typeof(data) = 'object')
);

CREATE INDEX IF NOT EXISTS competition_audit_events_competition_idx
    ON competition_audit_events (competition_id, at DESC, id DESC);

-- A row is never edited or deleted. The one change it takes: its actor is
-- forgotten when their account is erased.
CREATE OR REPLACE FUNCTION public.competition_audit_append_only()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE'
        OR (to_jsonb(NEW) - 'actor_id') IS DISTINCT FROM (to_jsonb(OLD) - 'actor_id')
        OR NEW.actor_id IS NOT NULL
    THEN
        RAISE EXCEPTION 'competition audit rows are only added'
            USING ERRCODE = '23514', CONSTRAINT = 'competition_audit_append_only';
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS competition_audit_events_append_only ON competition_audit_events;
CREATE TRIGGER competition_audit_events_append_only
    BEFORE UPDATE OR DELETE ON competition_audit_events
    FOR EACH ROW EXECUTE FUNCTION public.competition_audit_append_only();

DROP TRIGGER IF EXISTS competition_audit_events_require_active_actor ON competition_audit_events;
CREATE TRIGGER competition_audit_events_require_active_actor
    BEFORE INSERT OR UPDATE OF actor_id ON competition_audit_events
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('actor_id');
