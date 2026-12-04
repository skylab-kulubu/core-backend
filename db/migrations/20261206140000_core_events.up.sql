-- core's own Integration events (ADR-0071's 2026-12-04 addendum,
-- docs/core-events.md): core publishes on core.events when a person becomes
-- or stops being a Member or YK and when their erasure starts.
--
--   * core_event_outbox: the transactional outbox. A row is written in the
--     transaction of the change it reports and deleted once the broker has
--     confirmed it (publisher confirms); a row the broker did not confirm is
--     tried again, never given up. body is the CloudEvents JSON, published
--     as it is; id is its CloudEvents id and AMQP message-id.
--   * member_states: core's record of each person's relations as core
--     answers them (POST /v1/members/resolve): Member, YK, erasing. A
--     person with none of them has no row. version is the
--     member_state_version sequence's value of the last change, the
--     events' version.
--   * member_state_checks: people to read again from Keycloak and record
--     (a durable mark): before and after core's own membership writes, in
--     the transaction of a consumed Keycloak event, and in the transaction
--     of an erasure request (the trigger below, while the recorder is on
--     and has run its first pass). generation grows with each mark, so a
--     mark that comes while the person is being read is not lost; lease is
--     the reader's token, so a reader whose lease ran out changes nothing.
--     created_at is the first mark, the age the outbox metrics show.
--   * member_state_runs: when the first pass recorded everyone (no events),
--     when the last hourly pass ran, and whether the recorder is on.
--
-- Ids and flags only, no personal data. Expand only: nothing reads them
-- before this release.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS core_event_outbox (
    id UUID PRIMARY KEY,
    type TEXT NOT NULL CHECK (type ~ '^core\.[a-z_]+\.[a-z_]+$'),
    body BYTEA NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 65536),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    last_error TEXT CHECK (last_error IS NULL OR length(last_error) <= 100)
);

CREATE INDEX IF NOT EXISTS core_event_outbox_due_idx ON core_event_outbox (next_attempt_at, created_at);

CREATE SEQUENCE IF NOT EXISTS member_state_version AS BIGINT;

CREATE TABLE IF NOT EXISTS member_states (
    sub UUID PRIMARY KEY,
    member BOOLEAN NOT NULL,
    yk BOOLEAN NOT NULL,
    erasing BOOLEAN NOT NULL,
    version BIGINT NOT NULL CHECK (version > 0),
    changed_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT member_states_some CHECK (member OR yk OR erasing)
);

CREATE TABLE IF NOT EXISTS member_state_checks (
    sub UUID PRIMARY KEY,
    generation BIGINT NOT NULL DEFAULT 1 CHECK (generation > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    requested_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    due_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    lease UUID,
    leased_until TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0)
);

CREATE INDEX IF NOT EXISTS member_state_checks_due_idx ON member_state_checks (due_at);

CREATE TABLE IF NOT EXISTS member_state_runs (
    singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    baseline_at TIMESTAMPTZ,
    reconciled_at TIMESTAMPTZ,
    enabled BOOLEAN NOT NULL DEFAULT false
);

-- An erasure request marks its person in its own transaction while the
-- recorder is on (EVENTS_PUBLISH_ENABLED: core writes enabled at startup)
-- and has run its first pass; off, it marks nobody, as no other way does.
CREATE OR REPLACE FUNCTION member_state_mark_erasure() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM member_state_runs WHERE baseline_at IS NOT NULL AND enabled) THEN
        INSERT INTO member_state_checks (sub)
        VALUES (NEW.subject_id)
        ON CONFLICT (sub) DO UPDATE
            SET generation = member_state_checks.generation + 1,
                requested_at = clock_timestamp(),
                due_at = LEAST(member_state_checks.due_at, clock_timestamp());
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS member_state_mark_erasure ON account_deletion_requests;
CREATE TRIGGER member_state_mark_erasure
    AFTER INSERT ON account_deletion_requests
    FOR EACH ROW EXECUTE FUNCTION member_state_mark_erasure();
