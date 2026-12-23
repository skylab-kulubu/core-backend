SET LOCAL lock_timeout = '5s';

-- Rolling back drops every assignment: the release before reads none, and
-- the organizers keep the Competition. What staff wrote stays in the ledger
-- with its basis.
DROP TABLE IF EXISTS competition_staff;
