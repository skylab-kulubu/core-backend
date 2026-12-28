package competition

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

func (s *PostgresStore) Awards(ctx context.Context, competitionID uuid.UUID) ([]Award, error) {
	return queryAwards(ctx, s.pool, competitionID)
}

func queryAwards(ctx context.Context, q querier, competitionID uuid.UUID) ([]Award, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id, a.title, a.kind, a.rank_from, a.rank_to, a.position, a.archived_at, a.created_at, a.updated_at,
			ARRAY(SELECT g.entrant_id FROM competition_award_recipients g WHERE g.award_id = a.id ORDER BY g.given_at, g.entrant_id),
			EXISTS (SELECT 1 FROM competition_results r JOIN competition_result_rows w ON w.result_id = r.id
				WHERE r.competition_id = a.competition_id AND w.awards @> jsonb_build_array(jsonb_build_object('id', a.id)))
		FROM competition_awards a WHERE a.competition_id = $1
		ORDER BY a.position, a.created_at, a.id`, competitionID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Award, error) {
		var a Award
		err := row.Scan(&a.ID, &a.Title, &a.Kind, &a.RankFrom, &a.RankTo, &a.Position, &a.ArchivedAt, &a.CreatedAt, &a.UpdatedAt,
			&a.Recipients, &a.Published)
		return a, err
	})
	if out == nil {
		out = []Award{}
	}
	return out, err
}

func (s *PostgresStore) ChangeAwards(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change AwardChange) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// An Entrant's status changes under the same row.
		c, err := lockCompetition(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		if c.ArchivedAt != nil {
			return ErrNotFound
		}
		if !allowed(c.Status, scoreStatuses) {
			return ErrStatus
		}
		entrants, err := entrantStatusesOf(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		old, err := queryAwards(ctx, tx, competitionID)
		if err != nil {
			return err
		}
		given := make([]Award, len(old))
		for i, a := range old {
			a.Recipients = slices.Clone(a.Recipients)
			given[i] = a
		}
		awards, kind, data, err := change(given, entrants)
		if err != nil || kind == "" {
			return err
		}
		if err := writeAwards(ctx, tx, competitionID, old, awards); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, kind, by, data)
	}))
}

func entrantStatusesOf(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := tx.Query(ctx, `SELECT id, status FROM competition_entrants WHERE competition_id = $1`, competitionID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]string{}
	var id uuid.UUID
	var status string
	_, err = pgx.ForEachRow(rows, []any{&id, &status}, func() error {
		out[id] = status
		return nil
	})
	return out, err
}

// writeAwards turns the old list into awards, numbered in their order, and
// writes only what differs.
func writeAwards(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, old, awards []Award) error {
	batch := &pgx.Batch{}
	for _, was := range old {
		if awardIndex(awards, was.ID) < 0 {
			batch.Queue(`DELETE FROM competition_award_recipients WHERE award_id = $1`, was.ID)
			batch.Queue(`DELETE FROM competition_awards WHERE id = $1`, was.ID)
		}
	}
	for i, a := range awards {
		a.Position = i + 1
		at := awardIndex(old, a.ID)
		var was Award
		if at < 0 {
			batch.Queue(`
				INSERT INTO competition_awards (id, competition_id, title, kind, rank_from, rank_to, position)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				a.ID, competitionID, a.Title, a.Kind, a.RankFrom, a.RankTo, a.Position)
		} else if was = old[at]; !a.sameRow(was) {
			batch.Queue(`
				UPDATE competition_awards SET title = $2, rank_from = $3, rank_to = $4, position = $5, archived_at = $6, updated_at = now()
				WHERE id = $1`, a.ID, a.Title, a.RankFrom, a.RankTo, a.Position, a.ArchivedAt)
		}
		for _, id := range was.Recipients {
			if !slices.Contains(a.Recipients, id) {
				batch.Queue(`DELETE FROM competition_award_recipients WHERE award_id = $1 AND entrant_id = $2`, a.ID, id)
			}
		}
		for _, id := range a.Recipients {
			if !slices.Contains(was.Recipients, id) {
				batch.Queue(`INSERT INTO competition_award_recipients (award_id, competition_id, entrant_id) VALUES ($1, $2, $3)`,
					a.ID, competitionID, id)
			}
		}
	}
	return tx.SendBatch(ctx, batch).Close()
}
