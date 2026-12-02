SET LOCAL lock_timeout = '5s';

-- The News workflow (docs/news-workflow.md, ADR 0099; sky_lab_genel
-- .scratch/icerik-platformu ticket 09): submission, the Leader's review,
-- YK's approval, the schedule, the restrictive change, unpublishing,
-- archiving, and the notices that tell people. Every transition writes its
-- news_events row in its own transaction (ticket 08's table).
--
-- What this adds:
--   * news.expired_at: the live version's end passed and core took it off
--     the readers' surfaces (the scheduler).
--   * news_versions: how a version may go out (approval: 'approved' by YK,
--     or 'restricted', a narrowing of the live version that needs none),
--     YK's terms (approved_publish_at, approved_featured_until beside
--     ticket 08's approved_surfaces and approved_email), when it went live,
--     the reminder and the featuring's end.
--   * news_notices: the notices waiting for Notify (spec §7.5), written in
--     the transition's transaction.
--   * The guards: a submitted version's content never changes; a version
--     reaches approved or live only through YK's approval or as a narrowing
--     of an approved one; the record's pointers name versions in their
--     states; news_version_publishable() for the publisher's outbox
--     (ticket 10).
--
-- The release before neither reads nor writes the new columns and table;
-- its draft writes (state 'draft') pass every guard.

ALTER TABLE news ADD COLUMN IF NOT EXISTS expired_at TIMESTAMPTZ;
COMMENT ON COLUMN news.expired_at IS
    'When the live version''s end (expires_at) passed and the scheduler took the News off the readers'' surfaces; cleared when a new version goes live.';

ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS approval TEXT;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS restricted_from_version_id UUID;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS approved_publish_at TIMESTAMPTZ;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS approved_featured_until TIMESTAMPTZ;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS published_at TIMESTAMPTZ;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS reminded_at TIMESTAMPTZ;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS featured_ended_at TIMESTAMPTZ;
COMMENT ON COLUMN news_versions.approval IS
    'How the version may go out: approved (YK''s decision) or restricted (a narrowing of the live version, restricted_from_version_id, which needs none). NULL: it may not.';
COMMENT ON COLUMN news_versions.approved_publish_at IS
    'YK''s terms (with approved_surfaces, approved_email, approved_featured_until): what the publisher writes, never the content''s own. NULL: at the approval.';

ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_approval_check;
ALTER TABLE news_versions ADD CONSTRAINT news_versions_approval_check CHECK (
    (approval IS NULL OR approval IN ('approved', 'restricted'))
    -- Approved, live and superseded versions went through YK or narrow one
    -- that did.
    AND (state NOT IN ('approved', 'live', 'superseded') OR approval IS NOT NULL)
    AND (approval IS DISTINCT FROM 'approved' OR decided_at IS NOT NULL)
    AND (approval IS DISTINCT FROM 'restricted' OR restricted_from_version_id IS NOT NULL)
    AND (state NOT IN ('live', 'superseded') OR published_at IS NOT NULL));
ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_restricted_from_fk;
ALTER TABLE news_versions ADD CONSTRAINT news_versions_restricted_from_fk FOREIGN KEY (news_id, restricted_from_version_id)
    REFERENCES news_versions (news_id, id);
-- One live version per record.
CREATE UNIQUE INDEX IF NOT EXISTS news_versions_one_live_idx ON news_versions (news_id) WHERE state = 'live';
-- The scheduler's sweeps.
CREATE INDEX IF NOT EXISTS news_versions_due_idx ON news_versions (approved_publish_at) WHERE state = 'approved';
CREATE INDEX IF NOT EXISTS news_versions_waiting_idx ON news_versions (state, submitted_at)
    WHERE state IN ('leader_review', 'in_review');

-- A version that left the draft is a snapshot: its content never changes,
-- only its workflow columns (state, who reviewed and decided, YK's terms,
-- the reminder and the featuring's end) and its people (account erasure
-- sets them to NULL). The one other change is the Event's or the Season's
-- deletion: their foreign keys set event_id, season_id to NULL, which a
-- trigger does (pg_trigger_depth() > 1: the foreign key's action runs
-- this BEFORE trigger inside its own), never a statement. body_images is
-- ticket 11's column (the body's images); a name the table does not have
-- yet changes nothing.
CREATE OR REPLACE FUNCTION news_versions_frozen() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    frozen CONSTANT text[] := ARRAY['id', 'news_id', 'number', 'title', 'summary', 'body', 'cover', 'gallery',
        'attachments', 'links', 'cta', 'event_id', 'season_id', 'form_url', 'related_team_ids', 'tags', 'surfaces',
        'publish_at', 'expires_at', 'featured_until', 'seo', 'credits', 'email', 'change_note', 'created_at',
        'restricted_from_version_id', 'body_images'];
    old_content jsonb;
    new_content jsonb;
