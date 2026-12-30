-- Competitors make their own teams (docs/competition-team-signup.md): which
-- teams one of their own people opened, and the invitation code of such a team.
--
-- opened_by_member is false on the teams there are, which organizers made, and
-- on those the release before writes. A code is kept as its SHA-256 digest
-- alone, one a team, and names nobody. What a competitor does about a team goes
-- to the lifecycle record on their own basis, 'entrant'.
SET LOCAL lock_timeout = '5s';

ALTER TABLE competition_entrants
    ADD COLUMN IF NOT EXISTS opened_by_member BOOLEAN NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS competition_team_invites (
    entrant_id UUID PRIMARY KEY REFERENCES competition_entrants (id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL
        CONSTRAINT competition_team_invites_code_hash_check
        CHECK (code_hash ~ '^[0-9a-f]{64}$'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT competition_team_invites_expiry_check CHECK (expires_at > created_at),
    CONSTRAINT competition_team_invites_code_key UNIQUE (code_hash)
);

-- squawk-ignore ban-drop-constraint -- the wider basis check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_actor_basis_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff', 'judge', 'entrant')) NOT VALID;
