SET LOCAL lock_timeout = '5s';

-- The News publisher (docs/news-workflow.md "Publisher", ADR 0099 karar 4;
-- sky_lab_genel .scratch/icerik-platformu ticket 10): core writes the live
-- version of a News to inscribed's news collection, takes it off and brings
-- it back, from an outbox written in each transition's own transaction, and
-- checks every night that inscribed holds what core expects.
--
-- What this adds:
--   * news_publications: the outbox. A transition writes a job (upsert,
--     archive, restore) naming the News and the version; the publisher
--     takes the newest job of a News (the older ones are superseded),
--     writes the whole record with inscribed's version check and keeps what
--     it wrote (the data, its digest, inscribed's version). A job names only
--     a version that may go out (news_version_publishable, checked when it
--     is written).
--   * news.inscribed_digest: the digest of the data core last wrote;
--     news.sync_failing_since: since when the News's job fails (an hour of
--     failure, or a job that stopped): the panel's "Yayın bekliyor".
--   * news_consistency_checks: the nightly (and on demand) comparison of
--     inscribed with core: counts and ids only.
--   * news_notices.kind sync_failing (news.sync-failing, to YK) and
--     sync_drift (news.sync-drift: a record someone else wrote, written
--     over by core).
--
-- The release before neither reads nor writes the new table and columns.
-- No row is written by this migration: a News that went live before the
-- publisher (inscribed_state none) is found by the first consistency check.

ALTER TABLE news ADD COLUMN IF NOT EXISTS inscribed_digest TEXT;
ALTER TABLE news ADD COLUMN IF NOT EXISTS sync_failing_since TIMESTAMPTZ;
ALTER TABLE news DROP CONSTRAINT IF EXISTS news_inscribed_digest_check;
ALTER TABLE news ADD CONSTRAINT news_inscribed_digest_check CHECK (inscribed_digest IS NULL OR inscribed_digest ~ '^[0-9a-f]{64}$');
COMMENT ON COLUMN news.inscribed_digest IS
    'SHA-256 of the canonical JSON of the data the publisher last wrote to inscribed (lost answers and drift are told by it).';
COMMENT ON COLUMN news.sync_failing_since IS
    'Since when the News''s publication job fails (after an hour of failures, or at once when it stopped); NULL once inscribed has it.';

CREATE TABLE IF NOT EXISTS news_publications (
    id                UUID        PRIMARY KEY,
    -- The order jobs were written in: the newest job of a News wins.
    seq               BIGINT      GENERATED ALWAYS AS IDENTITY,
    news_id           UUID        NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    op                TEXT        NOT NULL,
    -- The transition that asked (published, restricted, unpublished,
    -- expired, featured_ended, archived) or the publisher's own
    -- (reapplied, refreshed, team_changed, media_ready).
    reason            TEXT        NOT NULL,
    version_id        UUID,
    version_number    INTEGER,
    created_at        TIMESTAMPTZ NOT NULL,
    -- pending: waits for the publisher; done: inscribed has what core
    -- wanted; superseded: a newer job of the News took its place; stopped:
    -- the publisher cannot go on without a person (its credentials, an
    -- address moved in inscribed, the collection gone): a newer job, or
    -- the consistency check's re-apply, takes its place.
    state             TEXT        NOT NULL DEFAULT 'pending',
    attempts          INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at   TIMESTAMPTZ NOT NULL,
    claimed_until     TIMESTAMPTZ,
    first_failed_at   TIMESTAMPTZ,
    -- The last failure's class (timeout, unreachable, server, unauthorized,
    -- forbidden, invalid, moved, alias, collection, conflict, core) and
    -- inscribed's status; never its text.
    last_error        TEXT,
    last_status       INTEGER,
    -- What the last attempt wrote: the record's data, the digest of its
    -- canonical JSON, the version core expected and the one inscribed
    -- answered.
    data              JSONB,
    data_digest       TEXT,
    expected_version  BIGINT,
    inscribed_version BIGINT,
    -- The record someone else had written that the publisher wrote core's
    -- over (drift): kept with the job, for YK to see what was there.
    overwritten       JSONB,
    -- How it ended: written, unchanged, lost_response, drift, recreated,
    -- archived, missing, superseded, skipped, stopped.
    outcome           TEXT,
    done_at           TIMESTAMPTZ,
    CONSTRAINT news_publications_seq_key UNIQUE (seq),
    CONSTRAINT news_publications_op_check CHECK (op IN ('upsert', 'archive', 'restore')),
    CONSTRAINT news_publications_reason_check CHECK (reason ~ '^[a-z][a-z_]{0,39}$'),
    CONSTRAINT news_publications_state_check CHECK (state IN ('pending', 'done', 'superseded', 'stopped')),
    CONSTRAINT news_publications_version_check CHECK (op = 'archive' OR version_id IS NOT NULL),
    CONSTRAINT news_publications_done_check CHECK ((state = 'pending') = (done_at IS NULL)),
    CONSTRAINT news_publications_attempts_check CHECK (attempts >= 0),
    CONSTRAINT news_publications_error_check CHECK (last_error IS NULL OR last_error ~ '^[a-z_]{1,40}$'),
    CONSTRAINT news_publications_outcome_check CHECK (outcome IS NULL OR outcome ~ '^[a-z_]{1,40}$'),
    CONSTRAINT news_publications_digest_check CHECK (data_digest IS NULL OR data_digest ~ '^[0-9a-f]{64}$'),
    CONSTRAINT news_publications_data_check CHECK ((data IS NULL OR jsonb_typeof(data) = 'object')
        AND (overwritten IS NULL OR jsonb_typeof(overwritten) = 'object')),
    -- A job names a version of its own News.
    CONSTRAINT news_publications_version_fk FOREIGN KEY (news_id, version_id)
        REFERENCES news_versions (news_id, id) ON DELETE CASCADE
);
COMMENT ON TABLE news_publications IS
    'The News publisher''s outbox (docs/news-workflow.md "Publisher"): a job per transition that changes what readers get, written in its transaction; the newest of a News is written to inscribed whole, with inscribed''s version check. Done jobs are kept 30 days.';
