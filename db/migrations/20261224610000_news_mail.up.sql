SET LOCAL lock_timeout = '5s';

-- "Publish and e-mail" (docs/news-workflow.md "E-mail"): an approved News
-- goes out once, through SkyNotify, after inscribed has it.
--
--   * news_versions.leader_email: the request as the Leader passed a member's
--     version on, with the audience the member may not choose.
--   * news_versions.email_due: the approval kept the request and inscribed does
--     not have the version yet. The publisher's finished job turns it into a
--     news_mail_outbox row in its own transaction.
--   * news_mail_outbox: the sends, waiting, gone, given up or cancelled, with
--     what SkyNotify answered.
--
-- The release before neither reads nor writes any of it.
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS leader_email JSONB;
ALTER TABLE news_versions ADD COLUMN IF NOT EXISTS email_due BOOLEAN NOT NULL DEFAULT false;
COMMENT ON COLUMN news_versions.leader_email IS
    'The e-mail request as the Leader passed a member''s version on, with its audience; NULL: the version''s own.';
COMMENT ON COLUMN news_versions.email_due IS
    'The approved e-mail waits for inscribed to have the version; cleared when its news_mail_outbox row is written or the News is taken off.';

CREATE TABLE IF NOT EXISTS news_mail_outbox (
    id UUID PRIMARY KEY,
    news_id UUID NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    version_id UUID NOT NULL,
    version_number INT NOT NULL,
    -- members, or teams: with the Teams' ids sorted. One send per audience.
    audience_key TEXT NOT NULL,
    -- The same on every try: SkyNotify sends once under it.
    idempotency_key TEXT NOT NULL,
    audience JSONB NOT NULL,
    -- The Teams' Group paths, read at the first try and kept.
    team_paths TEXT[],
    format TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    preheader TEXT NOT NULL DEFAULT '',
    slug TEXT NOT NULL,
    inscribed_version BIGINT NOT NULL,
    self_approved BOOLEAN NOT NULL DEFAULT false,
    -- Dropped (NULL) by account erasure.
    approved_by UUID,
    requested_by UUID,
    state TEXT NOT NULL DEFAULT 'pending',
    created_at TIMESTAMPTZ NOT NULL,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    claimed_until TIMESTAMPTZ,
    attempts INT NOT NULL DEFAULT 0,
    -- A try got no answer: SkyNotify may have taken it.
    unanswered BOOLEAN NOT NULL DEFAULT false,
    last_status INT,
    last_code TEXT,
    done_at TIMESTAMPTZ,
    task_id UUID,
    sent_format TEXT,
    counts JSONB,
    delivery_status TEXT,
    recipients JSONB,
    checked_at TIMESTAMPTZ,
    check_at TIMESTAMPTZ,
    CONSTRAINT news_mail_outbox_idempotency_key UNIQUE (idempotency_key),
    CONSTRAINT news_mail_outbox_state_check CHECK (state IN ('pending', 'sent', 'failed', 'cancelled')),
    CONSTRAINT news_mail_outbox_done_check CHECK ((state = 'pending') = (done_at IS NULL)),
    CONSTRAINT news_mail_outbox_task_check CHECK (state <> 'sent' OR task_id IS NOT NULL),
    CONSTRAINT news_mail_outbox_format_check CHECK (format IN ('full', 'summary'))
);
-- A News goes to an audience once.
CREATE UNIQUE INDEX IF NOT EXISTS news_mail_outbox_audience_key ON news_mail_outbox (news_id, audience_key)
    WHERE state IN ('pending', 'sent');
CREATE INDEX IF NOT EXISTS news_mail_outbox_news_idx ON news_mail_outbox (news_id, created_at);
CREATE INDEX IF NOT EXISTS news_mail_outbox_due_idx ON news_mail_outbox (next_attempt_at) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS news_mail_outbox_check_idx ON news_mail_outbox (check_at) WHERE check_at IS NOT NULL;

-- The approvers are told of a mail that did not go. NOT VALID (no scan under
-- the ALTER's lock); 20261224611000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE news_notices DROP CONSTRAINT IF EXISTS news_notices_kind_check;
ALTER TABLE news_notices ADD CONSTRAINT news_notices_kind_check CHECK (kind IN (
    'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted', 'sync_failing',
    'sync_drift', 'mail_failed')) NOT VALID;
