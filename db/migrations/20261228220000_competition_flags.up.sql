-- Tasks solved by their flag (docs/competition-flags.md): the flags of a task,
-- its hints and who opened them, and what the Entrants tried. A solve is a row
-- of the ledger (competition_submissions), what a hint cost an adjustment.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

-- No flag is in any column as text. A static one is a keyed digest, secret
-- its 32 bytes; of a regex the pattern is encrypted. key_id is which key did
-- it, never the key: with another one the task cannot be solved until its
-- flags are set again.
CREATE TABLE IF NOT EXISTS competition_item_secrets (
    id UUID PRIMARY KEY,
    item_id UUID NOT NULL REFERENCES competition_items (id),
    position INTEGER NOT NULL,
    kind TEXT NOT NULL,
    case_insensitive BOOLEAN NOT NULL,
    key_id BYTEA NOT NULL,
    secret BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_item_secrets_position_check CHECK (position >= 1),
    CONSTRAINT competition_item_secrets_kind_check CHECK (kind IN ('static', 'regex')),
    CONSTRAINT competition_item_secrets_key_check CHECK (octet_length(key_id) = 8),
    CONSTRAINT competition_item_secrets_secret_check
        CHECK (CASE kind WHEN 'static' THEN octet_length(secret) = 32 ELSE octet_length(secret) BETWEEN 29 AND 4096 END),
    CONSTRAINT competition_item_secrets_position_key UNIQUE (item_id, position)
);
COMMENT ON TABLE competition_item_secrets IS
    'The flags of a Competition''s task, as keyed digests and encrypted patterns (docs/competition-flags.md). Never answered to anyone.';

-- cost is in whole points.
CREATE TABLE IF NOT EXISTS competition_item_hints (
    id UUID PRIMARY KEY,
    item_id UUID NOT NULL REFERENCES competition_items (id),
    position INTEGER NOT NULL,
    cost INTEGER NOT NULL,
    body TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT competition_item_hints_position_check CHECK (position >= 1),
    CONSTRAINT competition_item_hints_cost_check CHECK (cost BETWEEN 0 AND 1000000),
    CONSTRAINT competition_item_hints_body_check CHECK (btrim(body) <> '' AND char_length(body) <= 2000)
);
CREATE INDEX IF NOT EXISTS competition_item_hints_item_idx ON competition_item_hints (item_id, position);

-- An Entrant opens a hint once. adjustment_id is what it cost, NULL for a free
-- one. Who of a team did it is not written.
CREATE TABLE IF NOT EXISTS competition_hint_openings (
    hint_id UUID NOT NULL REFERENCES competition_item_hints (id),
    entrant_id UUID NOT NULL REFERENCES competition_entrants (id),
    adjustment_id UUID REFERENCES competition_adjustments (id),
    opened_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (hint_id, entrant_id)
);
CREATE INDEX IF NOT EXISTS competition_hint_openings_entrant_idx ON competition_hint_openings (entrant_id);

-- Every flag an Entrant tried and whether it was right, not what it was nor
-- who of a team tried it. The retention sweep deletes them;
-- competition_flag_counts keeps how many were wrong.
CREATE TABLE IF NOT EXISTS competition_flag_attempts (
    id UUID PRIMARY KEY,
    competition_id UUID NOT NULL,
    stage_id UUID NOT NULL,
    item_id UUID NOT NULL,
    entrant_id UUID NOT NULL,
    submitted_at TIMESTAMPTZ NOT NULL,
    correct BOOLEAN NOT NULL,
    CONSTRAINT competition_flag_attempts_stage_fkey
        FOREIGN KEY (stage_id, competition_id) REFERENCES competition_stages (id, competition_id),
    CONSTRAINT competition_flag_attempts_item_fkey
        FOREIGN KEY (item_id, stage_id) REFERENCES competition_items (id, stage_id),
    CONSTRAINT competition_flag_attempts_entrant_fkey
        FOREIGN KEY (entrant_id, competition_id) REFERENCES competition_entrants (id, competition_id)
);
CREATE INDEX IF NOT EXISTS competition_flag_attempts_entrant_idx
    ON competition_flag_attempts (competition_id, stage_id, entrant_id, submitted_at);

CREATE TABLE IF NOT EXISTS competition_flag_counts (
    item_id UUID NOT NULL REFERENCES competition_items (id),
    entrant_id UUID NOT NULL REFERENCES competition_entrants (id),
    wrong INTEGER NOT NULL,
    PRIMARY KEY (item_id, entrant_id),
    CONSTRAINT competition_flag_counts_wrong_check CHECK (wrong >= 1)
);
