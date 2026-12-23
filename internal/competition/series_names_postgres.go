package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// samePersonSQL pairs an Entrant h with each Entrant n of its person in the
// Series h's Competition is in, itself included: the same Ticket owner or the
// same guest e-mail. A team is nobody's.
const samePersonSQL = `
	FROM competition_entrants h
	JOIN competitions hc ON hc.id = h.competition_id
	JOIN competitions nc ON nc.series_id = hc.series_id
	JOIN competition_entrants n ON n.competition_id = nc.id
	JOIN competition_entrant_members hm ON hm.entrant_id = h.id
	JOIN tickets ht ON ht.id = hm.ticket_id
	JOIN competition_entrant_members nm ON nm.entrant_id = n.id
	JOIN tickets nt ON nt.id = nm.ticket_id
	WHERE h.kind = 'individual' AND n.kind = 'individual'
	  AND (nt.owner_id = ht.owner_id
		OR btrim(ht.guest_email) <> '' AND lower(btrim(nt.guest_email)) = lower(btrim(ht.guest_email)))`

// memberHiddenInSeriesSQL is whether the Series hides the name of a member w
// of a team in a result (t is their Ticket): by the mark of any Entrant of the
// same person in it, as samePersonSQL pairs them.
const memberHiddenInSeriesSQL = `EXISTS (
	SELECT 1 FROM competition_results nr
	JOIN competitions nc ON nc.id = nr.competition_id
	JOIN competitions hc ON hc.series_id = nc.series_id
	JOIN competition_entrants h ON h.competition_id = hc.id AND h.kind = 'individual' AND h.name_hidden_in_series
	JOIN competition_entrant_members hm ON hm.entrant_id = h.id
	JOIN tickets ht ON ht.id = hm.ticket_id
	WHERE nr.id = w.result_id
	  AND (t.owner_id = ht.owner_id
		OR btrim(ht.guest_email) <> '' AND lower(btrim(t.guest_email)) = lower(btrim(ht.guest_email))))`

func entrantIDs(ctx context.Context, q querier, sql string, args ...any) ([]uuid.UUID, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// hiddenInSeries are those of the Entrants whose name their Series hides.
func hiddenInSeries(ctx context.Context, q querier, entrants []uuid.UUID) (map[uuid.UUID]bool, error) {
	ids, err := entrantIDs(ctx, q, `
		SELECT id FROM competition_entrants WHERE id = ANY($1) AND name_hidden_in_series
		UNION
		SELECT n.id `+samePersonSQL+` AND h.name_hidden_in_series AND n.id = ANY($1)`, entrants)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// keepSeriesNames marks the Competition's Entrants whose name its Series hides
// by another Entrant's mark, within the tx that publishes its result or
// changes its Series. The Series is held, so a name shown again meanwhile is
// not hidden back.
func keepSeriesNames(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM competition_series WHERE id = (SELECT series_id FROM competitions WHERE id = $1) FOR SHARE`, competitionID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		UPDATE competition_entrants SET name_hidden_in_series = true
		WHERE competition_id = $1 AND NOT name_hidden_in_series
		  AND id IN (SELECT n.id `+samePersonSQL+` AND h.name_hidden_in_series AND n.competition_id = $1)`, competitionID)
	return err
}

func (s *PostgresStore) SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockSeries(ctx, tx, in.SeriesID); err != nil {
			return err
		}
		var known bool
		err := tx.QueryRow(ctx, `
			SELECT n.kind = 'individual' AND EXISTS (
				SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
				WHERE m.entrant_id = n.id AND (t.owner_id IS NOT NULL OR btrim(t.guest_email) <> ''))
			FROM competition_entrants n JOIN competitions c ON c.id = n.competition_id
			WHERE n.id = $1 AND c.series_id = $2`, in.EntrantID, in.SeriesID).Scan(&known)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Hidden && !known {
			return ErrPersonUnknown
		}
		ids := []uuid.UUID{in.EntrantID}
		now, err := hiddenInSeries(ctx, tx, ids)
		if err != nil || now[in.EntrantID] == in.Hidden {
			return err
		}
		// A guest's Ticket linked to an account joins the two, so the
		// person's Entrants are found by each other's, not the first's alone.
		for {
			more, err := entrantIDs(ctx, tx, `SELECT DISTINCT n.id `+samePersonSQL+` AND h.id = ANY($1) AND n.id <> ALL($1)`, ids)
			if err != nil {
				return err
			}
			if len(more) == 0 {
				break
			}
			ids = append(ids, more...)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_entrants SET name_hidden_in_series = $2, updated_at = clock_timestamp()
			WHERE id = ANY($1) AND name_hidden_in_series <> $2`, ids, in.Hidden); err != nil {
			return err
		}
		return audit.RecordSeries(ctx, tx, in.SeriesID, in.kind(), in.By, audit.Data{EntrantID: &in.EntrantID})
	}))
}
