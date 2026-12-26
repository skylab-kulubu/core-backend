-- Who judges a Competition and the scores they give (docs/competition-judging.md).
-- Not the ledger (competition_submissions), which holds what organizers type
-- in and which nothing here reads or writes: a judge scores one version of
-- what an Entrant handed in (competition_submission_versions).
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

-- One row per person and Competition: taking a judge off fills revoked_at,
-- and assigning the same person again takes the row up again, so their scores
-- stay one judge's. The lifecycle record says who was assigned when.
-- stage_ids is which Stages they judge, empty for the whole Competition.
-- scores_excluded_at is since when an organizer leaves what the judge gave out
-- of the scores, whether they still judge or not.
-- user_id goes with the account or the retention sweep; the scores stay.
CREATE TABLE IF NOT EXISTS competition_judges (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL REFERENCES competitions (id),
    user_id UUID REFERENCES users (id) ON DELETE SET NULL,
    stage_ids UUID[] NOT NULL DEFAULT '{}',
    assigned_by UUID REFERENCES users (id) ON DELETE SET NULL,
    assigned_at TIMESTAMPTZ NOT NULL,
    revoked_by UUID REFERENCES users (id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ,
    scores_excluded_by UUID REFERENCES users (id) ON DELETE SET NULL,
    scores_excluded_at TIMESTAMPTZ,
    CONSTRAINT competition_judges_person_key UNIQUE (competition_id, user_id),
    CONSTRAINT competition_judges_revoked_check CHECK (revoked_at IS NOT NULL OR revoked_by IS NULL),
    CONSTRAINT competition_judges_scores_excluded_check CHECK (scores_excluded_at IS NOT NULL OR scores_excluded_by IS NULL)
);
COMMENT ON TABLE competition_judges IS
    'Who judges a Competition (docs/competition-judging.md), a row a person; one taken off is kept.';
-- A person's rows: their queue, account erasure.
CREATE INDEX IF NOT EXISTS competition_judges_user_idx ON competition_judges (user_id) WHERE user_id IS NOT NULL;

-- One row is what a judge gave one version at one time: scores holds a
-- criterion's Item id and its points in thousandths, pick the place among the
-- judge's own picks where they pick instead of scoring. Changing it revokes
-- the row, without its comment, and adds another.
CREATE TABLE IF NOT EXISTS competition_judge_scores (
    id UUID PRIMARY KEY,
    judge_id UUID NOT NULL REFERENCES competition_judges (id),
    version_id UUID NOT NULL REFERENCES competition_submission_versions (id),
    scores JSONB NOT NULL,
    pick INTEGER,
    comment TEXT NOT NULL DEFAULT '',
    recorded_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    CONSTRAINT competition_judge_scores_scores_check CHECK (jsonb_typeof(scores) = 'object'),
    CONSTRAINT competition_judge_scores_pick_check CHECK (pick >= 1),
    CONSTRAINT competition_judge_scores_comment_check
        CHECK (char_length(comment) <= 2000 AND (revoked_at IS NULL OR comment = ''))
);
COMMENT ON TABLE competition_judge_scores IS
    'What a judge gave a submission version (docs/competition-judging.md). Only added, revoked once, or emptied of its comment.';
CREATE UNIQUE INDEX IF NOT EXISTS competition_judge_scores_live_key
    ON competition_judge_scores (version_id, judge_id) WHERE revoked_at IS NULL;
-- A Competition's scores, by its judges, the revoked ones too.
CREATE INDEX IF NOT EXISTS competition_judge_scores_judge_idx ON competition_judge_scores (judge_id);

-- A judge who does not judge an Entrant, for good.
CREATE TABLE IF NOT EXISTS competition_judge_recusals (
    id UUID PRIMARY KEY,
    judge_id UUID NOT NULL REFERENCES competition_judges (id),
    entrant_id UUID NOT NULL REFERENCES competition_entrants (id),
    recused_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT competition_judge_recusals_entrant_key UNIQUE (judge_id, entrant_id)
);

CREATE OR REPLACE FUNCTION public.competition_judging_append_only()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE' OR TG_TABLE_NAME = 'competition_judge_recusals' THEN
        RAISE EXCEPTION 'a judge''s scores and recusals are never changed or deleted'
            USING ERRCODE = '23514', CONSTRAINT = 'competition_judging_append_only';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['comment', 'revoked_at']) IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['comment', 'revoked_at'])
        OR NEW.comment NOT IN (OLD.comment, '')
        OR (OLD.revoked_at IS NOT NULL AND NEW.revoked_at IS DISTINCT FROM OLD.revoked_at)
    THEN
        RAISE EXCEPTION 'a judge''s scores are only revoked, once, or emptied of their comment'
            USING ERRCODE = '23514', CONSTRAINT = 'competition_judging_append_only';
    END IF;
    RETURN NEW;
END
$$;

CREATE OR REPLACE TRIGGER competition_judge_scores_append_only
    BEFORE UPDATE OR DELETE ON competition_judge_scores
    FOR EACH ROW EXECUTE FUNCTION public.competition_judging_append_only();
CREATE OR REPLACE TRIGGER competition_judge_recusals_append_only
    BEFORE UPDATE OR DELETE ON competition_judge_recusals
    FOR EACH ROW EXECUTE FUNCTION public.competition_judging_append_only();

-- The account links are current-identity links. One guard per column, so
-- clearing one on an erasure does not check the others again.
CREATE OR REPLACE TRIGGER competition_judges_require_active_subject
    BEFORE INSERT OR UPDATE OF user_id ON competition_judges
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('user_id');
CREATE OR REPLACE TRIGGER competition_judges_require_active_assigner
    BEFORE INSERT OR UPDATE OF assigned_by ON competition_judges
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('assigned_by');
CREATE OR REPLACE TRIGGER competition_judges_require_active_revoker
    BEFORE INSERT OR UPDATE OF revoked_by ON competition_judges
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('revoked_by');
CREATE OR REPLACE TRIGGER competition_judges_require_active_excluder
    BEFORE INSERT OR UPDATE OF scores_excluded_by ON competition_judges
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('scores_excluded_by');