BEGIN
    IF OLD.state = 'draft' THEN
        RETURN NEW;
    END IF;
    old_content := to_jsonb(OLD);
    new_content := to_jsonb(NEW);
    IF pg_trigger_depth() > 1 THEN
        IF NEW.event_id IS NULL THEN
            old_content := old_content - 'event_id';
            new_content := new_content - 'event_id';
        END IF;
        IF NEW.season_id IS NULL THEN
            old_content := old_content - 'season_id';
            new_content := new_content - 'season_id';
        END IF;
    END IF;
    IF (SELECT jsonb_object_agg(key, value) FROM jsonb_each(old_content) WHERE key = ANY (frozen))
        IS DISTINCT FROM (SELECT jsonb_object_agg(key, value) FROM jsonb_each(new_content) WHERE key = ANY (frozen)) THEN
        RAISE EXCEPTION 'news_versions_frozen: a submitted version''s content never changes'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_frozen';
    END IF;
    IF NEW.created_by IS DISTINCT FROM OLD.created_by AND NEW.created_by IS NOT NULL THEN
        RAISE EXCEPTION 'news_versions_frozen: a submitted version''s author is only dropped'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_frozen';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS news_versions_frozen ON news_versions;
CREATE TRIGGER news_versions_frozen
    BEFORE UPDATE ON news_versions
    FOR EACH ROW EXECUTE FUNCTION news_versions_frozen();

-- A restrictive change only narrows (spec §7.3): its texts, links, call to
-- action, Event, Season, form, related Teams, tags, credits and search
-- texts are those of the version it narrows (its share image may go).
CREATE OR REPLACE FUNCTION news_version_narrows(v news_versions) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM news_versions r
        WHERE r.id = v.restricted_from_version_id AND r.news_id = v.news_id
          AND r.title = v.title AND r.summary = v.summary AND r.body = v.body AND r.links = v.links
          AND r.cta IS NOT DISTINCT FROM v.cta AND r.event_id IS NOT DISTINCT FROM v.event_id
          AND r.season_id IS NOT DISTINCT FROM v.season_id AND r.form_url IS NOT DISTINCT FROM v.form_url
          AND r.related_team_ids = v.related_team_ids AND r.tags = v.tags AND r.credits = v.credits
          AND (COALESCE(r.seo, '{}'::jsonb) - 'ogImageMediaId') = (COALESCE(v.seo, '{}'::jsonb) - 'ogImageMediaId'))
$$;

