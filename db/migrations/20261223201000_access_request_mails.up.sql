-- The access request mails waiting for SkyNotify (docs/access-requests.md):
-- one row per recipient, leased, retried with backoff and deleted once
-- sent, skipped or refused, at most 72 hours. Ids only.
--
-- Expand only: the release before this one neither reads nor writes the
-- table or the column.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS access_request_mails (
    id UUID PRIMARY KEY,
    -- Erasing the person deletes their requests, and the mails with them.
    request_id UUID NOT NULL REFERENCES access_requests (id) ON DELETE CASCADE,
    -- Null until the worker has found the approvers; it then puts one row
    -- for each in this one's place.
    recipient_id UUID,
    notice TEXT NOT NULL CHECK (notice IN ('new', 'reminder', 'denied', 'expired')),
    occurred_at TIMESTAMPTZ NOT NULL,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    claimed_at TIMESTAMPTZ,
    CONSTRAINT access_request_mails_recipient_check CHECK (recipient_id IS NOT NULL OR notice IN ('new', 'reminder'))
);
CREATE INDEX IF NOT EXISTS access_request_mails_due_idx ON access_request_mails (next_attempt_at);
CREATE INDEX IF NOT EXISTS access_request_mails_request_idx ON access_request_mails (request_id);
CREATE INDEX IF NOT EXISTS access_request_mails_recipient_idx ON access_request_mails (recipient_id) WHERE recipient_id IS NOT NULL;

-- When the approvers were reminded of a request that waits: once.
ALTER TABLE access_requests ADD COLUMN IF NOT EXISTS reminded_at TIMESTAMPTZ;
