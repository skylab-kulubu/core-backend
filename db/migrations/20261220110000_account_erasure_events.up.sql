SET LOCAL lock_timeout = '5s';

-- The erasure event of a deletion request (docs/account-erasure-command.md
-- §13): which event asked the services, when, and which steps it was meant
-- for. Ids and times only: never an address, a name or the subject.
CREATE TABLE IF NOT EXISTS account_deletion_dispatches (
    request_id UUID PRIMARY KEY REFERENCES account_deletion_requests (id) ON DELETE CASCADE,
    event_id UUID NOT NULL,
    dispatched_at TIMESTAMPTZ NOT NULL,
    steps TEXT[] NOT NULL CHECK (cardinality(steps) > 0),
    redispatch_count INTEGER NOT NULL DEFAULT 0 CHECK (redispatch_count >= 0),
    redispatch_requested_at TIMESTAMPTZ
);

-- How a service's step was confirmed, and when its reply event came. A row
-- from before this column was confirmed over HTTP or is core's own step.
ALTER TABLE account_deletion_steps
    ADD COLUMN IF NOT EXISTS transport TEXT NOT NULL DEFAULT 'http',
    ADD COLUMN IF NOT EXISTS reply_received_at TIMESTAMPTZ,
    ADD CONSTRAINT account_deletion_steps_transport_check
        CHECK (transport IN ('http', 'event', 'operator')) NOT VALID;
