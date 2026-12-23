-- What makes a repeated bulk score request write its rows once
-- (docs/competitions.md "Writing several scores"): the digest of its
-- Idempotency-Key, never the key, on every row the request wrote. A key is
-- its author's in one Competition.
--
-- NULL on every row there is and on every row written without a key, so the
-- release before runs on the new schema. The append-only rule already keeps
-- a new column from being edited; an erased author's rows keep the digest,
-- which names nobody, and no request can match it any more.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_submissions
    ADD COLUMN IF NOT EXISTS request_hash TEXT
        CONSTRAINT competition_submissions_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$');

-- One row per Entrant of a request.
-- squawk-ignore require-concurrent-index-creation -- the table holds scores written by hand, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS competition_submissions_request_key
    ON competition_submissions (competition_id, recorded_by, request_hash, entrant_id) WHERE request_hash IS NOT NULL;
