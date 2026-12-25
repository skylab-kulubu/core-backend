-- What Entrants hand in for a Stage (docs/competition-submissions.md):
-- links and private files, on the Stage's settings. Not the ledger
-- (competition_submissions), which holds scores and which nothing here reads
-- or writes. One row of competition_submission_versions is one hand-in of
-- one Entrant for one Stage; handing in again adds a version, and the last
-- one counts.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

-- A Stage with no row here takes no submissions. updated_by is an id alone.
CREATE TABLE IF NOT EXISTS competition_submission_settings (
    stage_id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    opens_at TIMESTAMPTZ,
    closes_at TIMESTAMPTZ NOT NULL,
    accepts_links BOOLEAN NOT NULL,
    accepts_files BOOLEAN NOT NULL,
    max_files INTEGER NOT NULL,
    max_file_mib INTEGER NOT NULL,
    file_types TEXT[] NOT NULL DEFAULT '{}',
    updated_by UUID REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_submission_settings_window_check CHECK (opens_at IS NULL OR opens_at < closes_at),
    CONSTRAINT competition_submission_settings_accepts_check CHECK (accepts_links OR accepts_files),
    CONSTRAINT competition_submission_settings_files_check
        CHECK (max_files BETWEEN 1 AND 10 AND max_file_mib BETWEEN 1 AND 50 AND cardinality(file_types) <= 10
            AND (NOT accepts_files OR cardinality(file_types) >= 1)),
    CONSTRAINT competition_submission_settings_stage_fkey
        FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id)
);

-- submitted_as says whether one of the Entrant's own people handed it in or
-- an organizer did for them. late: after closes_at, which only an organizer
-- may do. content_removed_at: its links, files and reason are gone (the
-- account's erasure or the retention sweep) and only the skeleton stays.
CREATE TABLE IF NOT EXISTS competition_submission_versions (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    stage_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    version INTEGER NOT NULL,
    links TEXT[] NOT NULL DEFAULT '{}',
    late BOOLEAN NOT NULL DEFAULT false,
    submitted_by UUID REFERENCES users (id) ON DELETE SET NULL,
    submitted_as TEXT NOT NULL,
    submitted_at TIMESTAMPTZ NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    status_reason TEXT NOT NULL DEFAULT '',
    status_by UUID REFERENCES users (id) ON DELETE SET NULL,
    status_at TIMESTAMPTZ,
    content_removed_at TIMESTAMPTZ,
    CONSTRAINT competition_submission_versions_version_key UNIQUE (stage_id, entrant_id, version),
    CONSTRAINT competition_submission_versions_version_check CHECK (version >= 1),
    CONSTRAINT competition_submission_versions_links_check
        CHECK (cardinality(links) <= 5 AND char_length(array_to_string(links, '')) <= 2500),
    CONSTRAINT competition_submission_versions_as_check CHECK (submitted_as IN ('entrant', 'organizer')),
    CONSTRAINT competition_submission_versions_status_check
        CHECK (status IN ('pending', 'accepted', 'rejected', 'hidden', 'disqualified') AND char_length(status_reason) <= 1000),
    CONSTRAINT competition_submission_versions_removed_check
        CHECK (content_removed_at IS NULL OR (links = '{}' AND status_reason = '')),
    CONSTRAINT competition_submission_versions_stage_fkey
        FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id),
    CONSTRAINT competition_submission_versions_entrant_fkey
        FOREIGN KEY (entrant_id, competition_id) REFERENCES competition_entrants (id, competition_id)
);
COMMENT ON TABLE competition_submission_versions IS
    'What an Entrant handed in for a Stage (docs/competition-submissions.md), a row a version. The score ledger is competition_submissions.';
-- An Entrant's versions, and a person's own, for account erasure.
CREATE INDEX IF NOT EXISTS competition_submission_versions_entrant_idx ON competition_submission_versions (entrant_id);
CREATE INDEX IF NOT EXISTS competition_submission_versions_submitter_idx
    ON competition_submission_versions (submitted_by) WHERE submitted_by IS NOT NULL;

CREATE TABLE IF NOT EXISTS competition_submission_files (
    version_id UUID NOT NULL REFERENCES competition_submission_versions (id) ON DELETE CASCADE,
    media_id UUID NOT NULL REFERENCES media (id),
    position INTEGER NOT NULL,
    PRIMARY KEY (version_id, media_id)
);
-- The purge's and the link checks' lookups by Media.
CREATE INDEX IF NOT EXISTS competition_submission_files_media_idx ON competition_submission_files (media_id);

-- The account links are current-identity links. One guard per column, so
-- clearing one on an erasure does not check the others again.
CREATE OR REPLACE TRIGGER competition_submission_settings_require_active_editor
    BEFORE INSERT OR UPDATE OF updated_by ON competition_submission_settings
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('updated_by');
CREATE OR REPLACE TRIGGER competition_submission_versions_require_active_submitter
    BEFORE INSERT OR UPDATE OF submitted_by ON competition_submission_versions
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('submitted_by');
CREATE OR REPLACE TRIGGER competition_submission_versions_require_active_decider
    BEFORE INSERT OR UPDATE OF status_by ON competition_submission_versions
    FOR EACH ROW EXECUTE FUNCTION public.require_active_account_reference('status_by');

-- A file is private Media of the purpose competition_submission
-- (config/media-purposes.json), linked in the role of the same name; the
-- version owns the link.
CREATE OR REPLACE TRIGGER competition_submission_files_attachments_insert
    AFTER INSERT ON competition_submission_files REFERENCING NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_submission', 'competition_submission', 'version_id', 'media_id');
CREATE OR REPLACE TRIGGER competition_submission_files_attachments_update
    AFTER UPDATE ON competition_submission_files REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_submission', 'competition_submission', 'version_id', 'media_id');
CREATE OR REPLACE TRIGGER competition_submission_files_attachments_delete
    AFTER DELETE ON competition_submission_files REFERENCING OLD TABLE AS old_owners
    FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('competition_submission', 'competition_submission', 'version_id', 'media_id');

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
        VALUES ('core', 'competition_submission', 'competition_submission')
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
        VALUES ('core', 'competition_submission')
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
