package competition

import (
	"context"
	"errors"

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

// lockForAdjustment holds the Competition's row for an adjustment within tx
// and checks its status again: a cancellation waits for the adjustment or
// is seen by it, and two tiebreaks of the same tie are written one after
// the other.
func lockForAdjustment(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID) error {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM competitions WHERE id = $1 AND archived_at IS NULL FOR NO KEY UPDATE`,
		competitionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !allowed(Status(status), scoreStatuses) {
		return ErrStatus
	}
	return nil
}

func (s *PostgresStore) AddAdjustment(ctx context.Context, stage Stage, a Adjustment) (Adjustment, error) {
	var out Adjustment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockForAdjustment(ctx, tx, a.CompetitionID); err != nil {
			return err
		}
		var value int64
		if a.Kind == AdjustmentTiebreak {
			l := stageLedger{}
			var err error
			if l.entrants, err = queryEntrants(ctx, tx, a.CompetitionID); err != nil {
				return err
			}
			if l.entries, err = queryEntries(ctx, tx, a.CompetitionID); err != nil {
				return err
			}
			if l.adjustments, err = queryAdjustments(ctx, tx, a.CompetitionID); err != nil {
				return err
			}
			if a.AheadOf, err = l.tiedWith(stage, a.EntrantID); err != nil {
				return err
			}
		} else {
			value = int64(*a.Points)
		}
		var err error
		out, err = scanAdjustment(tx.QueryRow(ctx, `
			INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, ahead_of, reason, recorded_by, actor_basis)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''))
			RETURNING `+adjustmentCols,
			uuid.New(), a.CompetitionID, a.StageID, a.EntrantID, a.Kind, value, a.AheadOf, a.Reason, a.RecordedBy, a.Basis))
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
		if err := lockForAdjustment(ctx, tx, competitionID); err != nil {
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
		out, err = scanAdjustment(tx.QueryRow(ctx, `
			UPDATE competition_adjustments SET revoked_at = now(), revoked_by = $2, revoke_reason = $3,
				revoked_basis = NULLIF($4, '')
			WHERE id = $1
			RETURNING `+adjustmentCols, adjustmentID, actor, reason, basis))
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
	return out, rows.Err()
}
