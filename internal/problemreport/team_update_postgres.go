package problemreport

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

var _ teamUpdateStore = (*PostgresStore)(nil)

// teamUpdate shares the subject locks of deletion requests. Lock the two
// accounts first and the report second, matching the exact authorization
// inputs the service read before it checked the current Team directory.
func (s *PostgresStore) teamUpdate(ctx context.Context, u teamUpdate) (TeamDetail, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := subjectlock.LockMany(ctx, tx, u.actor, u.ref.reporter); err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	var active bool
	if err := tx.QueryRow(ctx, "SELECT "+activeReporter, u.actor).Scan(&active); err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	if !active {
		return TeamDetail{}, ErrForbidden
	}
	r, err := scanReport(tx.QueryRow(ctx, `SELECT `+reportCols+` FROM problem_reports r
        WHERE r.id=$1 AND r.app=$2 AND r.team_group_id=$3 AND r.reporter_id=$4 AND `+visibleReport+`
        FOR UPDATE OF r`, u.id, u.ref.app, u.ref.team, u.ref.reporter))
	if errors.Is(err, pgx.ErrNoRows) {
		return TeamDetail{}, ErrNotFound
	}
	if err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	change, err := u.changes(r)
	if err != nil {
		return TeamDetail{}, err
	}
	if change.status != "" {
		r.Status = change.status
	}

	// PostgreSQL stores microseconds. Even two edits in the same tick or a
	// clock step backwards must have strictly ordered revisions.
	const advance = `updated_at=GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')`
	if a := change.answer; a != nil {
		err = tx.QueryRow(ctx, `UPDATE problem_reports SET status=$2, answer=$3, answered_by=$4, `+advance+`
            WHERE id=$1 RETURNING updated_at`, r.ID, r.Status, a.text, a.by).Scan(&r.UpdatedAt)
		if subjectlock.IsInactiveAccountReference(err) {
			return TeamDetail{}, ErrForbidden
		}
		if err != nil {
			return TeamDetail{}, ErrUnavailable
		}
		r.Answer = &a.text
		if _, err := tx.Exec(ctx, `INSERT INTO problem_report_answer_notices(id,report_id,revision_at,answer)
            VALUES ($1,$2,$3,$4)`, a.noticeID, r.ID, r.UpdatedAt, a.text); err != nil {
			return TeamDetail{}, ErrUnavailable
		}
		if added, err := mailoutbox.Enqueue(ctx, tx, mailoutbox.KindProblemAnswered, a.noticeID); err != nil || !added {
			return TeamDetail{}, ErrUnavailable
		}
	} else if change.status != "" {
		// A status change must not reattach a previous responder whose
		// account may now be pending deletion.
		if err := tx.QueryRow(ctx, `UPDATE problem_reports SET status=$2, `+advance+`
            WHERE id=$1 RETURNING updated_at`, r.ID, r.Status).Scan(&r.UpdatedAt); err != nil {
			return TeamDetail{}, ErrUnavailable
		}
	}
	d := TeamDetail{Report: r}
	if u.actor != u.ref.reporter {
		person := &Reporter{ID: u.ref.reporter}
		if err := tx.QueryRow(ctx, `SELECT btrim(concat_ws(' ',first_name,last_name)) FROM users WHERE id=$1`, person.ID).Scan(&person.DisplayName); err != nil {
			return TeamDetail{}, ErrUnavailable
		}
		d.Reporter = person
	}
	if err := tx.Commit(ctx); err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	return d, nil
}
