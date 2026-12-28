-- The mails of the access reviews (docs/access-reviews.md#mails): who is
-- told that answers are due, and ADMIN and YK how a review ended. A row
-- lives until it is sent, 48 hours at most.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS access_review_mails (
    id UUID PRIMARY KEY,
    review_id UUID NOT NULL REFERENCES access_reviews(id) ON DELETE CASCADE,
    notice TEXT NOT NULL CHECK (notice IN ('opened', 'reminder', 'escalated', 'closing', 'summary')),
    -- No account guard: a reviewer who never signed in to core has no row in
    -- users. The writer takes the account lock and leaves out anyone being
    -- erased.
    recipient_id UUID NOT NULL,
    -- Counts and Teams' names, no person.
    content JSONB NOT NULL CHECK (jsonb_typeof(content) = 'object' AND octet_length(content::text) <= 262144),
    -- When it may go first; its age counts from here.
    due_at TIMESTAMPTZ NOT NULL,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    claimed_at TIMESTAMPTZ,
    CONSTRAINT access_review_mails_once UNIQUE (review_id, notice, recipient_id)
);
CREATE INDEX IF NOT EXISTS access_review_mails_due_idx ON access_review_mails (next_attempt_at);
CREATE INDEX IF NOT EXISTS access_review_mails_recipient_idx ON access_review_mails (recipient_id);

-- The last notice a review's mails were written for: each is written once.
ALTER TABLE access_reviews ADD COLUMN IF NOT EXISTS last_notice TEXT;
