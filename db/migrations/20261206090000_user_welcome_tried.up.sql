-- The person's Welcome mail's pending try (docs/user-sync.md): the user sync
-- sends it under an Idempotency-Key and marks the row (welcome_sent_at) once
-- SkyNotify took it, trying again after a try that may have gone.
-- welcome_tried_at is the first such try, so the tries stop before SkyNotify
-- forgets the key; welcome_try_id is the key's random part (SkyNotify's
-- contract keeps people out of keys: not the person's id). Both empty when no
-- try is pending. No personal data.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS welcome_tried_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS welcome_try_id UUID;
