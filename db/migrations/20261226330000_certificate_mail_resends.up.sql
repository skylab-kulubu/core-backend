-- Sending one certificate's mail again (docs/certificate-mail.md "Resend"):
-- each time it was asked for, when, whether it queued a mail (false: one was
-- waiting already) and the digest of the request's Idempotency-Key, never the
-- key. A repeated request writes no second mail, and what was queued in the
-- last hour and day bounds how often one certificate is sent again.
--
-- It holds no person, and a row goes with its certificate. The release before
-- reads and writes none of it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS certificate_mail_resends (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    certificate_id UUID NOT NULL REFERENCES certificates (id) ON DELETE CASCADE,
    queued BOOLEAN NOT NULL,
    request_hash TEXT
        CONSTRAINT certificate_mail_resends_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS certificate_mail_resends_request_key
    ON certificate_mail_resends (certificate_id, request_hash) WHERE request_hash IS NOT NULL;
CREATE INDEX IF NOT EXISTS certificate_mail_resends_recent_idx
    ON certificate_mail_resends (certificate_id, created_at);
