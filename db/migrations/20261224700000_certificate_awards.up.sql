-- Award certificates (docs/award-certificates.md): a certificate of an Award
-- in a published Competition result, beside the participation ones. It keeps
-- what it prints (the Award's title, the place, the Competition's and the
-- team's name) as it was issued. They go through the same batches, jobs and
-- mail queue; one batch is one Award of one published version.
--
--   * certificates_event_ticket_participation_key takes the place of
--     certificates_event_ticket_active_idx: a Ticket has one active
--     participation certificate, and beside it one per Award
--     (certificates_award_ticket_key).
--   * competition_certificates: the Competitions whose Award certificates
--     were asked for, and the version they stand on. A later version moves
--     them to itself.
--   * superseded_by_result_id tells a certificate a later version took back
--     from one a person revoked.
--
-- The release before runs on the new schema: it reads and writes none of the
-- new columns, and there is no award row until this one writes it. Its job
-- worker does not know the kind, and its bindings list refuses the two new
-- scopes: the first Award certificate or binding is made once this release
-- alone is running.
--
-- The checks and keys over the rows there are come NOT VALID; 20261224700100
-- validates them.
SET LOCAL lock_timeout = '5s';

ALTER TABLE certificates
    ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'participation',
    ADD COLUMN IF NOT EXISTS competition_id UUID,
    ADD COLUMN IF NOT EXISTS competition_result_id UUID,
    ADD COLUMN IF NOT EXISTS award_id UUID,
    ADD COLUMN IF NOT EXISTS award_title TEXT,
    ADD COLUMN IF NOT EXISTS award_rank INTEGER,
    ADD COLUMN IF NOT EXISTS competition_name TEXT,
    ADD COLUMN IF NOT EXISTS team_name TEXT,
    ADD COLUMN IF NOT EXISTS superseded_by_result_id UUID;

ALTER TABLE certificate_batches
    ADD COLUMN IF NOT EXISTS competition_id UUID,
    ADD COLUMN IF NOT EXISTS competition_result_id UUID,
    ADD COLUMN IF NOT EXISTS award_id UUID;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.certificates'::regclass AND conname = 'certificates_award_check'
    ) THEN
        ALTER TABLE certificates
            ADD CONSTRAINT certificates_award_check CHECK (
                CASE kind
                    WHEN 'participation' THEN num_nonnulls(competition_id, competition_result_id, award_id, award_title,
                        award_rank, competition_name, team_name, superseded_by_result_id) = 0
                    WHEN 'award' THEN num_nonnulls(competition_id, competition_result_id, award_id, award_title,
                        award_rank, competition_name, team_name) = 7
                    ELSE false
                END) NOT VALID,
            ADD CONSTRAINT certificates_competition_award_fkey
                FOREIGN KEY (award_id, competition_id) REFERENCES competition_awards (id, competition_id) NOT VALID,
            ADD CONSTRAINT certificates_competition_result_fkey
                FOREIGN KEY (competition_result_id) REFERENCES competition_results (id) NOT VALID;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.certificate_batches'::regclass AND conname = 'certificate_batches_award_check'
    ) THEN
        ALTER TABLE certificate_batches
            ADD CONSTRAINT certificate_batches_award_check CHECK (
                CASE reason
                    WHEN 'award' THEN num_nonnulls(competition_id, competition_result_id, award_id) = 3
                    WHEN 'reissue' THEN num_nonnulls(competition_id, competition_result_id, award_id) IN (0, 3)
                    ELSE num_nonnulls(competition_id, competition_result_id, award_id) = 0
                END) NOT VALID,
            ADD CONSTRAINT certificate_batches_competition_award_fkey
                FOREIGN KEY (award_id, competition_id) REFERENCES competition_awards (id, competition_id) NOT VALID,
            ADD CONSTRAINT certificate_batches_competition_result_fkey
                FOREIGN KEY (competition_result_id) REFERENCES competition_results (id) NOT VALID;
    END IF;
END
$$;

