SET LOCAL lock_timeout = '5s';

-- A Team's tasks (docs/team-workspace.md "Tasks"; ADR 0096 karar 5): the
-- task with its scope (Groups of the Team's tree; none is the whole Team)
-- and its named people, one assignment per person, the versions each
-- person submits with their files, links or text, and the conversation
-- under each assignment (its reviews among it).
--
-- A Team is its Keycloak Group id (team_group_id), a person their account
-- id: no name or address. Account erasure and the retention sweep empty a
-- person's assignment (the row stays as a count) and delete what they
-- wrote (karar 15). module_id and source_meeting_id are filled by later
-- tickets (a learning module, a meeting's action item); no table refers
-- to the Event, Session, Ticket or Check-in tables.
--
-- A submission's files are private Media of the purpose team_submission
-- (config/media-purposes.json), linked in the role team_submission: each
-- link's Media attachment is written in the statement that writes it
-- (20260926120000), so removing a submission's file (the sweep, the
-- person's erasure) detaches the Media, which is purged as any detached
-- Media is.
--
-- The release before neither reads nor writes the new tables.
CREATE TABLE IF NOT EXISTS team_tasks (
    id                UUID        PRIMARY KEY,
    team_group_id     UUID        NOT NULL,
    season_id         UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    title             TEXT        NOT NULL,
    description       TEXT        NOT NULL DEFAULT '',
    due_at            TIMESTAMPTZ NOT NULL,
    close_at          TIMESTAMPTZ,
    submission_type   TEXT        NOT NULL,
    max_score         INTEGER,
    leaders_included  BOOLEAN     NOT NULL DEFAULT false,
    module_id         UUID,
    source_meeting_id UUID,
    status            TEXT        NOT NULL DEFAULT 'draft',
    published_at      TIMESTAMPTZ,
    created_by        UUID,
    created_at        TIMESTAMPTZ NOT NULL,
    updated_by        UUID,
    updated_at        TIMESTAMPTZ NOT NULL,
    archived_at       TIMESTAMPTZ,
    archived_by       UUID,
    CONSTRAINT team_tasks_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_tasks_description_check CHECK (char_length(description) <= 10000),
    CONSTRAINT team_tasks_status_check CHECK (status IN ('draft', 'published') AND ((status = 'published') = (published_at IS NOT NULL))),
    CONSTRAINT team_tasks_submission_type_check CHECK (submission_type IN ('file', 'link', 'text', 'none')),
    CONSTRAINT team_tasks_close_check CHECK (close_at IS NULL OR close_at >= due_at),
    CONSTRAINT team_tasks_score_check CHECK (max_score IS NULL OR max_score BETWEEN 1 AND 1000)
);
COMMENT ON TABLE team_tasks IS
    'A Team''s task (docs/team-workspace.md "Tasks"): a draft, then published to the people of its scope; archived, never deleted.';
CREATE INDEX IF NOT EXISTS team_tasks_team_idx ON team_tasks (team_group_id, due_at);
-- The job's published tasks whose due is still ahead.
CREATE INDEX IF NOT EXISTS team_tasks_published_idx ON team_tasks (due_at) WHERE status = 'published' AND archived_at IS NULL;

CREATE TABLE IF NOT EXISTS team_task_scope (
    task_id  UUID NOT NULL REFERENCES team_tasks (id) ON DELETE CASCADE,
    group_id UUID NOT NULL,
    PRIMARY KEY (task_id, group_id)
);

-- The people a task names, inside its scope: none is everyone of the scope.
CREATE TABLE IF NOT EXISTS team_task_people (
    task_id UUID NOT NULL REFERENCES team_tasks (id) ON DELETE CASCADE,
    user_id UUID NOT NULL,
    PRIMARY KEY (task_id, user_id)
);
CREATE INDEX IF NOT EXISTS team_task_people_user_idx ON team_task_people (user_id);

CREATE TABLE IF NOT EXISTS team_task_assignments (
    id           UUID        PRIMARY KEY,
    task_id      UUID        NOT NULL REFERENCES team_tasks (id) ON DELETE CASCADE,
    user_id      UUID,
    status       TEXT        NOT NULL DEFAULT 'assigned',
    -- The person's own due (an extension); NULL is the task's.
    due_at       TIMESTAMPTZ,
    out_of_scope BOOLEAN     NOT NULL DEFAULT false,
    -- The last submission's time and whether it was past the person's due
    -- then (frozen at the submission).
    submitted_at TIMESTAMPTZ,
    late         BOOLEAN     NOT NULL DEFAULT false,
    score        INTEGER,
    reviewed_by  UUID,
    reviewed_at  TIMESTAMPTZ,
    updated_by   UUID,
    created_at   TIMESTAMPTZ NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL,
    CONSTRAINT team_task_assignments_status_check CHECK (status IN ('assigned', 'submitted', 'returned', 'accepted', 'excused')),
    CONSTRAINT team_task_assignments_score_check CHECK (score IS NULL OR score >= 0)
);
COMMENT ON TABLE team_task_assignments IS
    'A person''s assignment of a team task (docs/team-workspace.md): user_id empties when the person is erased or two Seasons after the task''s, the row stays as a count.';
-- One assignment per person and task while the person is named.
CREATE UNIQUE INDEX IF NOT EXISTS team_task_assignments_person_idx ON team_task_assignments (task_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_task_assignments_user_idx ON team_task_assignments (user_id) WHERE user_id IS NOT NULL;

-- Each submission is a version; none is deleted but by the sweep and the
-- person's erasure. Its content is its kind's: links, a short text, the
-- files of team_task_submission_files, or nothing ("Tamamladım").
CREATE TABLE IF NOT EXISTS team_task_submissions (
    id            UUID        PRIMARY KEY,
    assignment_id UUID        NOT NULL REFERENCES team_task_assignments (id) ON DELETE CASCADE,
    version       INTEGER     NOT NULL,
    kind          TEXT        NOT NULL,
    links         TEXT[]      NOT NULL DEFAULT '{}',
    body          TEXT        NOT NULL DEFAULT '',
    late          BOOLEAN     NOT NULL,
    submitted_at  TIMESTAMPTZ NOT NULL,
    -- When the sweep removed its files, links and text (a year after the
    -- task's Season); the version, its time and its lateness stay.
    content_removed_at TIMESTAMPTZ,
    CONSTRAINT team_task_submissions_version_key UNIQUE (assignment_id, version),
    CONSTRAINT team_task_submissions_kind_check CHECK (kind IN ('file', 'link', 'text', 'none')),
    CONSTRAINT team_task_submissions_body_check CHECK (char_length(body) <= 10000),
    CONSTRAINT team_task_submissions_links_check CHECK (cardinality(links) <= 5)
);

CREATE TABLE IF NOT EXISTS team_task_submission_files (
    submission_id UUID    NOT NULL REFERENCES team_task_submissions (id) ON DELETE CASCADE,
    media_id      UUID    NOT NULL REFERENCES media (id),
    position      INTEGER NOT NULL,
    PRIMARY KEY (submission_id, media_id)
);
-- The purge's and the link checks' lookups by Media.
CREATE INDEX IF NOT EXISTS team_task_submission_files_media_idx ON team_task_submission_files (media_id);

CREATE OR REPLACE TRIGGER team_task_submission_files_attachments_insert
    AFTER INSERT ON team_task_submission_files REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_task_submission', 'team_submission', 'submission_id', 'media_id');
CREATE OR REPLACE TRIGGER team_task_submission_files_attachments_update
    AFTER UPDATE ON team_task_submission_files REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_task_submission', 'team_submission', 'submission_id', 'media_id');
CREATE OR REPLACE TRIGGER team_task_submission_files_attachments_delete
    AFTER DELETE ON team_task_submission_files REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_task_submission', 'team_submission', 'submission_id', 'media_id');

-- The conversation under an assignment: the person and those who review
-- it write; a review (decision, score) is one of its entries.
CREATE TABLE IF NOT EXISTS team_task_comments (
    id            UUID        PRIMARY KEY,
    assignment_id UUID        NOT NULL REFERENCES team_task_assignments (id) ON DELETE CASCADE,
    author_id     UUID,
    body          TEXT        NOT NULL DEFAULT '',
    decision      TEXT,
    score         INTEGER,
    created_at    TIMESTAMPTZ NOT NULL,
    CONSTRAINT team_task_comments_body_check CHECK (char_length(body) <= 2000),
    CONSTRAINT team_task_comments_decision_check CHECK (decision IS NULL OR decision IN ('accept', 'return'))
);
CREATE INDEX IF NOT EXISTS team_task_comments_assignment_idx ON team_task_comments (assignment_id, created_at);
CREATE INDEX IF NOT EXISTS team_task_comments_author_idx ON team_task_comments (author_id) WHERE author_id IS NOT NULL;

-- The role tables (rolePurposes, rolesWithoutLegacy in
-- internal/media/attachment.go) with the new role: a submission links a
-- team_submission Media, and no legacy Media (made after Media purpose).
-- Each function is written again from its current rows with these added,
-- never from a list of its own: another migration's role stays. A test
-- keeps them equal to the Go tables.
DO $roles$
DECLARE
    pairs TEXT;
    strict_roles TEXT;
BEGIN
    SELECT string_agg(format('(%L, %L, %L)', t.owner_service, t.role, t.purpose), E',\n        '
               ORDER BY t.owner_service, t.role, t.purpose)
    INTO pairs
    FROM (
        SELECT f.owner_service, f.role, f.purpose FROM media_role_purposes() f
        UNION
        VALUES ('core', 'team_submission', 'team_submission')
    ) t (owner_service, role, purpose);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_role_purposes()
RETURNS TABLE (owner_service TEXT, role TEXT, purpose TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, pairs);

    SELECT string_agg(format('(%L, %L)', t.owner_service, t.role), E',\n        ' ORDER BY t.owner_service, t.role)
    INTO strict_roles
    FROM (
        SELECT f.owner_service, f.role FROM media_roles_without_legacy() f
        UNION
        VALUES ('core', 'team_submission')
    ) t (owner_service, role);
    EXECUTE format($f$CREATE OR REPLACE FUNCTION media_roles_without_legacy()
RETURNS TABLE (owner_service TEXT, role TEXT)
LANGUAGE sql
IMMUTABLE
AS $body$
    VALUES
        %s
$body$$f$, strict_roles);
END
$roles$;
