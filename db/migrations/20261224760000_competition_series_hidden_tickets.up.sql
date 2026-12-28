-- A name hidden in a whole Series, by the person's Ticket in a Competition
-- (docs/competitions.md "A hidden name"): theirs alone or in a team. Before, the
-- mark was on an individual Entrant, so who was only ever in teams had none. No
-- account or e-mail is kept here either: who else is the same person is read
-- from the Tickets, and is forgotten with them.
--
-- competition_entrants.name_hidden_in_series stays as it is and is not read or
-- written any more; its marks are copied here.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS competition_series_hidden_tickets (
    competition_id UUID NOT NULL REFERENCES competitions (id),
    ticket_id UUID NOT NULL REFERENCES tickets (id),
    hidden_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (competition_id, ticket_id)
);

INSERT INTO competition_series_hidden_tickets (competition_id, ticket_id)
SELECT m.competition_id, m.ticket_id
FROM competition_entrants e
JOIN competition_entrant_members m ON m.entrant_id = e.id
WHERE e.kind = 'individual' AND e.name_hidden_in_series
ON CONFLICT DO NOTHING;