CREATE INDEX IF NOT EXISTS news_publications_due_idx ON news_publications (next_attempt_at, seq) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS news_publications_news_idx ON news_publications (news_id, seq);
CREATE INDEX IF NOT EXISTS news_publications_done_idx ON news_publications (done_at) WHERE done_at IS NOT NULL;

-- A job names only a version that may go out (ticket 09's
-- news_version_publishable: approved by YK, or a narrowing of one, approved
-- for later or live): a mutation that skips the approval never reaches the
-- publisher. A job is written once: only its progress changes.
CREATE OR REPLACE FUNCTION news_publications_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND (NEW.id, NEW.news_id, NEW.op, NEW.reason, NEW.version_id, NEW.version_number, NEW.created_at, NEW.seq)
        IS DISTINCT FROM (OLD.id, OLD.news_id, OLD.op, OLD.reason, OLD.version_id, OLD.version_number, OLD.created_at, OLD.seq) THEN
        RAISE EXCEPTION 'news_publications_job: a job names what it was written for, once'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_publications_job';
    END IF;
    IF TG_OP = 'INSERT' AND NEW.version_id IS NOT NULL AND NOT news_version_publishable(NEW.version_id) THEN
        RAISE EXCEPTION 'news_publications_publishable: a job names only a version that may go out'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_publications_publishable';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS news_publications_guard ON news_publications;
CREATE TRIGGER news_publications_guard
    BEFORE INSERT OR UPDATE ON news_publications
    FOR EACH ROW EXECUTE FUNCTION news_publications_guard();

-- The consistency checks (spec §9.1 "Tutarlılık denetimi"): inscribed's
-- news records against what core expects, every night and when YK asks.
-- The report is counts, News ids and slugs: no person, no text.
CREATE TABLE IF NOT EXISTS news_consistency_checks (
    id          UUID        PRIMARY KEY,
    -- nightly (one a night, by its date in Europe/Istanbul) or manual.
    trigger     TEXT        NOT NULL,
    night       DATE,
    started_at  TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ,
    report      JSONB,
    -- Why the check could not run to its end (a class), when it could not.
    error       TEXT,
    CONSTRAINT news_consistency_checks_trigger_check CHECK (trigger IN ('nightly', 'manual')),
    CONSTRAINT news_consistency_checks_night_check CHECK ((trigger = 'nightly') = (night IS NOT NULL)),
    CONSTRAINT news_consistency_checks_report_check CHECK (report IS NULL OR jsonb_typeof(report) = 'object'),
    CONSTRAINT news_consistency_checks_error_check CHECK (error IS NULL OR error ~ '^[a-z_]{1,40}$')
);
COMMENT ON TABLE news_consistency_checks IS
    'News consistency checks (docs/news-workflow.md "Consistency"): inscribed''s news records against core''s, nightly and on demand; counts, News ids and slugs. Kept 90 days.';
CREATE UNIQUE INDEX IF NOT EXISTS news_consistency_checks_night_idx ON news_consistency_checks (night) WHERE night IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_consistency_checks_started_idx ON news_consistency_checks (started_at DESC);

-- The publisher's notices to YK: a News's publication failed an hour, or
-- stopped (news.sync-failing); a record someone else wrote was written
-- over (news.sync-drift).
ALTER TABLE news_notices DROP CONSTRAINT IF EXISTS news_notices_kind_check;
ALTER TABLE news_notices ADD CONSTRAINT news_notices_kind_check CHECK (kind IN (
    'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted', 'sync_failing',
    'sync_drift'));
