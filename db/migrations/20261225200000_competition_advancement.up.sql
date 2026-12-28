-- Several Stages in one Competition (docs/competitions.md "Several Stages"):
-- who advanced from a Stage to the next one, and how the published result is
-- made of the Stages.
--
-- A row of competition_advancements is one advancement: by which rule, why,
-- and once taken back, who took it back and why. It is a ledger row: it is
-- never edited or deleted, and neither are its Entrants. A Stage has one live
-- advancement at most.
--
-- competitions.composite is NULL while the last Stage decides, which is what
-- every Competition there is does; weight is a Stage's percent in a weighted
-- sum, in thousandths. A Stage that was put up by mistake or never held gets
-- archived_at and counts nowhere. The release before writes none of the new
-- columns and reads the first Stage alone, which is never archived.
--
-- The kinds of the lifecycle record come NOT VALID; 20261225200100 validates
-- them.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competitions
    ADD COLUMN IF NOT EXISTS composite JSONB
        CONSTRAINT competitions_composite_check
        CHECK (composite IS NULL OR COALESCE(composite->>'kind', '') IN ('weighted_sum', 'rank_points'));

ALTER TABLE competition_stages
    ADD COLUMN IF NOT EXISTS weight BIGINT
        CONSTRAINT competition_stages_weight_check
        CHECK (weight BETWEEN 0 AND 100000),
    ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ
        CONSTRAINT competition_stages_archived_check
        CHECK (archived_at IS NULL OR position > 1);

-- How a published version was made of several Stages, with their names and
-- weights at that moment; NULL when one Stage decided.
ALTER TABLE competition_results
    ADD COLUMN IF NOT EXISTS composite JSONB
        CONSTRAINT competition_results_composite_check
        CHECK (composite IS NULL OR jsonb_typeof(composite) = 'object');

CREATE TABLE IF NOT EXISTS competition_advancements (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    stage_id UUID NOT NULL,
    to_stage_id UUID NOT NULL,
    rule TEXT NOT NULL CHECK (rule IN ('top_n', 'threshold', 'manual')),
    -- What the rule asked for: the last place that advances, or the lowest
    -- score in thousandths of a point.
    top_n INTEGER CHECK (top_n >= 1),
    threshold BIGINT,
    reason TEXT NOT NULL CHECK (btrim(reason) <> '' AND char_length(reason) <= 1000),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    recorded_by UUID REFERENCES users (id) ON DELETE SET NULL,
    actor_basis TEXT CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    revoked_at TIMESTAMPTZ,
    revoked_by UUID REFERENCES users (id) ON DELETE SET NULL,
    revoke_reason TEXT CHECK (btrim(revoke_reason) <> '' AND char_length(revoke_reason) <= 1000),
    revoked_basis TEXT CHECK (revoked_basis IN ('privileged', 'leader', 'member_setting', 'staff')),
    CONSTRAINT competition_advancements_rule_params_check CHECK ((rule = 'top_n') = (top_n IS NOT NULL)
        AND (rule = 'threshold') = (threshold IS NOT NULL)),
    CONSTRAINT competition_advancements_revocation_check CHECK ((revoked_at IS NULL) = (revoke_reason IS NULL)
        AND (revoked_at IS NOT NULL OR (revoked_by IS NULL AND revoked_basis IS NULL))),
    CONSTRAINT competition_advancements_stages_check CHECK (stage_id <> to_stage_id),
    CONSTRAINT competition_advancements_competition_key UNIQUE (id, competition_id),
    FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id),
    FOREIGN KEY (to_stage_id, competition_id) REFERENCES competition_stages (id, competition_id)
);
COMMENT ON TABLE competition_advancements IS
    'Who advanced from a competition Stage to the next (docs/competitions.md "Several Stages"): a ledger, taken back and never edited.';

CREATE INDEX IF NOT EXISTS competition_advancements_competition_idx ON competition_advancements (competition_id, recorded_at);
CREATE UNIQUE INDEX IF NOT EXISTS competition_advancements_live_key ON competition_advancements (stage_id) WHERE revoked_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS competition_advancements_live_target_key ON competition_advancements (to_stage_id) WHERE revoked_at IS NULL;

-- The Entrants an advancement took to the next Stage.
CREATE TABLE IF NOT EXISTS competition_advancement_entrants (
    advancement_id UUID NOT NULL,
    competition_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    -- Its place in the list: by the Stage's ranking then, a manual rule's as
    -- the organizer named them.
    position INTEGER NOT NULL CHECK (position >= 1),
    PRIMARY KEY (advancement_id, entrant_id),
    FOREIGN KEY (advancement_id, competition_id) REFERENCES competition_advancements (id, competition_id),
    FOREIGN KEY (entrant_id, competition_id) REFERENCES competition_entrants (id, competition_id)
);
COMMENT ON TABLE competition_advancement_entrants IS
    'The Entrants of a competition_advancements row; written with it and never changed.';

DROP TRIGGER IF EXISTS competition_advancements_append_only ON competition_advancements;
CREATE TRIGGER competition_advancements_append_only
    BEFORE UPDATE OR DELETE ON competition_advancements
    FOR EACH ROW EXECUTE FUNCTION public.competition_ledger_append_only();
DROP TRIGGER IF EXISTS competition_advancements_require_active_recorder ON competition_advancements;
CREATE TRIGGER competition_advancements_require_active_recorder
    BEFORE INSERT OR UPDATE OF recorded_by ON competition_advancements
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('recorded_by');
DROP TRIGGER IF EXISTS competition_advancements_require_active_revoker ON competition_advancements;
CREATE TRIGGER competition_advancements_require_active_revoker
    BEFORE INSERT OR UPDATE OF revoked_by ON competition_advancements
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('revoked_by');

CREATE OR REPLACE FUNCTION public.competition_advancement_entrants_fixed()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'who advanced is never edited; the advancement is taken back'
        USING ERRCODE = '23514', CONSTRAINT = 'competition_ledger_append_only';
END
$$;
DROP TRIGGER IF EXISTS competition_advancement_entrants_append_only ON competition_advancement_entrants;
CREATE TRIGGER competition_advancement_entrants_append_only
    BEFORE UPDATE OR DELETE ON competition_advancement_entrants
    FOR EACH ROW EXECUTE FUNCTION public.competition_advancement_entrants_fixed();

-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken', 'results_imported', 'import_reverted', 'emails_exported',
        'stage_added', 'stage_archived', 'stage_advanced', 'advancement_revoked')) NOT VALID;