-- A version moves only along the workflow: draft to leader_review,
-- in_review or (a restrictive change) live; leader_review to in_review,
-- returned, rejected, withdrawn or dropped; in_review to approved,
-- returned, rejected, withdrawn or dropped; approved to live or withdrawn;
-- live to superseded. No version comes back to draft. approval is set
-- once: by YK's approval (in_review to approved) or by a restrictive
-- change (draft to live); YK's terms are written with it and never after.
-- An AFTER trigger: the row's own constraints (its state, its number)
-- answer first.
CREATE OR REPLACE FUNCTION news_versions_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.state = 'draft' AND NEW.approval IS NULL THEN
            RETURN NULL;
        END IF;
        IF NEW.state = 'live' AND NEW.approval = 'restricted' THEN
            IF NOT news_version_narrows(NEW) THEN
                RAISE EXCEPTION 'news_versions_restricted: a restrictive change keeps the texts of the version it narrows'
                    USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_restricted';
            END IF;
            RETURN NULL;
        END IF;
        RAISE EXCEPTION 'news_versions_guard: a version is written as a draft, or live only as a restrictive change'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_guard';
    END IF;

    IF NEW.state IS DISTINCT FROM OLD.state AND NOT (
        (OLD.state = 'draft' AND NEW.state IN ('leader_review', 'in_review'))
        OR (OLD.state = 'draft' AND NEW.state = 'live' AND NEW.approval = 'restricted')
        OR (OLD.state = 'leader_review' AND NEW.state IN ('in_review', 'returned', 'rejected', 'withdrawn', 'dropped'))
        OR (OLD.state = 'in_review' AND NEW.state IN ('approved', 'returned', 'rejected', 'withdrawn', 'dropped'))
        OR (OLD.state = 'approved' AND NEW.state IN ('live', 'withdrawn'))
        OR (OLD.state = 'live' AND NEW.state = 'superseded')) THEN
        RAISE EXCEPTION 'news_versions_transition: no workflow goes from % to %', OLD.state, NEW.state
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_transition';
    END IF;

    IF NEW.approval IS DISTINCT FROM OLD.approval AND NOT (
        OLD.approval IS NULL AND (
            (OLD.state = 'in_review' AND NEW.state = 'approved' AND NEW.approval = 'approved')
            OR (OLD.state = 'draft' AND NEW.state = 'live' AND NEW.approval = 'restricted'))) THEN
        RAISE EXCEPTION 'news_versions_approval: a version is approved only by YK''s decision, once'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_approval';
    END IF;
    IF NEW.approval = 'restricted' AND OLD.approval IS NULL AND NOT news_version_narrows(NEW) THEN
        RAISE EXCEPTION 'news_versions_restricted: a restrictive change keeps the texts of the version it narrows'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_restricted';
    END IF;
    IF OLD.approval IS NOT NULL AND (
        NEW.approved_surfaces IS DISTINCT FROM OLD.approved_surfaces
        OR NEW.approved_email IS DISTINCT FROM OLD.approved_email
        OR NEW.approved_publish_at IS DISTINCT FROM OLD.approved_publish_at
        OR NEW.approved_featured_until IS DISTINCT FROM OLD.approved_featured_until
        OR NEW.self_approved IS DISTINCT FROM OLD.self_approved
        OR NEW.decided_at IS DISTINCT FROM OLD.decided_at) THEN
        RAISE EXCEPTION 'news_versions_approval: YK''s terms never change after the approval'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_versions_approval';
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS news_versions_guard ON news_versions;
CREATE TRIGGER news_versions_guard
    AFTER INSERT OR UPDATE ON news_versions
    FOR EACH ROW EXECUTE FUNCTION news_versions_guard();

