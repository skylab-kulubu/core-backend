-- What makes a repeated adjustment request write one row (docs/competitions.md
-- "Penalties, bonuses and ties"): the digest of its Idempotency-Key, never
-- the key. A key is its author's in one Competition.
--
-- NULL on every row there is and on every row written without a key, so the
-- release before runs on the new schema. The append-only rule already keeps
-- a new column from being edited; an erased author's rows keep the digest,
-- which names nobody, and no request can match it any more. The next
-- migration builds the index that keeps a key to one row.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_adjustments
    ADD COLUMN IF NOT EXISTS request_hash TEXT
        CONSTRAINT competition_adjustments_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$');
