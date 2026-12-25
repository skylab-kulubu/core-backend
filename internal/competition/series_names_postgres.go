package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// placesSQL are the places of the Competitions $1.
const placesSQL = `
	SELECT m.competition_id, m.entrant_id, m.ticket_id
	FROM competition_entrant_members m WHERE m.competition_id = ANY($1)
	UNION
	SELECT r.competition_id, m.entrant_id, m.ticket_id
	FROM competition_results r JOIN competition_result_members m ON m.result_id = r.id
	WHERE r.competition_id = ANY($1)`

func collectIDs(ctx context.Context, q querier, sql string, args ...any) ([]uuid.UUID, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// hiddenInSeries are the places of the Competitions whose name a Series hides:
// by the Ticket's own mark there, which needs no Series, or by the mark of any
// Ticket of the same person in the Series the Competition is in.
func hiddenInSeries(ctx context.Context, q querier, competitions ...uuid.UUID) (hiddenNames, error) {
	rows, err := q.Query(ctx, `
		WITH marked AS (
			SELECT c.series_id, t.owner_id, lower(btrim(t.guest_email)) AS email
			FROM competition_series_hidden_tickets h
			JOIN competitions c ON c.id = h.competition_id
			JOIN tickets t ON t.id = h.ticket_id
			WHERE c.series_id IN (SELECT series_id FROM competitions WHERE id = ANY($1))
		)
		SELECT p.entrant_id, p.ticket_id, e.kind = 'team'
		FROM (`+placesSQL+`) p
		JOIN competitions c ON c.id = p.competition_id
		JOIN competition_entrants e ON e.id = p.entrant_id
		JOIN tickets t ON t.id = p.ticket_id
		WHERE EXISTS (SELECT 1 FROM competition_series_hidden_tickets h
				WHERE h.competition_id = p.competition_id AND h.ticket_id = p.ticket_id)
			OR EXISTS (SELECT 1 FROM marked m
				WHERE m.series_id = c.series_id
				  AND (m.owner_id = t.owner_id OR m.email <> '' AND m.email = lower(btrim(t.guest_email))))`, competitions)
	if err != nil {
		return hiddenNames{}, err
	}
	var out hiddenNames
	var at place
	var member bool
	_, err = pgx.ForEachRow(rows, []any{&at.entrant, &at.ticket, &member}, func() error {
		out.add(at, member)
		return nil
	})
	return out, err
}

// keepSeriesNames marks the Tickets of the Competitions, all of one Series,
// whose name it hides by another Ticket's mark, within the tx that publishes a
// result or changes a Competition's Series. The Series is held, so a name shown
// again meanwhile is not hidden back.
func keepSeriesNames(ctx context.Context, tx pgx.Tx, competitions ...uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM competition_series WHERE id IN (SELECT series_id FROM competitions WHERE id = ANY($1)) FOR SHARE`, competitions); err != nil {
		return err
	}
	hidden, err := hiddenInSeries(ctx, tx, competitions...)
	if err != nil {
		return err
	}
	entrants, tickets := hidden.places()
	// In one order, so two of these on the same rows do not deadlock.
	_, err = tx.Exec(ctx, `
		INSERT INTO competition_series_hidden_tickets (competition_id, ticket_id)
		SELECT DISTINCT e.competition_id, p.ticket_id
		FROM unnest($1::uuid[], $2::uuid[]) p (entrant_id, ticket_id)
		JOIN competition_entrants e ON e.id = p.entrant_id
		ORDER BY 1, 2
		ON CONFLICT DO NOTHING`, entrants, tickets)
	return err
}

// seriesPeople are who the Tickets of the Competitions are of: those in their
// places, and the marked ones that are in none any more.
func seriesPeople(ctx context.Context, q querier, competitions []uuid.UUID) ([]seriesPerson, error) {
	rows, err := q.Query(ctx, `
		SELECT t.id, t.owner_id, COALESCE(t.guest_email, '') FROM tickets t
		WHERE t.id IN (
			SELECT p.ticket_id FROM (`+placesSQL+`) p
			UNION
			SELECT ticket_id FROM competition_series_hidden_tickets WHERE competition_id = ANY($1))`, competitions)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (seriesPerson, error) {
		var ticket uuid.UUID
		var owner *uuid.UUID
		var email string
		err := row.Scan(&ticket, &owner, &email)
		return newSeriesPerson(ticket, owner, email), err
	})
}

func (s *PostgresStore) SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockSeries(ctx, tx, in.SeriesID); err != nil {
			return err
		}
		var competitionID uuid.UUID
		var kind string
		err := tx.QueryRow(ctx, `
			SELECT n.competition_id, n.kind
			FROM competition_entrants n JOIN competitions c ON c.id = n.competition_id
			WHERE n.id = $1 AND c.series_id = $2`, in.EntrantID, in.SeriesID).Scan(&competitionID, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		tickets, err := collectIDs(ctx, tx, `SELECT p.ticket_id FROM (`+placesSQL+`) p WHERE p.entrant_id = $2`,
			[]uuid.UUID{competitionID}, in.EntrantID)
		if err != nil {
			return err
		}
		competitions, err := collectIDs(ctx, tx, `SELECT id FROM competitions WHERE series_id = $1`, in.SeriesID)
		if err != nil {
			return err
		}
		people, err := seriesPeople(ctx, tx, competitions)
		if err != nil {
			return err
		}
		one, err := in.person(kind, tickets, people)
		if err != nil || one == nil {
			return err
		}
		if !in.Hidden {
			hidden, err := hiddenInSeries(ctx, tx, competitionID)
			if err != nil || !hidden.has(place{in.EntrantID, one.ticket}) {
				return err
			}
		}
		change := `DELETE FROM competition_series_hidden_tickets WHERE competition_id = ANY($1) AND ticket_id = ANY($2)`
		if in.Hidden {
			change = `INSERT INTO competition_series_hidden_tickets (competition_id, ticket_id)
				SELECT DISTINCT p.competition_id, p.ticket_id FROM (` + placesSQL + `) p WHERE p.ticket_id = ANY($2)
				ON CONFLICT DO NOTHING`
		}
		tag, err := tx.Exec(ctx, change, competitions, ticketsOf(*one, people))
		// Already hidden is no reason to stop: the mark that does it may be of
		// a Competition that leaves. With nothing new to mark there is no row.
		if err != nil || in.Hidden && tag.RowsAffected() == 0 {
			return err
		}
		return audit.RecordSeries(ctx, tx, in.SeriesID, in.kind(), in.By, in.data())
	}))
}
