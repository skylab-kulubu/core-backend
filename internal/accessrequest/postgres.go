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

// PostgresStore keeps the requests in access_requests and their mails in
// access_request_mails.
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

// Create opens r within its requester's limits and queues the mail to its
// approvers. Their subject lock holds one
// creation of a person at a time.
func (s *PostgresStore) Create(ctx context.Context, r Request) error {
	now := r.CreatedAt
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := subjectlock.Lock(ctx, tx, r.RequesterID); err != nil {
			return err
		}
		// One past its last day that the job has not ended yet holds no place.
		if _, err := expire(ctx, tx, now, &r.RequesterID, true); err != nil {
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
		if _, err := tx.Exec(ctx, `INSERT INTO access_requests (id, requester_id, group_id, group_path, justification, status, created_at, expires_at)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), 'pending', $6, $7)`,
			r.ID, r.RequesterID, r.GroupID, r.GroupPath, r.Justification, now, r.ExpiresAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO access_request_mails (id, request_id, notice, occurred_at, next_attempt_at)
			VALUES (gen_random_uuid(), $1, 'new', $2, $2)`, r.ID, now)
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
// who denied it, nil for any other ending. A denial queues its mail.
func (s *PostgresStore) End(ctx context.Context, id uuid.UUID, status Status, by *uuid.UUID, now time.Time) (bool, error) {
	var ended bool
	err := s.pool.QueryRow(ctx, `WITH ended AS (
			UPDATE access_requests SET status = $2, finished_at = $3, decided_by = $4, justification = NULL
			WHERE id = $1 AND status = 'pending' AND expires_at >= $3
			RETURNING id, requester_id, status
		), told AS (
			INSERT INTO access_request_mails (id, request_id, recipient_id, notice, occurred_at, next_attempt_at)
			SELECT gen_random_uuid(), id, requester_id, 'denied', $3, $3 FROM ended WHERE status = 'denied'
		)
		SELECT EXISTS (SELECT 1 FROM ended)`, id, status, now, by).Scan(&ended)
	if subjectlock.IsInactiveAccountReference(err) {
		return false, identity.ErrForbidden
	}
	return ended, err
}

// Expire ends the requests whose last day has passed, and with tell queues
// the mail to each person.
func (s *PostgresStore) Expire(ctx context.Context, now time.Time, tell bool) (int, error) {
	return expire(ctx, s.pool, now, nil, tell)
}

// expire ends person's requests past their last day, everyone's when nil.
func expire(ctx context.Context, db interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, now time.Time, person *uuid.UUID, tell bool) (n int, err error) {
	err = db.QueryRow(ctx, `WITH ended AS (
			UPDATE access_requests SET status = 'expired', finished_at = $1, justification = NULL
			WHERE status = 'pending' AND expires_at < $1 AND ($2::uuid IS NULL OR requester_id = $2)
			RETURNING id, requester_id
		), told AS (
			INSERT INTO access_request_mails (id, request_id, recipient_id, notice, occurred_at, next_attempt_at)
			SELECT gen_random_uuid(), id, requester_id, 'expired', $1, $1 FROM ended WHERE $3
		)
		SELECT count(*) FROM ended`, now, person, tell).Scan(&n)
	return n, err
}

// Remind queues the reminder to the approvers of the requests that have
// waited since before, once each.
func (s *PostgresStore) Remind(ctx context.Context, now, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `WITH due AS (
			UPDATE access_requests SET reminded_at = $1
			WHERE status = 'pending' AND reminded_at IS NULL AND created_at <= $2 AND expires_at >= $1
			RETURNING id
		)
		INSERT INTO access_request_mails (id, request_id, notice, occurred_at, next_attempt_at)
		SELECT gen_random_uuid(), id, 'reminder', $1, $1 FROM due`, now, before)
	return int(tag.RowsAffected()), err
}

// ClaimMail leases the mail that is due first; nil when none is.
func (s *PostgresStore) ClaimMail(ctx context.Context, now time.Time, lease time.Duration) (*Mail, error) {
	var m Mail
	err := s.pool.QueryRow(ctx, `UPDATE access_request_mails SET next_attempt_at = $2, claimed_at = $1
		WHERE id = (
			SELECT id FROM access_request_mails WHERE next_attempt_at <= $1
			ORDER BY next_attempt_at, occurred_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id, request_id, recipient_id, notice, attempts, claimed_at`, now, now.Add(lease)).
		Scan(&m.ID, &m.RequestID, &m.RecipientID, &m.Notice, &m.Attempts, &m.ClaimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// CompleteMail deletes m, and puts a row for each of recipients in its place.
func (s *PostgresStore) CompleteMail(ctx context.Context, m Mail, recipients []uuid.UUID, now time.Time) error {
	_, err := s.pool.Exec(ctx, `WITH done AS (
			DELETE FROM access_request_mails WHERE id = $1 AND claimed_at = $2 RETURNING request_id, notice, occurred_at
		)
		INSERT INTO access_request_mails (id, request_id, recipient_id, notice, occurred_at, next_attempt_at)
		SELECT gen_random_uuid(), request_id, recipient, notice, occurred_at, $4 FROM done, unnest($3::uuid[]) recipient`,
		m.ID, m.ClaimedAt, recipients, now)
	return err
}

// RetryMail gives m back until at.
func (s *PostgresStore) RetryMail(ctx context.Context, m Mail, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE access_request_mails SET attempts = attempts + 1, next_attempt_at = $3, claimed_at = NULL
		WHERE id = $1 AND claimed_at = $2`, m.ID, m.ClaimedAt, at)
	return err
}

// DropMailsBefore gives up on the mails queued before.
func (s *PostgresStore) DropMailsBefore(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM access_request_mails WHERE occurred_at < $1`, before)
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
