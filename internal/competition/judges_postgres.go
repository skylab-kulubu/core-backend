package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// PostgresJudging is the JudgeStore.
type PostgresJudging struct{ pool *pgxpool.Pool }

func NewPostgresJudging(pool *pgxpool.Pool) *PostgresJudging { return &PostgresJudging{pool: pool} }

func (s *PostgresJudging) Judges(ctx context.Context, competitionID uuid.UUID) ([]Judge, error) {
	return queryJudges(ctx, s.pool, competitionID)
}

func queryJudges(ctx context.Context, q querier, competitionID uuid.UUID) ([]Judge, error) {
	rows, err := q.Query(ctx, `
		SELECT j.id, j.user_id, COALESCE(u.account_state, ''), COALESCE(u.first_name, ''), COALESCE(u.last_name, ''),
			j.stage_ids, j.assigned_at, g.id, COALESCE(g.account_state, ''), COALESCE(g.first_name, ''), COALESCE(g.last_name, ''), j.revoked_at, j.scores_excluded_at
		FROM competition_judges j
		LEFT JOIN users u ON u.id = j.user_id
		LEFT JOIN users g ON g.id = j.assigned_by
		WHERE j.competition_id = $1 AND (j.revoked_at IS NULL
			OR EXISTS (SELECT 1 FROM competition_judge_scores s WHERE s.judge_id = j.id AND s.revoked_at IS NULL))
		ORDER BY j.revoked_at IS NOT NULL, j.assigned_at, j.id`, competitionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Judge{}
	for rows.Next() {
		var j Judge
		var person, assigner user.User
		if err := rows.Scan(&j.ID, &j.UserID, &person.AccountState, &person.FirstName, &person.LastName, &j.StageIDs, &j.AssignedAt,
			&j.AssignedBy, &assigner.AccountState, &assigner.FirstName, &assigner.LastName, &j.RevokedAt, &j.ScoresExcludedAt); err != nil {
			return nil, err
		}
		j.name(person, assigner)
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *PostgresJudging) AssignJudge(ctx context.Context, competitionID uuid.UUID, in JudgeInput, by audit.Actor) (id uuid.UUID, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockToWrite(ctx, tx, competitionID, scoreStatuses, nil); err != nil {
			return err
		}
		active, err := activeAccount(ctx, tx, in.UserID)
		if err != nil {
			return err
		}
		if !active {
			return ErrJudgeNoAccount
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO competition_judges AS j (id, competition_id, user_id, stage_ids, assigned_by, assigned_at)
			VALUES ($1, $2, $3, $4, (SELECT id FROM users WHERE id = $5), clock_timestamp())
			ON CONFLICT (competition_id, user_id) DO UPDATE SET stage_ids = excluded.stage_ids, assigned_by = excluded.assigned_by,
				assigned_at = excluded.assigned_at, revoked_by = NULL, revoked_at = NULL
			WHERE j.revoked_at IS NOT NULL
			RETURNING j.id`, uuid.New(), competitionID, in.UserID, in.StageIDs, by.ID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJudgeAssigned
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.JudgeAssigned, by, audit.Data{JudgeID: &id})
	})
	return id, writeErr(err)
}

func (s *PostgresJudging) RevokeJudge(ctx context.Context, competitionID, judgeID uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A publication of the result holds the row, and counts the judges.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`, competitionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE competition_judges
			SET revoked_at = clock_timestamp(), revoked_by = (SELECT id FROM users WHERE id = $3)
			WHERE id = $2 AND competition_id = $1 AND revoked_at IS NULL`, competitionID, judgeID, by.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrJudgeNotFound
		}
		return audit.Record(ctx, tx, competitionID, audit.JudgeRevoked, by, audit.Data{JudgeID: &judgeID})
	}))
}

func (s *PostgresJudging) ExcludeScores(ctx context.Context, competitionID, judgeID uuid.UUID, excluded bool, reason string, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// A publication of the result holds the row, and counts the judges.
		if err := lockToWrite(ctx, tx, competitionID, scoreStatuses, nil); err != nil {
			return err
		}
		if by.ID != nil {
			if err := refuseCompetitor(ctx, tx, competitionID, *by.ID); err != nil {
				return err
			}
		}
		var published, assigned, already bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM competition_results r WHERE r.competition_id = j.competition_id), j.revoked_at IS NULL, j.scores_excluded_at IS NOT NULL
			FROM competition_judges j WHERE j.id = $2 AND j.competition_id = $1 FOR NO KEY UPDATE`, competitionID, judgeID).Scan(&published, &assigned, &already)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrJudgeNotFound
		case err != nil:
			return err
		case published:
			return ErrResultPublished
		case excluded == already:
			return nil
		case excluded && assigned:
			return ErrJudgeStillAssigned
		}
		kind := audit.JudgeScoresRestored
		if excluded {
			kind = audit.JudgeScoresExcluded
		}
		if _, err := tx.Exec(ctx, `
			UPDATE competition_judges SET scores_excluded_at = CASE WHEN $2 THEN clock_timestamp() END,
				scores_excluded_by = CASE WHEN $2 THEN (SELECT id FROM users WHERE id = $3) END
			WHERE id = $1`, judgeID, excluded, by.ID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, kind, by, audit.Data{JudgeID: &judgeID, Reason: reason})
	}))
}
