package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// PostgresStore keeps the requests in access_requests.
type PostgresStore struct {
	pool *pgxpool.Pool
	// settling is this process's turn to Settle: one holds a connection
	// while decide takes others, and two could wait for each other.
	settling chan struct{}
}

// NewPostgresStore builds the store over pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, settling: make(chan struct{}, 1)}
}

const columns = `id, requester_id, group_id, group_path, COALESCE(justification, ''), status, created_at, expires_at, finished_at`

func scan(row pgx.Row) (Request, error) {
	var r Request
	err := row.Scan(&r.ID, &r.RequesterID, &r.GroupID, &r.GroupPath, &r.Justification, &r.Status, &r.CreatedAt, &r.ExpiresAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	return r, err
}

func (s *PostgresStore) list(ctx context.Context, where string, args ...any) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM access_requests WHERE `+where+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Create opens r within its requester's limits. Their subject lock holds one
// creation of a person at a time.
func (s *PostgresStore) Create(ctx context.Context, r Request) error {
	now := r.CreatedAt
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := subjectlock.Lock(ctx, tx, r.RequesterID); err != nil {
			return err
		}
		// One past its last day that the job has not ended yet holds no place.
		if _, err := expire(ctx, tx, now, &r.RequesterID); err != nil {
			return err
		}
		var same, denied bool
		var open, today int
		if err := tx.QueryRow(ctx, `SELECT
				COALESCE(bool_or(status = 'pending' AND group_id = $2), false),
				COALESCE(bool_or(status = 'denied' AND group_id = $2 AND finished_at > $3), false),
				count(*) FILTER (WHERE status = 'pending'),
				count(*) FILTER (WHERE created_at > $4)
			FROM access_requests WHERE requester_id = $1`,
			r.RequesterID, r.GroupID, now.Add(-DeniedCooldown), now.Add(-24*time.Hour)).Scan(&same, &denied, &open, &today); err != nil {
			return err
		}
		switch {
		case same:
			return errOpen
		case denied:
			return errCooldown
		case open >= OpenPerPerson:
			return errLimit
		case today >= PerDay:
			return errRate
		}
		_, err := tx.Exec(ctx, `INSERT INTO access_requests (id, requester_id, group_id, group_path, justification, status, created_at, expires_at)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), 'pending', $6, $7)`,
			r.ID, r.RequesterID, r.GroupID, r.GroupPath, r.Justification, now, r.ExpiresAt)
		return err
	})
	if subjectlock.IsInactiveAccountReference(err) {
		return identity.ErrForbidden
	}
	return err
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Request, error) {
	return scan(s.pool.QueryRow(ctx, `SELECT `+columns+` FROM access_requests WHERE id = $1`, id))
}

// Waiting are the requests that wait at now, newest first.
func (s *PostgresStore) Waiting(ctx context.Context, now time.Time) ([]Request, error) {
	return s.list(ctx, `status = 'pending' AND expires_at >= $1`, now)
}

// Of are the requests of a person that wait or finished since.
func (s *PostgresStore) Of(ctx context.Context, person uuid.UUID, since time.Time) ([]Request, error) {
	return s.list(ctx, `requester_id = $1 AND (status = 'pending' OR finished_at > $2)`, person, since)
}

// End ends a waiting request; false when it does not wait any more. by is
// who denied it, nil for any other ending.
func (s *PostgresStore) End(ctx context.Context, id uuid.UUID, status Status, by *uuid.UUID, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE access_requests SET status = $2, finished_at = $3, decided_by = $4, justification = NULL
		WHERE id = $1 AND status = 'pending' AND expires_at >= $3`, id, status, now, by)
	if subjectlock.IsInactiveAccountReference(err) {
		return false, identity.ErrForbidden
	}
	return tag.RowsAffected() == 1, err
}

// Expire ends the requests whose last day has passed.
func (s *PostgresStore) Expire(ctx context.Context, now time.Time) (int, error) {
	return expire(ctx, s.pool, now, nil)
}

// expire ends person's requests past their last day, everyone's when nil.
func expire(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, now time.Time, person *uuid.UUID) (int, error) {
	tag, err := db.Exec(ctx, `UPDATE access_requests SET status = 'expired', finished_at = $1, justification = NULL
		WHERE status = 'pending' AND expires_at < $1 AND ($2::uuid IS NULL OR requester_id = $2)`, now, person)
	return int(tag.RowsAffected()), err
}

// Settle holds the request while decide looks at it as it is now, and writes
// the ending decide answers, none when it is empty; by is who approved.
// Whatever else would end it meanwhile waits. ErrUnavailable: it could not
// be held, or its ending not written.
func (s *PostgresStore) Settle(ctx context.Context, id, by uuid.UUID, now time.Time, decide func(ctx context.Context, r Request) (Status, error)) error {
	select {
	case s.settling <- struct{}{}:
		defer func() { <-s.settling }()
	case <-ctx.Done():
		return fmt.Errorf("%w: waiting for its turn", ErrUnavailable)
	}
	decided := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
			return err
		}
		r, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM access_requests WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		end, err := decide(ctx, r)
		if err != nil || end == "" {
			return err
		}
		decided = true
		_, err = tx.Exec(ctx, `UPDATE access_requests SET status = $2, finished_at = $3, justification = NULL,
				decided_by = CASE WHEN $2 = 'approved' THEN $4::uuid END
			WHERE id = $1`, id, end, now, by)
		return err
	})
	var pg *pgconn.PgError
	switch {
	case subjectlock.IsInactiveAccountReference(err):
		return identity.ErrForbidden
	case errors.As(err, &pg) && (pg.Code == lockNotAvailable || pg.Code == deadlockDetected):
		return fmt.Errorf("%w: held by another", ErrUnavailable)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: took too long", ErrUnavailable)
	case err != nil && decided:
		return fmt.Errorf("%w: the ending was not written: %s", ErrUnavailable, errorCode(err))
	}
	return err
}

// PostgreSQL's lock_timeout, and a deadlock: erasing an account holds the
// person first and their requests second.
const (
	lockNotAvailable = "55P03"
	deadlockDetected = "40P01"
)

// errorCode is what a failed read or write logs: the database's code alone,
// whose message could quote a row.
func errorCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return "database " + pg.Code
	}
	return "store unavailable"
}
