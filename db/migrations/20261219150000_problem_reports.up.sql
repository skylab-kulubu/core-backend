SET LOCAL lock_timeout = '5s';

-- A report stays with the Group that owned the app at submission time.
-- Store only the six client fields the person sees, never an opaque payload.
CREATE TABLE IF NOT EXISTS problem_reports (
    id UUID PRIMARY KEY,
    reporter_id UUID NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    app TEXT NOT NULL CHECK (app ~ '^[a-z][a-z0-9-]*$'),
    team_group_id UUID NOT NULL CHECK (team_group_id <> '00000000-0000-0000-0000-000000000000'),
    kind TEXT NOT NULL CHECK (kind IN ('bug', 'suggestion', 'other')),
    description TEXT NOT NULL CHECK (char_length(btrim(description)) BETWEEN 10 AND 2000),
    app_version TEXT NOT NULL DEFAULT '' CHECK (char_length(app_version) <= 100),
    platform TEXT NOT NULL DEFAULT '' CHECK (char_length(platform) <= 100),
    os_version TEXT NOT NULL DEFAULT '' CHECK (char_length(os_version) <= 100),
    device TEXT NOT NULL DEFAULT '' CHECK (char_length(device) <= 100),
    locale TEXT NOT NULL DEFAULT '' CHECK (char_length(locale) <= 100),
    screen TEXT NOT NULL DEFAULT '' CHECK (char_length(screen) <= 100),
    request_hash BYTEA CHECK (octet_length(request_hash) = 32),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    answer TEXT,
    answered_by UUID REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
    UNIQUE (reporter_id, request_hash)
);

-- An existing table gets the same deletion behaviour as a new one.
ALTER TABLE problem_reports
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back with the deletion rule it must have
    DROP CONSTRAINT IF EXISTS problem_reports_reporter_id_fkey,
    -- squawk-ignore ban-drop-constraint -- the same statement adds it back with the deletion rule it must have
    DROP CONSTRAINT IF EXISTS problem_reports_answered_by_fkey,
    ADD CONSTRAINT problem_reports_reporter_id_fkey
        FOREIGN KEY (reporter_id) REFERENCES users (id) ON DELETE CASCADE,
    ADD CONSTRAINT problem_reports_answered_by_fkey
        FOREIGN KEY (answered_by) REFERENCES users (id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS problem_reports_mine_idx ON problem_reports (reporter_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS problem_reports_age_idx ON problem_reports (created_at);
CREATE INDEX IF NOT EXISTS problem_reports_responder_idx ON problem_reports (answered_by) WHERE answered_by IS NOT NULL;

-- Separate guards let anonymization clear the responder even when the
-- reporter is also pending deletion.
DROP TRIGGER IF EXISTS problem_reports_reporter ON problem_reports;
CREATE TRIGGER problem_reports_reporter
    BEFORE INSERT OR UPDATE OF reporter_id ON problem_reports
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('reporter_id');

DROP TRIGGER IF EXISTS problem_reports_responder ON problem_reports;
CREATE TRIGGER problem_reports_responder
    BEFORE INSERT OR UPDATE OF answered_by ON problem_reports
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('answered_by');
