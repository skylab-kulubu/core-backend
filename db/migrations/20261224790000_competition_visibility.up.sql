-- Who sees a Stage's table before its result is published
-- (docs/competitions.md "Who sees the table"), and what the table of an
-- earlier moment is computed from: when a Competition was closed, and how a
-- Stage was scored before each change. The ledger, the Entrants and the
-- lifecycle record have their own times already.
--
-- Every table there is stays hidden, as before. The release before writes none
-- of this: a Competition it closes has no closed_at, and shows no table until
-- its result is published.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_stages
    ADD COLUMN IF NOT EXISTS visibility TEXT NOT NULL DEFAULT 'hidden'
        CONSTRAINT competition_stages_visibility_check
        CHECK (visibility IN ('hidden', 'live', 'frozen', 'participants')),
    ADD COLUMN IF NOT EXISTS freeze_at TIMESTAMPTZ
        CONSTRAINT competition_stages_freeze_check
        CHECK ((visibility = 'frozen') = (freeze_at IS NOT NULL));

ALTER TABLE competitions ADD COLUMN IF NOT EXISTS closed_at TIMESTAMPTZ;

-- The closed ones' moment is in the record; an Event's cancellation and its
-- undoing are no closing. One closed before there was a record has its last
-- change's.
UPDATE competitions c SET closed_at = COALESCE((
        SELECT max(a.at) FROM competition_audit_events a
        WHERE a.competition_id = c.id AND a.kind = 'status' AND a.data->>'to' = 'closed' AND a.data->>'from' <> 'cancelled'
    ), c.updated_at)
WHERE c.closed_at IS NULL AND (c.status = 'closed' OR c.status_before_event_cancel = 'closed');

-- A row is how the Stage was scored until replaced_at; items are its
-- questions, as the API answers them.
CREATE TABLE IF NOT EXISTS competition_stage_past_settings (
    id UUID PRIMARY KEY,
    stage_id UUID NOT NULL REFERENCES competition_stages (id),
    replaced_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    config_version INTEGER NOT NULL,
    strategy TEXT NOT NULL,
    config JSONB NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    starts_at TIMESTAMPTZ,
    ends_at TIMESTAMPTZ,
    items JSONB NOT NULL CHECK (jsonb_typeof(items) = 'array')
);

CREATE INDEX IF NOT EXISTS competition_stage_past_settings_stage_idx
    ON competition_stage_past_settings (stage_id, replaced_at);
