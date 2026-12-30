-- Finds a User by school e-mail whatever its case (user.FindBySchoolEmail).
-- Users without one are left out: the query never asks for them.
--
-- CREATE INDEX CONCURRENTLY: building it holds up no read or write. It cannot
-- run in a transaction, so this file is that one statement; the migration
-- tool drops an invalid index a stopped build left before it runs this again
-- (migrate.concurrentIndexes).
-- squawk-ignore require-lock-timeout -- a concurrent build runs outside a transaction, alone in its file, and holds up no read or write
CREATE INDEX CONCURRENTLY IF NOT EXISTS users_school_email_idx ON users (lower(school_email)) WHERE school_email <> '';
