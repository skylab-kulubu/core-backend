-- A Team's polls (docs/team-workspace.md "Polls"): an idea board, where each
-- option is supported, taken as neutral or opposed, or a single or multiple
-- choice. A vote is secret: the row that says who gave it is read only to
-- count and to show that person their own, and goes 30 days after the close;
-- the counts are written when the poll closes and stay.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_polls (
    id                UUID        PRIMARY KEY,
    team_group_id     UUID        NOT NULL,
    season_id         UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    title             TEXT        NOT NULL,
    description       TEXT        NOT NULL DEFAULT '',
    kind              TEXT        NOT NULL,
    weight_support    INTEGER     NOT NULL DEFAULT 10,
    weight_neutral    INTEGER     NOT NULL DEFAULT 2,
    weight_against    INTEGER     NOT NULL DEFAULT -5,
    members_may_add   BOOLEAN     NOT NULL DEFAULT false,
    result_visibility TEXT        NOT NULL DEFAULT 'live',
    closes_at         TIMESTAMPTZ NOT NULL,
    closed_at         TIMESTAMPTZ,
    closed_by         UUID,
    voters            INTEGER,
    outcome           TEXT        NOT NULL DEFAULT '',
    created_by        UUID,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by        UUID,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at       TIMESTAMPTZ,
    archived_by       UUID,
    CONSTRAINT team_polls_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_polls_text_check CHECK (char_length(description) <= 10000 AND char_length(outcome) <= 5000),
    CONSTRAINT team_polls_kind_check CHECK (kind IN ('ideas', 'single', 'multi')),
    CONSTRAINT team_polls_visibility_check CHECK (result_visibility IN ('live', 'after_close')),
    CONSTRAINT team_polls_weights_check CHECK (weight_support BETWEEN -100 AND 100 AND weight_neutral BETWEEN -100 AND 100
        AND weight_against BETWEEN -100 AND 100),
    CONSTRAINT team_polls_closed_check CHECK ((closed_at IS NULL) = (voters IS NULL))
);
COMMENT ON TABLE team_polls IS
    'A Team''s poll (docs/team-workspace.md): open until closed_at, at closes_at the latest.';
COMMENT ON COLUMN team_polls.voters IS
    'How many people had voted when it closed, written with the options'' counts.';
CREATE INDEX IF NOT EXISTS team_polls_team_idx ON team_polls (team_group_id, closes_at);
CREATE INDEX IF NOT EXISTS team_polls_open_idx ON team_polls (closes_at) WHERE closed_at IS NULL;

CREATE TABLE IF NOT EXISTS team_poll_scope (
    poll_id  UUID NOT NULL REFERENCES team_polls (id) ON DELETE CASCADE,
    group_id UUID NOT NULL,
    PRIMARY KEY (poll_id, group_id)
);
COMMENT ON TABLE team_poll_scope IS
    'The Groups a poll is for (Sub-teams of its Team); none: the whole Team.';

CREATE TABLE IF NOT EXISTS team_poll_options (
    id          UUID        PRIMARY KEY,
    poll_id     UUID        NOT NULL REFERENCES team_polls (id) ON DELETE CASCADE,
    position    INTEGER     NOT NULL,
    title       TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    link        TEXT        NOT NULL DEFAULT '',
    proposed_by UUID,
    task_id     UUID,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at TIMESTAMPTZ,
    archived_by UUID,
    CONSTRAINT team_poll_options_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_poll_options_text_check CHECK (char_length(description) <= 2000 AND char_length(link) <= 500),
    CONSTRAINT team_poll_options_position_key UNIQUE (poll_id, position)
);
COMMENT ON COLUMN team_poll_options.task_id IS
    'The task (team_tasks) the option was made into once the poll closed; no foreign key, as tasks are archived, never deleted.';

CREATE TABLE IF NOT EXISTS team_poll_votes (
    option_id UUID        NOT NULL REFERENCES team_poll_options (id) ON DELETE CASCADE,
    user_id   UUID        NOT NULL,
    value     SMALLINT    NOT NULL,
    voted_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (option_id, user_id),
    CONSTRAINT team_poll_votes_value_check CHECK (value IN (-1, 0, 1))
);
COMMENT ON TABLE team_poll_votes IS
    'Who gave which vote: secret. Read to count them and to show a person their own, and by nothing else; deleted 30 days after the close.';
CREATE INDEX IF NOT EXISTS team_poll_votes_user_idx ON team_poll_votes (user_id);

CREATE TABLE IF NOT EXISTS team_poll_option_totals (
    option_id UUID    PRIMARY KEY REFERENCES team_poll_options (id) ON DELETE CASCADE,
    support   INTEGER NOT NULL,
    neutral   INTEGER NOT NULL,
    against   INTEGER NOT NULL,
    CONSTRAINT team_poll_option_totals_check CHECK (support >= 0 AND neutral >= 0 AND against >= 0)
);
COMMENT ON TABLE team_poll_option_totals IS
    'An option''s counts, written when its poll closed: what is left of the votes.';
