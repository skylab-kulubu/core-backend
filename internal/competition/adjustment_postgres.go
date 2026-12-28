package competition

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

const adjustmentCols = `id, competition_id, stage_id, entrant_id, kind, value, ahead_of, reason, occurred_at, recorded_at,
	recorded_by, COALESCE(actor_basis, ''), revoked_at, revoked_by, COALESCE(revoke_reason, ''), COALESCE(revoked_basis, '')`

func scanAdjustment(row pgx.Row) (Adjustment, error) {
	var a Adjustment
	var value int64
	err := row.Scan(&a.ID, &a.CompetitionID, &a.StageID, &a.EntrantID, &a.Kind, &value, &a.AheadOf, &a.Reason,
		&a.OccurredAt, &a.RecordedAt, &a.RecordedBy, &a.Basis, &a.RevokedAt, &a.RevokedBy, &a.RevokeReason, &a.RevokedBasis)
	if a.Kind != AdjustmentTiebreak {
		p := scoring.Points(value)
		a.Points = &p
	}
	return a, err
}

// lockAlone holds the Competition's row within tx for a write that must be
// the only one, and checks its status, one of in, again: a cancellation
// waits for the write or is seen by it, as does every other write of the
// Competition (lockToWrite), so two tiebreaks of the same tie are written
// one after the other.
func lockAlone(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, in []Status) error {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM competitions WHERE id = $1 AND archived_at IS NULL FOR NO KEY UPDATE`,
		competitionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !allowed(Status(status), in) {
		return ErrStatus
	}
	return nil
}

func adjustmentByRequest(ctx context.Context, q querier, competitionID, actor uuid.UUID, hash string) (Adjustment, bool, error) {
	a, err := scanAdjustment(q.QueryRow(ctx, `SELECT `+adjustmentCols+` FROM competition_adjustments
		WHERE competition_id = $1 AND recorded_by = $2 AND request_hash = $3`, competitionID, actor, hash))
	if errors.Is(err, pgx.ErrNoRows) {
		return Adjustment{}, false, nil
	}
	return a, err == nil, err
}

func (s *PostgresStore) AdjustmentByRequest(ctx context.Context, competitionID, actor uuid.UUID, hash string) (Adjustment, bool, error) {
	return adjustmentByRequest(ctx, s.pool, competitionID, actor, hash)
}

func (s *PostgresStore) AddAdjustment(ctx context.Context, stage Stage, a AdjustmentWrite) (Adjustment, error) {
	var out Adjustment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockAlone(ctx, tx, a.CompetitionID, scoreStatuses); err != nil {
			return err
		}
		if a.RequestHash != "" && a.RecordedBy != nil {
			// The same request at the same time wrote it while this one
			// waited for the lock.
			prior, found, err := adjustmentByRequest(ctx, tx, a.CompetitionID, *a.RecordedBy, a.RequestHash)
			if err != nil {
				return err
			}
			if found {
				out = prior
				return nil
			}
		}
		// A withdrawal holds the Competition's row too, so it either came
		// first and is seen here, or waits for the adjustment.
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM competition_entrants WHERE id = $2 AND competition_id = $1`,
			a.CompetitionID, a.EntrantID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUnknownEntrant
		}
		if err != nil {
			return err
		}
		if status != EntrantActive {
			return ErrEntrantStatus
		}
		// The Stage of now, not of when stage was read: a tie is its setting's,
		// and a later one's Entrants change. The first one has everybody.
		if a.Kind == AdjustmentTiebreak || stage.Position > 1 {
			if stage, err = queryStage(ctx, tx, a.CompetitionID, stage.ID); err != nil {
				return err
			}
		}
		if !stage.has(a.EntrantID) {
			return ErrNotInStage
		}
		var value int64
		if a.Kind == AdjustmentTiebreak {
			l, err := queryLedger(ctx, tx, a.CompetitionID)
			if err != nil {
				return err
			}
			if a.AheadOf, err = l.organizers().decideOver(stage, a.EntrantID, a.SeenAheadOf); err != nil {
				return err
			}
		} else {
			value = int64(*a.Points)
		}
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanAdjustment(tx.QueryRow(ctx, `
			INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, ahead_of, reason, recorded_by, actor_basis, request_hash,
				occurred_at, recorded_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), NULLIF($11, ''), $12, $12)
			RETURNING `+adjustmentCols,
			uuid.New(), a.CompetitionID, a.StageID, a.EntrantID, a.Kind, value, a.AheadOf, a.Reason, a.RecordedBy, a.Basis, a.RequestHash, at))
		return err
	})
	if err != nil {
		return Adjustment{}, writeErr(err)
	}
	return out, nil
}

func (s *PostgresStore) RevokeAdjustment(ctx context.Context, competitionID, adjustmentID uuid.UUID, actor *uuid.UUID, basis, reason string) (Adjustment, error) {
	var out Adjustment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockAlone(ctx, tx, competitionID, scoreStatuses); err != nil {
			return err
		}
		var revoked bool
		err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM competition_adjustments WHERE id = $2 AND competition_id = $1`,
			competitionID, adjustmentID).Scan(&revoked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if revoked {
			return ErrConflict
		}
		at, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanAdjustment(tx.QueryRow(ctx, `
			UPDATE competition_adjustments SET revoked_at = $5, revoked_by = $2, revoke_reason = $3,
				revoked_basis = NULLIF($4, '')
			WHERE id = $1
			RETURNING `+adjustmentCols, adjustmentID, actor, reason, basis, at))
		return err
	})
	if err != nil {
		return Adjustment{}, writeErr(err)
	}
	return out, nil
}

func (s *PostgresStore) Adjustments(ctx context.Context, competitionID uuid.UUID) ([]Adjustment, error) {
	return queryAdjustments(ctx, s.pool, competitionID)
}

func queryAdjustments(ctx context.Context, q querier, competitionID uuid.UUID) ([]Adjustment, error) {
	rows, err := q.Query(ctx, `SELECT `+adjustmentCols+` FROM competition_adjustments
		WHERE competition_id = $1 ORDER BY recorded_at, id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Adjustment{}
	for rows.Next() {
		a, err := scanAdjustment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, queryHintOf(ctx, q, competitionID, out)
}

// queryHintOf puts on each of the adjustments a hint cost the Item it is a hint
// of.
func queryHintOf(ctx context.Context, q querier, competitionID uuid.UUID, list []Adjustment) error {
	if !slices.ContainsFunc(list, func(a Adjustment) bool { return a.Kind == AdjustmentHint }) {
		return nil
	}
	rows, err := q.Query(ctx, `
		SELECT o.adjustment_id, h.item_id FROM competition_adjustments a
		JOIN competition_hint_openings o ON o.entrant_id = a.entrant_id AND o.adjustment_id = a.id
		JOIN competition_item_hints h ON h.id = o.hint_id
		WHERE a.competition_id = $1 AND a.kind = $2`, competitionID, AdjustmentHint)
	if err != nil {
		return err
	}
	items := map[uuid.UUID]uuid.UUID{}
	var id, item uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&id, &item}, func() error {
		items[id] = item
		return nil
	}); err != nil {
		return err
	}
	for i := range list {
		if item, ok := items[list[i].ID]; ok {
			list[i].hintOf = &item
		}
	}
	return nil
}
