-- What makes a repeated adjustment request write one row (docs/competitions.md
-- "Penalties, bonuses and ties"): the digest of its Idempotency-Key, never
-- the key. A key is its author's in one Competition.
--
-- NULL on every row there is and on every row written without a key, so the
-- release before runs on the new schema. The append-only rule already keeps
-- a new column from being edited; an erased author's rows keep the digest,
-- which names nobody, and no request can match it any more.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_adjustments
    ADD COLUMN IF NOT EXISTS request_hash TEXT
        CONSTRAINT competition_adjustments_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$');

-- squawk-ignore require-concurrent-index-creation -- the table holds a few penalties written by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competition_adjustments_request_key
    ON competition_adjustments (competition_id, recorded_by, request_hash) WHERE request_hash IS NOT NULL;
