-- Access reviews (docs/access-reviews.md): once a season, before it ends,
-- the people who manage a Team say of each member whether the membership
-- stays. A review's items are what Keycloak held when it opened. A reviewer
-- answers keep or remove; an item without an answer changes nothing.
--
-- Ids only: a person's name and address are read when an item is shown.
--
-- Expand only: the release before this one neither reads nor writes these
-- tables.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS access_reviews (
    id UUID PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('yearly', 'manual')),
    -- The season a yearly review closes with.
    season_id UUID,
    scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0
        AND scopes <@ ARRAY['team_member', 'role_group', 'app_assignment', 'admin']),
    -- A trial: its answers never take anyone out, whatever the mode is when
    -- it closes.
    dry_run BOOLEAN NOT NULL,
    opens_at TIMESTAMPTZ NOT NULL,
    -- The last moment an answer is taken; an early close moves it back.
    closes_at TIMESTAMPTZ NOT NULL,
    -- opening: its items are not written yet, or Keycloak could not be read
    -- whole. closing: no more answers, the ones given wait to be applied.
    status TEXT NOT NULL DEFAULT 'opening' CHECK (status IN ('opening', 'open', 'closing', 'closed')),
    -- Who started a manual one; NULL for core's own, and once that account
    -- is erased.
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL,
    -- When the items were written. NULL on a closed review: it never opened.
    opened_at TIMESTAMPTZ,
    -- The clients of core's app catalogue the realm had none of then: their
    -- app roles are not among the items.
    missing_apps TEXT[] NOT NULL DEFAULT '{}',
    -- When the items were last compared with Keycloak.
    checked_at TIMESTAMPTZ,
    closed_at TIMESTAMPTZ,
    -- Counts by Team and app, no person. Outlives the items.
    summary JSONB CHECK (jsonb_typeof(summary) = 'object' AND octet_length(summary::text) <= 262144),
    CONSTRAINT access_reviews_window_check CHECK (closes_at >= opens_at),
    CONSTRAINT access_reviews_season_check CHECK ((kind = 'yearly') = (season_id IS NOT NULL)),
    CONSTRAINT access_reviews_opened_check CHECK (status NOT IN ('open', 'closing') OR opened_at IS NOT NULL),
    CONSTRAINT access_reviews_closed_check CHECK ((status = 'closed') = (closed_at IS NOT NULL))
);
-- One review at a time, and one yearly review a season, whichever replica
-- or person starts it. One that closed without having opened is not the
-- season's.
CREATE UNIQUE INDEX IF NOT EXISTS access_reviews_one_open_idx ON access_reviews ((true)) WHERE status <> 'closed';
CREATE UNIQUE INDEX IF NOT EXISTS access_reviews_yearly_idx ON access_reviews (season_id)
    WHERE kind = 'yearly' AND (status <> 'closed' OR opened_at IS NOT NULL);

DROP TRIGGER IF EXISTS access_reviews_creator ON access_reviews;
CREATE TRIGGER access_reviews_creator
    BEFORE INSERT OR UPDATE OF created_by ON access_reviews
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('created_by');

CREATE TABLE IF NOT EXISTS access_review_items (
    id UUID PRIMARY KEY,
    review_id UUID NOT NULL REFERENCES access_reviews(id) ON DELETE CASCADE,
    scope TEXT NOT NULL CHECK (scope IN ('team_member', 'role_group', 'app_assignment', 'admin')),
    -- The Group the person is directly in, or the app role they hold
    -- directly. The path is refreshed when the Group is renamed or moved.
    group_id UUID,
    group_path TEXT CHECK (group_path LIKE '/%' AND char_length(group_path) <= 1024),
    client_id TEXT,
    role_name TEXT,
    -- No account guard: a member who never signed in to core has no row in
    -- users and is reviewed all the same. The writer takes the account lock
    -- and leaves out anyone being erased.
    user_id UUID NOT NULL,
    -- The last answer and who gave it. decided_by is NULL once that account
    -- is erased; the answer stays.
    decision TEXT CHECK (decision IN ('keep', 'remove')),
    decided_by UUID,
    decided_at TIMESTAMPTZ,
    -- When core found the membership or the assignment gone. It stays gone:
    -- a person added again waits for the next review.
    gone_at TIMESTAMPTZ,
    applied_at TIMESTAMPTZ,
    apply_outcome TEXT CHECK (apply_outcome IN ('removed', 'gone', 'skipped_reviewer_lost_right', 'skipped_now_management',
        'skipped_added_again', 'skipped_last_admin', 'failed')),
    apply_attempts SMALLINT NOT NULL DEFAULT 0 CHECK (apply_attempts >= 0),
    CONSTRAINT access_review_items_target_check CHECK (
        CASE WHEN scope = 'app_assignment'
            THEN client_id IS NOT NULL AND role_name IS NOT NULL AND group_id IS NULL AND group_path IS NULL
            ELSE group_id IS NOT NULL AND group_path IS NOT NULL AND client_id IS NULL AND role_name IS NULL
        END),
    CONSTRAINT access_review_items_decided_check CHECK ((decision IS NULL) = (decided_at IS NULL)),
    CONSTRAINT access_review_items_decider_check CHECK (decided_by IS NULL OR decision IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS access_review_items_member_idx
    ON access_review_items (review_id, group_id, user_id) WHERE group_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS access_review_items_assignment_idx
    ON access_review_items (review_id, client_id, role_name, user_id) WHERE client_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS access_review_items_user_idx ON access_review_items (user_id);
CREATE INDEX IF NOT EXISTS access_review_items_decider_idx ON access_review_items (decided_by) WHERE decided_by IS NOT NULL;

DROP TRIGGER IF EXISTS access_review_items_decider ON access_review_items;
CREATE TRIGGER access_review_items_decider
    BEFORE INSERT OR UPDATE OF decided_by ON access_review_items
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('decided_by');