-- squawk-ignore ban-drop-constraint -- the wider reason check replaces it in the same transaction; every row there is holds it
ALTER TABLE certificate_batches DROP CONSTRAINT IF EXISTS certificate_batches_reason_check;
ALTER TABLE certificate_batches ADD CONSTRAINT certificate_batches_reason_check
    CHECK (reason IN ('finalization', 'manual', 'reissue', 'rescan', 'award')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider source check replaces it in the same transaction; every row there is holds it
ALTER TABLE certificate_batches DROP CONSTRAINT IF EXISTS certificate_batches_template_source_check;
ALTER TABLE certificate_batches ADD CONSTRAINT certificate_batches_template_source_check
    CHECK (template_source IN ('award', 'competition', 'event', 'ownerTeam', 'clubDefault')) NOT VALID;

-- squawk-ignore ban-drop-constraint -- the wider scope check replaces it in the same transaction; every row there is holds it
ALTER TABLE certificate_template_bindings DROP CONSTRAINT IF EXISTS certificate_template_bindings_scope_check;
ALTER TABLE certificate_template_bindings ADD CONSTRAINT certificate_template_bindings_scope_check
    CHECK (scope IN ('club', 'ownerTeam', 'event', 'competition', 'award')) NOT VALID;

-- squawk-ignore require-concurrent-index-creation -- the table holds the club's few thousand certificates, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS certificates_event_ticket_participation_key
    ON certificates (event_id, ticket_id) WHERE revoked_at IS NULL AND kind = 'participation';
-- squawk-ignore require-concurrent-index-creation -- the table holds the club's few thousand certificates, and the ALTER above already locks it in this transaction
CREATE UNIQUE INDEX IF NOT EXISTS certificates_award_ticket_key
    ON certificates (award_id, ticket_id) WHERE revoked_at IS NULL AND kind = 'award';
-- squawk-ignore require-concurrent-index-creation -- the table holds the club's few thousand certificates, and the ALTER above already locks it in this transaction
CREATE INDEX IF NOT EXISTS certificates_competition_idx
    ON certificates (competition_id) WHERE kind = 'award';
-- squawk-ignore require-concurrent-index-deletion -- the ALTER above already locks the table in this transaction, and the new key covers its rows
DROP INDEX IF EXISTS certificates_event_ticket_active_idx;
-- squawk-ignore require-concurrent-index-creation -- the table holds a few batches per Event, and the ALTER above already locks it in this transaction
CREATE INDEX IF NOT EXISTS certificate_batches_competition_idx
    ON certificate_batches (competition_id, created_at DESC) WHERE award_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS competition_certificates (
    competition_id UUID PRIMARY KEY REFERENCES competitions (id),
    -- The published version its certificates stand on.
    result_id UUID NOT NULL REFERENCES competition_results (id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The club's template of an Award certificate, where no bound one prints the
-- Award. It has no binding: core knows it by its id.
INSERT INTO certificate_templates (
    id, name, owner_team, source_kind, source_ref, draft_layout, system
) VALUES (
    '7a1e0b9e-8b79-4f84-a6d2-2cf2bd4e8f02',
    'SKY LAB Varsayılan Derece Sertifikası',
    '',
    'sky',
    'system-default-award',
    '{
      "width":1123,
      "height":794,
      "orientation":"landscape",
      "backgroundColor":"#ffffff",
      "elements":[
        {"id":"brand","kind":"staticText","text":"SKY LAB","x":86,"y":84,"width":951,"height":42,"fontFamily":"Arial","fontSize":22,"fontWeight":700,"color":"#111111","align":"center","opacity":1},
        {"id":"label","kind":"awardTitle","x":86,"y":172,"width":951,"height":58,"fontFamily":"Arial","fontSize":34,"fontWeight":600,"color":"#5b21b6","align":"center","opacity":1,"fit":"shrink"},
        {"id":"recipient","kind":"recipientName","x":120,"y":272,"width":883,"height":86,"fontFamily":"Arial","fontSize":48,"fontWeight":700,"color":"#111111","align":"center","opacity":1,"fit":"shrink"},
        {"id":"team","kind":"teamName","x":150,"y":362,"width":823,"height":40,"fontFamily":"Arial","fontSize":22,"fontWeight":500,"color":"#525252","align":"center","opacity":1,"fit":"shrink"},
        {"id":"competition","kind":"competitionName","x":150,"y":420,"width":823,"height":52,"fontFamily":"Arial","fontSize":28,"fontWeight":500,"color":"#262626","align":"center","opacity":1,"fit":"shrink"},
        {"id":"event","kind":"eventName","x":150,"y":476,"width":823,"height":40,"fontFamily":"Arial","fontSize":20,"fontWeight":400,"color":"#525252","align":"center","opacity":1,"fit":"shrink"},
        {"id":"serial","kind":"serial","x":86,"y":673,"width":520,"height":28,"fontFamily":"Arial","fontSize":12,"fontWeight":400,"color":"#737373","align":"left","opacity":1},
        {"id":"verify","kind":"verificationQr","x":891,"y":610,"width":132,"height":132,"opacity":1}
      ]
    }'::jsonb,
    true
) ON CONFLICT (id) DO NOTHING;

INSERT INTO certificate_template_versions (id, template_id, version, layout, checksum)
SELECT '89c0bfe1-5be5-4ddb-8686-4865f51e3402', id, 1, draft_layout, 'system-default-award-v1'
FROM certificate_templates
WHERE id = '7a1e0b9e-8b79-4f84-a6d2-2cf2bd4e8f02'
ON CONFLICT DO NOTHING;
