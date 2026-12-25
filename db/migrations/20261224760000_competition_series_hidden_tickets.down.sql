-- Rolling back puts the marks back on the individual Entrants. It refuses while
-- a member of a team is hidden in a Series, whom that schema cannot mark.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_series_hidden_tickets') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_series_hidden_tickets IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (
        SELECT 1 FROM competition_series_hidden_tickets h
        WHERE NOT EXISTS (
            SELECT 1 FROM competition_entrant_members m
            JOIN competition_entrants e ON e.id = m.entrant_id
            WHERE m.competition_id = h.competition_id AND m.ticket_id = h.ticket_id AND e.kind = 'individual'))
    THEN
        RAISE EXCEPTION 'team members hidden in a series exist; rolling back 20261224760000 would show them';
    END IF;
    UPDATE competition_entrants e SET name_hidden_in_series = marked.hidden
    FROM (
        SELECT n.id, EXISTS (
            SELECT 1 FROM competition_series_hidden_tickets h
            JOIN competition_entrant_members m ON m.competition_id = h.competition_id AND m.ticket_id = h.ticket_id
            WHERE m.entrant_id = n.id) AS hidden
        FROM competition_entrants n
    ) marked
    WHERE marked.id = e.id AND e.name_hidden_in_series <> marked.hidden;
    DROP TABLE competition_series_hidden_tickets;
END
$$;
