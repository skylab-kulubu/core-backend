-- One summary a Ticket a day (docs/attendance-mail.md): what planning a day
-- again meets, and how the worker finds the day's rows of one address.
--
-- CREATE INDEX CONCURRENTLY: building it never blocks a scan at the door. It
-- cannot run in a transaction, so this file is that one statement; the
-- migration tool drops an invalid index a stopped build left before it runs
-- this again (migrate.concurrentIndexes).
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS attendance_mails_summary_key ON attendance_mails (event_day_id, ticket_id) WHERE kind = 'summary';
