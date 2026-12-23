package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) SetManualScores(ctx context.Context, w ManualScores) ([]Entry, error) {
	var out []Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Alone: a single score write holds the same row, shared, before the
		// score's, so no other write of the Competition is under way, two
		// requests with Entrants in common never wait for each other's rows,
		// and what is read here is what is written over.
		if err := lockAlone(ctx, tx, w.CompetitionID, scoreStatuses); err != nil {
			return err
		}
		ledger, err := queryEntries(ctx, tx, w.CompetitionID)
		if err != nil {
			return err
		}
		// The same request at the same time wrote them while this one waited.
		if out, err = w.prior(ledger); err != nil || out != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM competition_entrants WHERE competition_id = $1 AND status = 'active'`, w.CompetitionID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		active := make(map[uuid.UUID]bool, len(ids))
		for _, id := range ids {
			active[id] = true
		}
		if err := w.checkAll(active, w.live(ledger)); err != nil {
			return err
		}
		var replaced []uuid.UUID
		for _, item := range w.Items {
			if item.ReplacesID != nil {
				replaced = append(replaced, *item.ReplacesID)
			}
		}
		if len(replaced) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE competition_submissions SET revoked_at = now(), revoked_by = $2, revoke_reason = $3,
					revoked_basis = NULLIF($4, '')
				WHERE id = ANY($1)`, replaced, w.Actor, w.Reason, w.Basis); err != nil {
				return err
			}
		}
		batch := &pgx.Batch{}
		out = make([]Entry, len(w.Items))
		for i, item := range w.Items {
			batch.Queue(`
				INSERT INTO competition_submissions (id, competition_id, stage_id, entrant_id, source, value, recorded_by, replaces_id, actor_basis, request_hash)
				VALUES ($1, $2, $3, $4, 'manual', $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''))
				RETURNING `+entryCols,
				uuid.New(), w.CompetitionID, w.StageID, item.EntrantID, int64(item.Points), w.Actor, item.ReplacesID, w.Basis, w.RequestHash,
			).QueryRow(func(row pgx.Row) error {
				var err error
				out[i], err = scanEntry(row)
				return err
			})
		}
		return tx.SendBatch(ctx, batch).Close()
	})
	if err != nil {
		return nil, writeErr(err)
	}
	return out, nil
}

func (s *PostgresStore) AddFromAttendance(ctx context.Context, competitionID, eventID uuid.UUID, scope AttendanceScope, actor *uuid.UUID) ([]uuid.UUID, int, error) {
	var ids []uuid.UUID
	skipped := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Alone: a Ticket another request is adding is skipped, not refused.
		if err := lockAlone(ctx, tx, competitionID, entrantStatuses); err != nil {
			return err
		}
		// A Ticket being cancelled now holds its row: it is waited for and
		// left out.
		rows, err := tx.Query(ctx, `
			SELECT t.id, t.created_at,
				EXISTS (SELECT 1 FROM competition_entrant_members m WHERE m.ticket_id = t.id AND m.competition_id = $2) AS taken
			FROM tickets t
			WHERE t.event_id = $1 AND t.status = 'active'
			  AND ($3 OR EXISTS (SELECT 1 FROM ticket_checkins c WHERE c.ticket_id = t.id))
			ORDER BY t.id
			FOR SHARE OF t`, eventID, competitionID, scope == AttendanceAll)
		if err != nil {
			return err
		}
		type attendee struct {
			ID        uuid.UUID
			CreatedAt time.Time
			Taken     bool
		}
		tickets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[attendee])
		if err != nil {
			return err
		}
		slices.SortStableFunc(tickets, func(a, b attendee) int { return a.CreatedAt.Compare(b.CreatedAt) })
		var ticketIDs []uuid.UUID
		for _, t := range tickets {
			if t.Taken {
				skipped++
			} else {
				ticketIDs = append(ticketIDs, t.ID)
			}
		}
		ids, err = insertIndividuals(ctx, tx, competitionID, ticketIDs, actor)
		return err
	})
	if err != nil {
		return nil, 0, writeErr(err)
	}
	return ids, skipped, nil
}
