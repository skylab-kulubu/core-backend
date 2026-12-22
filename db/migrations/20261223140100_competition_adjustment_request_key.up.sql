-- One adjustment per author and Idempotency-Key in a Competition
-- (docs/competitions.md "Penalties, bonuses and ties"). CREATE INDEX
-- CONCURRENTLY: building it never blocks a penalty being written. It cannot
-- run in a transaction, so this file is that one statement; the migration
-- tool drops an invalid index a stopped build left before it runs this again
-- (migrate.concurrentIndexes).
-- squawk-ignore require-lock-timeout -- the file is one statement outside a transaction, so no SET can precede it; its lock, waited for or held, blocks no read or write
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS competition_adjustments_request_key ON competition_adjustments (competition_id, recorded_by, request_hash) WHERE request_hash IS NOT NULL;
