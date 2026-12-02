SET LOCAL lock_timeout = '5s';

-- News (docs/news-workflow.md, ADR 0099): a club or Team News is written,
-- versioned and approved in core; only its approved version is published
-- to inscribed, whose news collection stays the one published store. No
-- draft and no version waiting for a decision ever leaves core.
--
-- A Team is its Keycloak Group id (owner_team_group_id; NULL is the club),
-- a person their account id: no name, no address. news_events is the
-- append-only audit record: written in the statement's transaction with
-- the change it records, never changed but to drop its person (account
-- erasure) and deleted only by the retention sweep (ticket 18).
--
-- This migration is the foundation (ticket 08): the record, its versions
-- with every field of spec §4.1 and the workflow's columns, their Media and
-- the audit record. The workflow's transitions (ticket 09), the publisher's
-- outbox (ticket 10) and the Media purposes and their attachment triggers
-- (ticket 11) come with their own migrations. The release before neither
-- reads nor writes the new tables.
CREATE TABLE IF NOT EXISTS news (
    id                  UUID        PRIMARY KEY,
    kind                TEXT        NOT NULL,
    owner_team_group_id UUID,
    -- Chosen at the first approval and fixed after it (ticket 09).
    slug                TEXT,
    source              TEXT        NOT NULL DEFAULT 'panel',
    created_by          UUID,
    created_at          TIMESTAMPTZ NOT NULL,
    updated_at          TIMESTAMPTZ NOT NULL,
    -- The entity tag of the record (If-Match): every change adds one.
    revision            BIGINT      NOT NULL DEFAULT 1,
    -- The versions the record points at: the draft being written, the one
    -- waiting for a decision, the one on the readers' surfaces.
    draft_version_id    UUID,
    pending_version_id  UUID,
    live_version_id     UUID,
    -- inscribed's side, which only the publisher writes (ticket 10).
    published_slug      TEXT,
    inscribed_version   BIGINT,
    inscribed_state     TEXT        NOT NULL DEFAULT 'none',
    inscribed_synced_at TIMESTAMPTZ,
    unpublished_at      TIMESTAMPTZ,
    unpublished_by      UUID,
    archived_at         TIMESTAMPTZ,
    archived_by         UUID,
    trashed_at          TIMESTAMPTZ,
    trashed_by          UUID,
    CONSTRAINT news_kind_check CHECK (kind IN ('haber', 'duyuru')),
    CONSTRAINT news_source_check CHECK (source IN ('panel', 'skyapp', 'import', 'system')),
    CONSTRAINT news_slug_check CHECK (slug IS NULL OR slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(slug) <= 96),
    CONSTRAINT news_published_slug_check CHECK (published_slug IS NULL OR published_slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(published_slug) <= 96),
    CONSTRAINT news_revision_check CHECK (revision >= 1),
    CONSTRAINT news_inscribed_state_check CHECK (inscribed_state IN ('none', 'live', 'archived')),
    -- A record inscribed knows has its slug there.
    CONSTRAINT news_inscribed_slug_check CHECK (inscribed_state = 'none' OR published_slug IS NOT NULL),
    -- Only a record never published goes to the trash.
    CONSTRAINT news_trash_check CHECK (trashed_at IS NULL OR (live_version_id IS NULL AND published_slug IS NULL))
);
COMMENT ON TABLE news IS
    'A News (docs/news-workflow.md, ADR 0099): its kind, its owner Team (a Keycloak Group id; none is the club), its slug and the versions it points at. inscribed holds the published version; drafts never leave core.';
