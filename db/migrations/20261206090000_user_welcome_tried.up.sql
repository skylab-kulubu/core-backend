-- When the person's Welcome mail was first tried (docs/user-sync.md): the
-- user sync sends it under the person's Idempotency-Key and marks the row
-- (welcome_sent_at) once SkyNotify took it, trying again after a try that
-- may have gone. This is the first such try, so the tries stop before
-- SkyNotify forgets the key; empty when no try is pending. A time, no
-- personal data.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS welcome_tried_at TIMESTAMPTZ;
