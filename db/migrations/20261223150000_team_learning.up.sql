-- A Team's learning path and resource library (docs/team-workspace.md
-- "Learning" and "Resources"): courses of ordered modules, who completed
-- which module, and the links, private files and notes the Team shares. A
-- module completes by the person's own "Tamamladım" (manual) or once a task
-- linked to it (team_tasks.module_id, a column since 20261202120000) is
-- accepted.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_courses (
    id            UUID        PRIMARY KEY,
    team_group_id UUID        NOT NULL,
    title         TEXT        NOT NULL,
    summary       TEXT        NOT NULL DEFAULT '',
    created_by    UUID,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by    UUID,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at   TIMESTAMPTZ,
    archived_by   UUID,
    CONSTRAINT team_courses_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_courses_summary_check CHECK (char_length(summary) <= 5000)
);
CREATE INDEX IF NOT EXISTS team_courses_team_idx ON team_courses (team_group_id, created_at);

CREATE TABLE IF NOT EXISTS team_course_scope (
    course_id UUID NOT NULL REFERENCES team_courses (id) ON DELETE CASCADE,
    group_id  UUID NOT NULL,
    PRIMARY KEY (course_id, group_id)
);
COMMENT ON TABLE team_course_scope IS
    'The Groups a course is for (Sub-teams of its Team); none: the whole Team.';

CREATE TABLE IF NOT EXISTS team_course_modules (
    id          UUID        PRIMARY KEY,
    course_id   UUID        NOT NULL REFERENCES team_courses (id) ON DELETE CASCADE,
    position    INTEGER     NOT NULL,
    title       TEXT        NOT NULL,
    summary     TEXT        NOT NULL DEFAULT '',
    starts_on   DATE,
    completion  TEXT        NOT NULL DEFAULT 'manual',
    created_by  UUID,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by  UUID,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at TIMESTAMPTZ,
    archived_by UUID,
    CONSTRAINT team_course_modules_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_course_modules_summary_check CHECK (char_length(summary) <= 5000),
    CONSTRAINT team_course_modules_completion_check CHECK (completion IN ('manual', 'task'))
);
COMMENT ON COLUMN team_course_modules.position IS
    'The module''s place in its course, from 1, among those not archived.';
CREATE INDEX IF NOT EXISTS team_course_modules_course_idx ON team_course_modules (course_id, position);

CREATE TABLE IF NOT EXISTS team_module_progress (
    id           UUID        PRIMARY KEY,
    module_id    UUID        NOT NULL REFERENCES team_course_modules (id) ON DELETE CASCADE,
    user_id      UUID,
    completed_at TIMESTAMPTZ NOT NULL,
    source       TEXT        NOT NULL,
    CONSTRAINT team_module_progress_source_check CHECK (source IN ('manual', 'task', 'import'))
);
COMMENT ON TABLE team_module_progress IS
    'Who completed which module. Two Seasons later the row stays without the person, as a count.';
CREATE UNIQUE INDEX IF NOT EXISTS team_module_progress_person_idx ON team_module_progress (module_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_module_progress_user_idx ON team_module_progress (user_id) WHERE user_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS team_resources (
    id              UUID        PRIMARY KEY,
    team_group_id   UUID        NOT NULL,
    season_id       UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    module_id       UUID        REFERENCES team_course_modules (id) ON DELETE SET NULL,
    kind            TEXT        NOT NULL,
    title           TEXT        NOT NULL,
    url             TEXT        NOT NULL DEFAULT '',
    note            TEXT        NOT NULL DEFAULT '',
    tags            TEXT[]      NOT NULL DEFAULT '{}',
    media_id        UUID        REFERENCES media (id),
    file_removed_at TIMESTAMPTZ,
    created_by      UUID,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by      UUID,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at     TIMESTAMPTZ,
    archived_by     UUID,
    CONSTRAINT team_resources_kind_check CHECK (kind IN ('link', 'file', 'note')),
    CONSTRAINT team_resources_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_resources_text_check CHECK (char_length(url) <= 500 AND char_length(note) <= 10000 AND cardinality(tags) <= 10),
    CONSTRAINT team_resources_content_check CHECK ((kind = 'link' OR url = '') AND (kind = 'note' OR note = '')
        AND (kind = 'file') = (media_id IS NOT NULL OR file_removed_at IS NOT NULL)),
    CONSTRAINT team_resources_media_key UNIQUE (media_id)
);
COMMENT ON COLUMN team_resources.file_removed_at IS
    'When the retention sweep removed the file, a year after the resource''s Season; the row stays.';
CREATE INDEX IF NOT EXISTS team_resources_team_idx ON team_resources (team_group_id, created_at DESC);
CREATE INDEX IF NOT EXISTS team_resources_module_idx ON team_resources (module_id) WHERE module_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS team_resource_scope (
    resource_id UUID NOT NULL REFERENCES team_resources (id) ON DELETE CASCADE,
    group_id    UUID NOT NULL,
    PRIMARY KEY (resource_id, group_id)
);
COMMENT ON TABLE team_resource_scope IS
    'The Groups a resource is for (Sub-teams of its Team); none: the whole Team.';

COMMENT ON COLUMN team_tasks.module_id IS
    'The course module (team_course_modules) the task belongs to: an accepted assignment completes one that completes by task. No foreign key, as modules are archived, never deleted.';

-- A resource's file is private Media of the purpose team_resource
-- (config/media-purposes.json), linked in the role team_resource.
CREATE OR REPLACE TRIGGER team_resources_attachments_insert
    AFTER INSERT ON team_resources REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_resource', 'team_resource', 'id', 'media_id');
CREATE OR REPLACE TRIGGER team_resources_attachments_update
    AFTER UPDATE ON team_resources REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_resource', 'team_resource', 'id', 'media_id');
CREATE OR REPLACE TRIGGER team_resources_attachments_delete
    AFTER DELETE ON team_resources REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('team_resource', 'team_resource', 'id', 'media_id');

-- Keep every existing purpose and reject legacy uploads for this new role.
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
        VALUES ('core', 'team_resource', 'team_resource')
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
        VALUES ('core', 'team_resource')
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
