-- Finds an Event's certificate jobs, by Ticket (the attendance list's latest
-- job of each Ticket and the Event's job counts).
--
-- CREATE INDEX CONCURRENTLY: building it holds up no read or write. It cannot
-- run in a transaction, so this file is that one statement; the migration
-- tool drops an invalid index a stopped build left before it runs this again
-- (migrate.concurrentIndexes).
-- squawk-ignore require-lock-timeout -- a concurrent build runs outside a transaction, alone in its file, and holds up no read or write
CREATE INDEX CONCURRENTLY IF NOT EXISTS certificate_jobs_event_idx ON certificate_jobs (event_id, ticket_id);
