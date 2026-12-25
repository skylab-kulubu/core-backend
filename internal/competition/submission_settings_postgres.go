package competition

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// PostgresSubmissions is the SubmissionStore.
type PostgresSubmissions struct{ pool *pgxpool.Pool }

func NewPostgresSubmissions(pool *pgxpool.Pool) *PostgresSubmissions {
	return &PostgresSubmissions{pool: pool}
}

func (s *PostgresSubmissions) Settings(ctx context.Context, competitionID, stageID uuid.UUID) (*SubmissionSettings, error) {
	if _, err := queryStage(ctx, s.pool, competitionID, stageID); err != nil {
		return nil, err
	}
	return querySubmissionSettings(ctx, s.pool, stageID)
}

func querySubmissionSettings(ctx context.Context, q querier, stageID uuid.UUID) (*SubmissionSettings, error) {
	var out SubmissionSettings
	err := q.QueryRow(ctx, `SELECT opens_at, closes_at, accepts_links, accepts_files, max_files, max_file_mib, file_types, updated_at
		FROM competition_submission_settings WHERE stage_id = $1`, stageID).
		Scan(&out.OpensAt, &out.ClosesAt, &out.AcceptsLinks, &out.AcceptsFiles, &out.MaxFiles, &out.MaxFileMiB, &out.FileTypes, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &out, err
}

// SetSettings writes under the Competition's row, which a submission holds
// shared: one that is being written was taken by the old ones, and the next
// reads these.
func (s *PostgresSubmissions) SetSettings(ctx context.Context, competitionID, stageID uuid.UUID, in SubmissionSettings, basedOn *time.Time, by audit.Actor) (out SubmissionSettings, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockSubmissions(ctx, tx, competitionID, by); err != nil {
			return err
		}
		if _, err := queryStage(ctx, tx, competitionID, stageID); err != nil {
			return err
		}
		old, err := querySubmissionSettings(ctx, tx, stageID)
		if err != nil {
			return err
		}
		if (old == nil) != (basedOn == nil) || old != nil && !old.UpdatedAt.Equal(*basedOn) {
			return ErrStageChanged
		}
		changed := in.changes(old, stageID)
		if len(changed.Fields) == 0 {
			out = *old
			return nil
		}
		out = in
		if err := tx.QueryRow(ctx, `
			INSERT INTO competition_submission_settings AS s (stage_id, competition_id, opens_at, closes_at, accepts_links, accepts_files,
				max_files, max_file_mib, file_types, updated_by, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, clock_timestamp())
			ON CONFLICT (stage_id) DO UPDATE SET opens_at = $3, closes_at = $4, accepts_links = $5, accepts_files = $6,
				max_files = $7, max_file_mib = $8, file_types = $9, updated_by = $10, updated_at = clock_timestamp()
			RETURNING s.updated_at`, stageID, competitionID, in.OpensAt, in.ClosesAt, in.AcceptsLinks, in.AcceptsFiles,
			in.MaxFiles, in.MaxFileMiB, in.FileTypes, by.ID).Scan(&out.UpdatedAt); err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.Updated, by, changed)
	})
	return out, writeErr(err)
}

// lockSubmissions holds the Competition's row for an organizer's decision on
// its submissions: ErrStatus once it is cancelled, ErrCompetesHere when the
// organizer is one of its Entrants.
func lockSubmissions(ctx context.Context, tx pgx.Tx, competitionID uuid.UUID, by audit.Actor) error {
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
	if by.ID == nil {
		return nil
	}
	return refuseCompetitor(ctx, tx, competitionID, *by.ID)
}

// refuseCompetitor is ErrCompetesHere for a person who is an active Entrant of
// the Competition.
func refuseCompetitor(ctx context.Context, q querier, competitionID, person uuid.UUID) error {
	var competes bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_entrant_members m
		JOIN competition_entrants e ON e.id = m.entrant_id AND e.status = 'active'
		JOIN tickets t ON t.id = m.ticket_id AND t.status = 'active'
		WHERE m.competition_id = $1 AND t.owner_id = $2)`, competitionID, person).Scan(&competes); err != nil {
		return err
	}
	if competes {
		return ErrCompetesHere
	}
	return nil
}
