package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

func (s *PostgresSubmissions) List(ctx context.Context, competitionID, stageID, reader uuid.UUID, entrantID *uuid.UUID) ([]StageSubmission, error) {
	if err := refuseCompetitor(ctx, s.pool, competitionID, reader); err != nil {
		return nil, err
	}
	var found bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM competition_stages WHERE id = $1 AND competition_id = $2)`, stageID, competitionID).Scan(&found); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrStageNotFound
	}
	if entrantID != nil {
		return querySubmissions(ctx, s.pool, stageID, *entrantID, 0)
	}
	return selectSubmissions(ctx, s.pool, `v.stage_id = $1 AND v.version = (
			SELECT max(l.version) FROM competition_submission_versions l WHERE l.stage_id = v.stage_id AND l.entrant_id = v.entrant_id)
		ORDER BY v.submitted_at DESC, v.id`, stageID)
}

func (s *PostgresSubmissions) Get(ctx context.Context, competitionID, stageID, submissionID, reader uuid.UUID) (StageSubmission, error) {
	if err := refuseCompetitor(ctx, s.pool, competitionID, reader); err != nil {
		return StageSubmission{}, err
	}
	if _, err := queryStage(ctx, s.pool, competitionID, stageID); err != nil {
		return StageSubmission{}, err
	}
	found, err := selectSubmissions(ctx, s.pool, `v.id = $1 AND v.stage_id = $2`, submissionID, stageID)
	if err != nil {
		return StageSubmission{}, err
	}
	if len(found) == 0 {
		return StageSubmission{}, ErrSubmissionNotFound
	}
	return found[0], nil
}

// RemoveContent holds the Competition's row as SetStatus does, whatever became
// of the Competition or the Stage. Who handed the version in and who decided on
// it go too, as in the retention sweep, which passes over one already emptied,
// and what the judges wrote about it, not what they gave it.
func (s *PostgresSubmissions) RemoveContent(ctx context.Context, competitionID, stageID, submissionID uuid.UUID, by audit.Actor) error {
	return writeErr(pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := lockCompetition(ctx, tx, competitionID); err != nil {
			return err
		}
		if by.ID != nil {
			if err := refuseCompetitor(ctx, tx, competitionID, *by.ID); err != nil {
				return err
			}
		}
		var entrant uuid.UUID
		var version int
		var gone bool
		err := tx.QueryRow(ctx, `SELECT entrant_id, version, content_removed_at IS NOT NULL FROM competition_submission_versions
			WHERE id = $1 AND stage_id = $2 AND competition_id = $3 FOR NO KEY UPDATE`, submissionID, stageID, competitionID).Scan(&entrant, &version, &gone)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSubmissionNotFound
		}
		if err != nil || gone {
			return err
		}
		for _, sql := range []string{
			`DELETE FROM competition_submission_files WHERE version_id = $1`,
			`UPDATE competition_submission_versions SET links = '{}', status_reason = '', submitted_by = NULL, status_by = NULL, content_removed_at = now()
				WHERE id = $1`,
			`UPDATE competition_judge_scores SET comment = '' WHERE version_id = $1 AND revoked_at IS NULL AND comment <> ''`,
		} {
			if _, err := tx.Exec(ctx, sql, submissionID); err != nil {
				return err
			}
		}
		return audit.Record(ctx, tx, competitionID, audit.SubmissionRemoved, by, audit.Data{StageID: &stageID, EntrantID: &entrant, Version: version})
	}))
}

// SetStatus writes under the Competition's row, which a submission holds
// shared: no newer version comes while this one is decided on.
func (s *PostgresSubmissions) SetStatus(ctx context.Context, competitionID, stageID, submissionID uuid.UUID, in SubmissionStatusInput, by audit.Actor) (out StageSubmission, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockSubmissions(ctx, tx, competitionID, by); err != nil {
			return err
		}
		if _, err := queryStage(ctx, tx, competitionID, stageID); err != nil {
			return err
		}
		var entrant uuid.UUID
		err := tx.QueryRow(ctx, `SELECT entrant_id FROM competition_submission_versions WHERE id = $1 AND stage_id = $2`, submissionID, stageID).Scan(&entrant)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSubmissionNotFound
		}
		if err != nil {
			return err
		}
		last, err := querySubmissions(ctx, tx, stageID, entrant, 1)
		if err != nil {
			return err
		}
		out = last[0]
		// An emptied one only comes back from disqualified, without a reason
		// or who: otherwise its Entrant could never hand in again.
		back := out.Status == SubmissionDisqualified && in.Status == SubmissionPending
		if out.ID != submissionID || out.ContentRemoved && !back {
			return changedTo(&out)
		}
		// Again, its answer lost.
		if out.Status == in.Status && out.StatusReason == in.Reason {
			return nil
		}
		if in.BasedOnStatus != "" && in.BasedOnStatus != out.Status {
			return changedTo(&out)
		}
		from := out.Status
		// The retention sweep may have emptied it since.
		err = tx.QueryRow(ctx, `
			UPDATE competition_submission_versions SET status = $2, status_at = clock_timestamp(),
				status_reason = CASE WHEN content_removed_at IS NULL THEN $3 ELSE '' END,
				status_by = CASE WHEN content_removed_at IS NULL THEN $4::uuid END
			WHERE id = $1 AND (content_removed_at IS NULL OR $5)
			RETURNING status, status_reason, status_at`, submissionID, in.Status, in.Reason, by.ID, back).Scan(&out.Status, &out.StatusReason, &out.StatusAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return changedTo(&out)
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, competitionID, audit.SubmissionStatus, by,
			audit.Data{StageID: &stageID, EntrantID: &entrant, Version: out.Version, From: from, To: in.Status})
	})
	if err != nil {
		return StageSubmission{}, writeErr(err)
	}
	return out, nil
}

// placeFor is ownPlace for an organizer who sends for entrant:
// ErrUnknownEntrant when it is not an active one of the Stage's or nobody is
// left behind it (holderGone), for no erasure would take out what lands after
// it; ErrCompetesHere when the organizer is one too.
func placeFor(entrant uuid.UUID) func(context.Context, querier, uuid.UUID, uuid.UUID, uuid.UUID) (uuid.UUID, Status, error) {
	return func(ctx context.Context, q querier, competitionID, stageID, person uuid.UUID) (uuid.UUID, Status, error) {
		if err := refuseCompetitor(ctx, q, competitionID, person); err != nil {
			return uuid.Nil, "", err
		}
		stage, err := queryStage(ctx, q, competitionID, stageID)
		if err != nil {
			return uuid.Nil, "", err
		}
		var status Status
		err = q.QueryRow(ctx, `SELECT c.status FROM competition_entrants e
			JOIN competitions c ON c.id = e.competition_id AND c.archived_at IS NULL
			WHERE e.id = $1 AND e.competition_id = $2 AND e.status = 'active'
				AND EXISTS (SELECT 1 FROM competition_entrant_members m JOIN tickets t ON t.id = m.ticket_id
					WHERE m.entrant_id = e.id AND NOT (`+holderGoneSQL+`))`, entrant, competitionID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !stage.has(entrant) {
			return uuid.Nil, "", ErrUnknownEntrant
		}
		return entrant, status, err
	}
}