-- A slug names one record, here and in inscribed.
CREATE UNIQUE INDEX IF NOT EXISTS news_slug_idx ON news (slug) WHERE slug IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS news_published_slug_idx ON news (published_slug) WHERE published_slug IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_owner_idx ON news (owner_team_group_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS news_created_by_idx ON news (created_by, updated_at DESC);
CREATE INDEX IF NOT EXISTS news_updated_idx ON news (updated_at DESC, id);

CREATE TABLE IF NOT EXISTS news_versions (
    id                  UUID        PRIMARY KEY,
    news_id             UUID        NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    number              INTEGER     NOT NULL,
    -- draft: being written (one per record); the others are ticket 09's.
    state               TEXT        NOT NULL DEFAULT 'draft',
    title               TEXT        NOT NULL DEFAULT '',
    summary             TEXT        NOT NULL DEFAULT '',
    -- Sanitized HTML (spec §4.4): core cleans it when it is written.
    body                TEXT        NOT NULL DEFAULT '',
    -- {mediaId, alt, focus?}
    cover               JSONB,
    -- [{mediaId, alt?, caption?}], [{mediaId, label}], [{url, label}]
    gallery             JSONB       NOT NULL DEFAULT '[]',
    attachments         JSONB       NOT NULL DEFAULT '[]',
    links               JSONB       NOT NULL DEFAULT '[]',
    -- {href, label}
    cta                 JSONB,
    event_id            UUID        REFERENCES events (id) ON DELETE SET NULL,
    season_id           UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    form_url            TEXT,
    related_team_ids    UUID[]      NOT NULL DEFAULT '{}',
    tags                TEXT[]      NOT NULL DEFAULT '{}',
    surfaces            TEXT[]      NOT NULL DEFAULT '{}',
    publish_at          TIMESTAMPTZ,
    expires_at          TIMESTAMPTZ,
    featured_until      TIMESTAMPTZ,
    -- {metaTitle?, metaDescription?, ogImageMediaId?}
    seo                 JSONB,
    credits             TEXT        NOT NULL DEFAULT '',
    -- The "publish and e-mail" request (spec §9.5; ticket 12).
    email               JSONB,
    change_note         TEXT        NOT NULL DEFAULT '',
    -- The workflow's columns (ticket 09): who submitted, who reviewed as
    -- the Team's Leader, who decided and how. Never sent to inscribed.
    submitted_by        UUID,
    submitted_at        TIMESTAMPTZ,
    leader_reviewed_by  UUID,
    leader_reviewed_at  TIMESTAMPTZ,
    decided_by          UUID,
    decided_at          TIMESTAMPTZ,
    decision_note       TEXT,
    self_approved       BOOLEAN     NOT NULL DEFAULT false,
    approved_surfaces   TEXT[],
    approved_email      JSONB,
    created_by          UUID,
    created_at          TIMESTAMPTZ NOT NULL,
    updated_by          UUID,
    updated_at          TIMESTAMPTZ NOT NULL,
    CONSTRAINT news_versions_number_check CHECK (number >= 1),
    CONSTRAINT news_versions_state_check CHECK (state IN (
        'draft', 'leader_review', 'in_review', 'approved', 'live', 'superseded',
        'returned', 'rejected', 'dropped', 'withdrawn')),
    CONSTRAINT news_versions_title_check CHECK (char_length(title) <= 120),
    CONSTRAINT news_versions_summary_check CHECK (char_length(summary) <= 280),
    CONSTRAINT news_versions_body_check CHECK (char_length(body) <= 100000),
    CONSTRAINT news_versions_json_check CHECK (
        (cover IS NULL OR jsonb_typeof(cover) = 'object')
        AND jsonb_typeof(gallery) = 'array' AND jsonb_array_length(gallery) <= 40
        AND jsonb_typeof(attachments) = 'array' AND jsonb_array_length(attachments) <= 10
        AND jsonb_typeof(links) = 'array' AND jsonb_array_length(links) <= 10
        AND (cta IS NULL OR jsonb_typeof(cta) = 'object')
        AND (seo IS NULL OR jsonb_typeof(seo) = 'object')
        AND (email IS NULL OR jsonb_typeof(email) = 'object')
        AND (approved_email IS NULL OR jsonb_typeof(approved_email) = 'object')),
    CONSTRAINT news_versions_lists_check CHECK (
        cardinality(tags) <= 8 AND cardinality(related_team_ids) <= 10 AND cardinality(surfaces) <= 20),
    CONSTRAINT news_versions_form_url_check CHECK (form_url IS NULL OR char_length(form_url) <= 2048),
    CONSTRAINT news_versions_credits_check CHECK (char_length(credits) <= 200),
    CONSTRAINT news_versions_change_note_check CHECK (char_length(change_note) <= 500),
    CONSTRAINT news_versions_decision_note_check CHECK (decision_note IS NULL OR char_length(decision_note) <= 2000),
    CONSTRAINT news_versions_expires_check CHECK (expires_at IS NULL OR publish_at IS NULL OR expires_at > publish_at),
    CONSTRAINT news_versions_number_idx UNIQUE (news_id, number),
    -- The pointers of news name a version of the same record.
    CONSTRAINT news_versions_news_id_id_key UNIQUE (news_id, id)
);
COMMENT ON TABLE news_versions IS
    'A News version (docs/news-workflow.md): a draft is written in place; a submitted version is a snapshot that only its workflow columns change (ticket 09). Only an approved version is published to inscribed.';
-- One draft per record: autosave writes over it.
CREATE UNIQUE INDEX IF NOT EXISTS news_versions_one_draft_idx ON news_versions (news_id) WHERE state = 'draft';
CREATE INDEX IF NOT EXISTS news_versions_event_idx ON news_versions (event_id) WHERE event_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_versions_season_idx ON news_versions (season_id) WHERE season_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_versions_state_idx ON news_versions (state, updated_at DESC) WHERE state <> 'draft';
CREATE INDEX IF NOT EXISTS news_versions_people_idx ON news_versions (created_by);

ALTER TABLE news DROP CONSTRAINT IF EXISTS news_draft_version_fk;
ALTER TABLE news ADD CONSTRAINT news_draft_version_fk FOREIGN KEY (id, draft_version_id)
    REFERENCES news_versions (news_id, id) ON DELETE SET NULL (draft_version_id);
ALTER TABLE news DROP CONSTRAINT IF EXISTS news_pending_version_fk;
ALTER TABLE news ADD CONSTRAINT news_pending_version_fk FOREIGN KEY (id, pending_version_id)
    REFERENCES news_versions (news_id, id) ON DELETE SET NULL (pending_version_id);
ALTER TABLE news DROP CONSTRAINT IF EXISTS news_live_version_fk;
ALTER TABLE news ADD CONSTRAINT news_live_version_fk FOREIGN KEY (id, live_version_id)
    REFERENCES news_versions (news_id, id) ON DELETE SET NULL (live_version_id);

-- A version's Media (spec §4.4): its cover, gallery, attachments, the
-- images of its body and its share image. Ticket 11 adds the Media
-- purposes (news_image, news_file) and the attachment triggers; until then
-- core writes no row here.
CREATE TABLE IF NOT EXISTS news_version_media (
    version_id UUID    NOT NULL REFERENCES news_versions (id) ON DELETE CASCADE,
    media_id   UUID    NOT NULL,
    role       TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (version_id, media_id, role),
    CONSTRAINT news_version_media_role_check CHECK (role IN ('cover', 'gallery', 'attachment', 'body', 'og')),
    CONSTRAINT news_version_media_position_check CHECK (position >= 0)
);
CREATE INDEX IF NOT EXISTS news_version_media_media_idx ON news_version_media (media_id);

-- The audit record (spec §10.1): every change of a News, as one row
-- written in the change's own transaction. No foreign key: a row outlives
-- the record it names (the trash's purge) for its three years.
CREATE TABLE IF NOT EXISTS news_events (
    id                 UUID        PRIMARY KEY,
    news_id            UUID        NOT NULL,
    -- The News's owner Team when the row was written (none: the club): a
    -- Team's record stays readable by Team after the News is purged.
    owner_team_group_id UUID,
    version_id         UUID,
    version_number     INTEGER,
    kind               TEXT        NOT NULL,
    occurred_at        TIMESTAMPTZ NOT NULL,
    actor_id           UUID,
    -- What the actor's right rested on: a Leader of the owner Team (or one
    -- above), a member while the Team lets members write, news:manage,
    -- news:approve, core itself, an import.
    actor_basis        TEXT,
    actor_via_group_id UUID,
    source             TEXT        NOT NULL DEFAULT 'panel',
    surfaces           TEXT[],
    email_decision     TEXT,
    self_approved      BOOLEAN     NOT NULL DEFAULT false,
    note               TEXT,
    -- The publisher's result (ticket 10): inscribed's version, a drift.
    sync               JSONB,
    correlation_id     TEXT        NOT NULL DEFAULT '',
    CONSTRAINT news_events_kind_check CHECK (kind ~ '^[a-z][a-z_.]{0,63}$'),
    CONSTRAINT news_events_basis_check CHECK (actor_basis IS NULL OR actor_basis IN (
        'leader', 'member', 'manager', 'approver', 'system', 'import')),
    CONSTRAINT news_events_source_check CHECK (source IN ('panel', 'skyapp', 'import', 'system')),
    CONSTRAINT news_events_note_check CHECK (note IS NULL OR char_length(note) <= 2000),
    CONSTRAINT news_events_sync_check CHECK (sync IS NULL OR (jsonb_typeof(sync) = 'object' AND octet_length(sync::text) <= 8192)),
    CONSTRAINT news_events_correlation_id_check CHECK (char_length(correlation_id) <= 128)
);
COMMENT ON TABLE news_events IS
    'News audit record (docs/news-workflow.md): who did what to which News and version, when, on what basis. Ids and codes; a free note. Append-only: account erasure only drops the person (actor_id, note), the retention sweep deletes rows three years old (ticket 18).';
CREATE INDEX IF NOT EXISTS news_events_news_idx ON news_events (news_id, occurred_at);
CREATE INDEX IF NOT EXISTS news_events_owner_idx ON news_events (owner_team_group_id, occurred_at) WHERE owner_team_group_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_events_actor_idx ON news_events (actor_id) WHERE actor_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS news_events_occurred_idx ON news_events (occurred_at);

-- A row is written once. The one change is account erasure's: the person
-- (actor_id) and their free note become NULL; nothing else.
CREATE OR REPLACE FUNCTION news_events_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (to_jsonb(NEW) - ARRAY['actor_id', 'note']) IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['actor_id', 'note'])
        OR (NEW.actor_id IS DISTINCT FROM OLD.actor_id AND NEW.actor_id IS NOT NULL)
        OR (NEW.note IS DISTINCT FROM OLD.note AND NEW.note IS NOT NULL) THEN
        RAISE EXCEPTION 'news_events: a row is never changed, only its person dropped'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'news_events_append_only';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS news_events_append_only ON news_events;
CREATE TRIGGER news_events_append_only
    BEFORE UPDATE ON news_events
    FOR EACH ROW EXECUTE FUNCTION news_events_append_only();