-- The record's pointers name versions in their states, checked when the
-- transaction commits (a transition moves several rows): the draft a
-- draft, the one waiting a version before a Leader or YK or approved for
-- later, the live one live.
CREATE OR REPLACE FUNCTION news_pointers_check() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    rec news%ROWTYPE;
BEGIN
    IF TG_TABLE_NAME = 'news' THEN
        SELECT * INTO rec FROM news WHERE id = NEW.id;
    ELSE
        SELECT * INTO rec FROM news WHERE id = NEW.news_id;
    END IF;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF rec.draft_version_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM news_versions WHERE id = rec.draft_version_id AND state = 'draft') THEN
        RAISE EXCEPTION 'news_pointers: the draft pointer names no draft' USING ERRCODE = 'check_violation', CONSTRAINT = 'news_pointers';
    END IF;
    IF rec.pending_version_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM news_versions WHERE id = rec.pending_version_id AND state IN ('leader_review', 'in_review', 'approved')) THEN
        RAISE EXCEPTION 'news_pointers: the pending pointer names no version waiting' USING ERRCODE = 'check_violation', CONSTRAINT = 'news_pointers';
    END IF;
    IF rec.live_version_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM news_versions WHERE id = rec.live_version_id AND state = 'live' AND approval IS NOT NULL) THEN
        RAISE EXCEPTION 'news_pointers: the live pointer names no live version' USING ERRCODE = 'check_violation', CONSTRAINT = 'news_pointers';
    END IF;
    IF EXISTS (SELECT 1 FROM news_versions WHERE news_id = rec.id AND state = 'live'
        AND id IS DISTINCT FROM rec.live_version_id) THEN
        RAISE EXCEPTION 'news_pointers: a live version the record does not point at' USING ERRCODE = 'check_violation', CONSTRAINT = 'news_pointers';
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS news_pointers_check ON news;
CREATE CONSTRAINT TRIGGER news_pointers_check
    AFTER INSERT OR UPDATE ON news
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION news_pointers_check();
DROP TRIGGER IF EXISTS news_versions_pointers_check ON news_versions;
CREATE CONSTRAINT TRIGGER news_versions_pointers_check
    AFTER INSERT OR UPDATE OF state ON news_versions
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION news_pointers_check();

-- What the publisher may write to inscribed (ticket 10's outbox checks
-- every job with it): a version YK approved, or a narrowing of one, that is
-- approved for later or live.
CREATE OR REPLACE FUNCTION news_version_publishable(version UUID) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM news_versions
        WHERE id = version AND approval IS NOT NULL AND state IN ('approved', 'live'))
$$;

-- The notices waiting for Notify (spec §7.5, ADR-0070): who is told of
-- what, written with the transition. The Leader's and YK's queue notices
-- wait 15 minutes and go as one; the restrictive changes go to YK once a
-- day. Ids and codes only: Notify reads the person's address itself.
CREATE TABLE IF NOT EXISTS news_notices (
    id            UUID        PRIMARY KEY,
    kind          TEXT        NOT NULL,
    news_id       UUID        NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    version_id    UUID,
    version_number INTEGER,
    -- leaders: the owner Team's Leaders; approvers: news:approve; person:
    -- one person (person_id).
    audience      TEXT        NOT NULL,
    team_group_id UUID,
    person_id     UUID,
    -- The decision a decided notice tells (forwarded, approved, returned,
    -- rejected) and whether the version's time had passed.
    decision      TEXT,
    late          BOOLEAN     NOT NULL DEFAULT false,
    created_at    TIMESTAMPTZ NOT NULL,
    due_at        TIMESTAMPTZ NOT NULL,
    attempts      INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ,
    claimed_until TIMESTAMPTZ,
    done_at       TIMESTAMPTZ,
    -- sent, unsent (no Notify to send with: logged and counted), failed
    -- (gave up after a day).
    outcome       TEXT,
    CONSTRAINT news_notices_kind_check CHECK (kind IN (
        'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted')),
    CONSTRAINT news_notices_audience_check CHECK (
        audience = 'leaders' AND team_group_id IS NOT NULL
        OR audience = 'approvers'
        OR audience = 'person'),
    CONSTRAINT news_notices_outcome_check CHECK (outcome IS NULL OR outcome IN ('sent', 'unsent', 'failed')),
    CONSTRAINT news_notices_done_check CHECK ((done_at IS NULL) = (outcome IS NULL))
);
COMMENT ON TABLE news_notices IS
    'News notices waiting for Notify (docs/news-workflow.md): kind, News, version, audience (a Team''s Leaders, the approvers, one person). Done rows are kept 30 days.';
CREATE INDEX IF NOT EXISTS news_notices_due_idx ON news_notices (due_at) WHERE done_at IS NULL;
CREATE INDEX IF NOT EXISTS news_notices_news_idx ON news_notices (news_id);
CREATE INDEX IF NOT EXISTS news_notices_person_idx ON news_notices (person_id) WHERE person_id IS NOT NULL;
