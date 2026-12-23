SET LOCAL lock_timeout = '5s';

-- The owner team's direct leaders hear how many new problem reports an app
-- received: the first at once, later ones together, at most one notice an
-- hour per app and team. A notice counts reports and never names one, its
-- text or its reporter.
CREATE TABLE IF NOT EXISTS problem_report_team_notices (
    id UUID PRIMARY KEY,
    app TEXT NOT NULL CHECK (app ~ '^[a-z][a-z0-9-]*$'),
    team_group_id UUID NOT NULL CHECK (team_group_id <> '00000000-0000-0000-0000-000000000000'),
    report_count INTEGER NOT NULL CHECK (report_count > 0),
    -- The first send attempt freezes the count and records the leaders it
    -- read. A retry goes only to those of them who still lead the team.
    sealed_at TIMESTAMPTZ,
    recipients UUID[],
    created_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
    CHECK (sealed_at IS NOT NULL OR recipients IS NULL)
);

-- New reports join the one notice not yet tried.
CREATE UNIQUE INDEX IF NOT EXISTS problem_report_team_notices_open_key
    ON problem_report_team_notices (app, team_group_id) WHERE sealed_at IS NULL;
CREATE INDEX IF NOT EXISTS problem_report_team_notices_sealed_idx
    ON problem_report_team_notices (app, team_group_id, sealed_at) WHERE sealed_at IS NOT NULL;

-- Every row there is holds the wider check: it is NOT VALID (no scan under
-- the ALTER's lock) and 20261219181000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported')) NOT VALID;
