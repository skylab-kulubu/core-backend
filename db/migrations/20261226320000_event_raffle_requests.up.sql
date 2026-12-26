-- What makes a repeated draw request one raffle (docs/raffle.md "Routes"):
-- the digest of its Idempotency-Key, never the key. A key is its drawer's
-- on one Event.
--
-- NULL on every raffle there is and on every one drawn without a key, so
-- the release before runs on the new schema.
SET LOCAL lock_timeout = '5s';

ALTER TABLE event_raffles
    ADD COLUMN IF NOT EXISTS request_hash TEXT
        CONSTRAINT event_raffles_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$');

-- squawk-ignore require-concurrent-index-creation -- the table holds a few raffles drawn by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS event_raffles_request_key
    ON event_raffles (event_id, drawn_by, request_hash) WHERE request_hash IS NOT NULL;
