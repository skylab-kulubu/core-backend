-- The access request mails waiting for SkyNotify (docs/access-requests.md):
-- one row per request and recipient, leased, retried with backoff and
-- deleted once sent, skipped or refused, at most 72 hours after it could
-- go. Ids only.
--
-- Expand only: the release before this one neither reads nor writes the
-- tables or the column.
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
    -- Set while a worker has the row, and still when that worker stopped.
    claimed_at TIMESTAMPTZ,
    -- The approvers who had a row of their own for this notice of the request:
    -- when one may not decide any more and the approvers are found again,
    -- only the others get a row.
    found UUID[] NOT NULL DEFAULT '{}',
    CONSTRAINT access_request_mails_recipient_check CHECK (recipient_id IS NOT NULL OR notice IN ('new', 'reminder'))
);
CREATE INDEX IF NOT EXISTS access_request_mails_due_idx ON access_request_mails (next_attempt_at);
CREATE INDEX IF NOT EXISTS access_request_mails_request_idx ON access_request_mails (request_id);
CREATE INDEX IF NOT EXISTS access_request_mails_recipient_idx ON access_request_mails (recipient_id) WHERE recipient_id IS NOT NULL;

-- An approver's turn: one mail in 24 hours has all that waits for them. The
-- row is deleted once both times have passed and no mail waits for them.
CREATE TABLE IF NOT EXISTS access_request_approvers (
    recipient_id UUID PRIMARY KEY,
    -- 24 hours after their last mail.
    quiet_until TIMESTAMPTZ NOT NULL,
    -- While a worker writes to them, and until a failed mail is tried again.
    claimed_until TIMESTAMPTZ NOT NULL
);

-- When the approvers were reminded of a request that waits: once.
ALTER TABLE access_requests ADD COLUMN IF NOT EXISTS reminded_at TIMESTAMPTZ;
