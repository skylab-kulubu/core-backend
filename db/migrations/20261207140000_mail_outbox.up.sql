SET LOCAL lock_timeout = '5s';

-- The mail outbox (docs/mail-outbox.md; sector alignment audit 2026-12, M10):
-- the mails core used to post once, inline, telling nobody when SkyNotify
-- was down, are written here in the transaction that makes them owed and
-- sent by a worker under an Idempotency-Key, retried with backoff:
--
--   * consent_confirmation: a pending contact consent's confirm link
--     (docs/contact-consents.md); ref_id is the contact_consents row;
--   * certificate_auto_finalized: an Event's publisher told that its
--     attendance closed by itself (docs/certificate-rule.md, S6); ref_id
--     is the finalization's certificate_batches row.
--
-- Ids only: the worker reads the address, name and variables when it
-- sends, so an erased person's row has nothing left to send. One row a
-- consent waits at a time, one ever a finalization.
--
-- The release before runs on the new schema: it neither writes nor reads
-- the table.
CREATE TABLE IF NOT EXISTS mail_outbox (
    id UUID PRIMARY KEY,
    kind TEXT NOT NULL,
    ref_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts INTEGER NOT NULL DEFAULT 0,
    first_tried_at TIMESTAMPTZ,
    claimed_until TIMESTAMPTZ,
    claim_token UUID,
    done_at TIMESTAMPTZ,
    outcome TEXT,
    error_code TEXT,
    CONSTRAINT mail_outbox_kind_check CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized')),
    CONSTRAINT mail_outbox_outcome_check CHECK (
        (done_at IS NULL AND outcome IS NULL)
        OR (done_at IS NOT NULL AND outcome IN ('sent', 'skipped', 'refused', 'expired')))
);
COMMENT ON TABLE mail_outbox IS
    'Mails owed and not yet taken by SkyNotify (docs/mail-outbox.md): ids only, sent under an Idempotency-Key with retries.';

CREATE UNIQUE INDEX IF NOT EXISTS mail_outbox_waiting_key ON mail_outbox (kind, ref_id) WHERE done_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS mail_outbox_auto_finalized_key ON mail_outbox (ref_id) WHERE kind = 'certificate_auto_finalized';
CREATE INDEX IF NOT EXISTS mail_outbox_due_idx ON mail_outbox (next_attempt_at) WHERE done_at IS NULL;
CREATE INDEX IF NOT EXISTS mail_outbox_done_idx ON mail_outbox (done_at) WHERE done_at IS NOT NULL;
