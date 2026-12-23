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

// claimTries is how often ClaimMail looks again when another worker was
// faster.
const claimTries = 5

// ClaimMail leases the mail that is due first; nil when none is. Approvers
// are found before any mail goes, so that a mail has all its rows. One to an
// approver has every row that is due for them, and leases their turn.
func (s *PostgresStore) ClaimMail(ctx context.Context, now time.Time, lease time.Duration) (*Mail, error) {
	for range claimTries {
		var id uuid.UUID
		var approver *uuid.UUID
		err := s.pool.QueryRow(ctx, `SELECT id, CASE WHEN notice IN ('new', 'reminder') THEN recipient_id END
			FROM access_request_mails m
			WHERE next_attempt_at <= $1 AND NOT (notice IN ('new', 'reminder') AND EXISTS (
				SELECT 1 FROM access_request_approvers a
				WHERE a.recipient_id = m.recipient_id AND GREATEST(a.quiet_until, a.claimed_until) > $1))
			ORDER BY (recipient_id IS NOT NULL), next_attempt_at, occurred_at, id LIMIT 1`, now).Scan(&id, &approver)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		m := &Mail{}
		if approver == nil {
			err = m.scan(s.pool.Query(ctx, `UPDATE access_request_mails SET next_attempt_at = $3, claimed_at = $2
				WHERE id = $1 AND next_attempt_at <= $2
				RETURNING `+mailColumns, id, now, now.Add(lease)))
		} else {
			err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return claimDigest(ctx, tx, m, *approver, now, now.Add(lease)) })
		}
		if err == nil {
			return m, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return nil, nil
}

// claimDigest takes approver's turn, then the rows due for them;
// pgx.ErrNoRows when another worker has either. A try that was cut off (its
// rows are claimed still) or failed keeps its rows and so its key.
func claimDigest(ctx context.Context, tx pgx.Tx, m *Mail, approver uuid.UUID, now, until time.Time) error {
	var turn time.Time
	if err := tx.QueryRow(ctx, `INSERT INTO access_request_approvers (recipient_id, quiet_until, claimed_until) VALUES ($1, '-infinity', $3)
		ON CONFLICT (recipient_id) DO UPDATE SET claimed_until = EXCLUDED.claimed_until
		WHERE GREATEST(access_request_approvers.quiet_until, access_request_approvers.claimed_until) <= $2
		RETURNING claimed_until`, approver, now, until).Scan(&turn); err != nil {
		return err
	}
	const due = `recipient_id = $1 AND notice IN ('new', 'reminder') AND next_attempt_at <= $2`
	err := m.scan(tx.Query(ctx, `UPDATE access_request_mails SET next_attempt_at = $3, claimed_at = $2
		WHERE `+due+` AND (claimed_at IS NOT NULL, attempts) = (
			SELECT claimed_at IS NOT NULL, attempts FROM access_request_mails WHERE `+due+` ORDER BY 1 DESC, 2 DESC LIMIT 1)
		RETURNING `+mailColumns, approver, now, until))
	m.turn = &turn
	return err
}

const mailColumns = `id, request_id, recipient_id, notice, attempts, claimed_at`

// scan reads the rows of one mail; pgx.ErrNoRows when there is none.
func (m *Mail) scan(rows pgx.Rows, err error) error {
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row MailRow
		if err := rows.Scan(&row.ID, &row.RequestID, &m.RecipientID, &row.Notice, &m.Attempts, &m.ClaimedAt); err != nil {
			return err
		}
		m.Rows = append(m.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(m.Rows) == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (m Mail) ids() []uuid.UUID {
	out := make([]uuid.UUID, 0, len(m.Rows))
	for _, row := range m.Rows {
		out = append(out, row.ID)
	}
	return out
}

// giveTurn ends m's hold of its approver's turn, before anything is written
// to its rows; false when the lease ran out and another worker has it.
func (m Mail) giveTurn(ctx context.Context, tx pgx.Tx, quiet, claimed time.Time) (bool, error) {
	if m.turn == nil {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE access_request_approvers SET quiet_until = GREATEST(quiet_until, $3), claimed_until = $4
		WHERE recipient_id = $1 AND claimed_until = $2`, m.RecipientID, m.turn, quiet, claimed)
	return tag.RowsAffected() == 1, err
}

// CompleteMail deletes m and writes what out has: a row for each approver
// found, but for those found before and those who have one; the moved rows
// without a recipient, one for a notice of a request but for one a worker has
// already; and no other row about a request the approver was told of. An
// approver who was written to is left alone until quiet.
func (s *PostgresStore) CompleteMail(ctx context.Context, m Mail, out outcome, now, quiet time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if held, err := m.giveTurn(ctx, tx, quiet, now); err != nil || !held {
			return err
		}
		if len(out.moved) > 0 {
			// Two approvers' mails about one request may move at the same time.
			if _, err := tx.Exec(ctx, `SELECT FROM access_request_mails
				WHERE request_id IN (SELECT request_id FROM access_request_mails WHERE id = ANY($1)) ORDER BY id FOR UPDATE`, out.moved); err != nil {
				return err
			}
			// One who may not decide any more has not been told, so no mail about
			// the same request takes them for one who has: they may lead again
			// by the time it goes.
			if _, err := tx.Exec(ctx, `UPDATE access_request_mails SET found = array_remove(found, $2)
				WHERE NOT $3 AND request_id IN (SELECT request_id FROM access_request_mails WHERE id = ANY($1)) AND $2 = ANY (found)`,
				out.moved, m.RecipientID, out.unreachable); err != nil {
				return err
			}
			// The 72 hours go on from when it could go to them, which is not after
			// now: a mail sent in this very step has set quiet_until ahead.
			if _, err := tx.Exec(ctx, `UPDATE access_request_mails SET recipient_id = NULL, next_attempt_at = $3, attempts = 0, claimed_at = NULL,
					occurred_at = GREATEST(occurred_at, LEAST((SELECT quiet_until FROM access_request_approvers WHERE recipient_id = $4), $5))
				WHERE id = ANY($1) AND claimed_at = $2`, out.moved, m.ClaimedAt, now.Add(out.wait), m.RecipientID, now); err != nil {
				return err
			}
			// One waiting row at most looks for the approvers of a notice: it takes
			// over what this one knows. Not one a worker has, which may have read
			// the approvers before they changed.
			if _, err := tx.Exec(ctx, `WITH doubled AS (
					DELETE FROM access_request_mails m USING access_request_mails k
					WHERE m.id = ANY($1) AND m.recipient_id IS NULL AND k.id <> ALL($1)
						AND k.request_id = m.request_id AND k.notice = m.notice AND k.recipient_id IS NULL AND k.claimed_at IS NULL
					RETURNING k.id, m.occurred_at, m.found
				)
				UPDATE access_request_mails k SET found = k.found || d.found, occurred_at = LEAST(k.occurred_at, d.occurred_at)
				FROM doubled d WHERE k.id = d.id`, out.moved); err != nil {
				return err
			}
		}
		if len(out.told) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM access_request_mails WHERE recipient_id = $1 AND request_id = ANY($2) AND notice IN ('new', 'reminder')`,
				m.RecipientID, out.told); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `WITH done AS (
				DELETE FROM access_request_mails WHERE id = ANY($1) AND claimed_at = $2 RETURNING request_id, notice, occurred_at, found
			)
			INSERT INTO access_request_mails (id, request_id, recipient_id, notice, occurred_at, next_attempt_at, found)
			SELECT gen_random_uuid(), request_id, approver, notice, occurred_at, $4, found || $3::uuid[]
			FROM done, unnest($3::uuid[]) approver WHERE approver <> ALL (found) AND NOT EXISTS (
				SELECT 1 FROM access_request_mails m WHERE m.request_id = done.request_id AND m.notice = done.notice AND m.recipient_id = approver)`,
			m.ids(), m.ClaimedAt, out.approvers, now)
		return err
	})
}

// RetryMail gives m back until at.
func (s *PostgresStore) RetryMail(ctx context.Context, m Mail, at time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if held, err := m.giveTurn(ctx, tx, time.Time{}, at); err != nil || !held {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE access_request_mails SET attempts = attempts + 1, next_attempt_at = $3, claimed_at = NULL
			WHERE id = ANY($1) AND claimed_at = $2`, m.ids(), m.ClaimedAt, at)
		return err
	})
}

// DropMailsBefore gives up on the mails that could have gone before, and
// forgets the approvers' turns that are over at now. A turn stays while a
// mail waits for it: it has when the mail could go.
func (s *PostgresStore) DropMailsBefore(ctx context.Context, before, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM access_request_mails m WHERE occurred_at < $1 AND NOT (notice IN ('new', 'reminder') AND EXISTS (
			SELECT 1 FROM access_request_approvers a WHERE a.recipient_id = m.recipient_id AND a.quiet_until >= $1))`, before)
	if err != nil {
		return 0, err
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM access_request_approvers a WHERE GREATEST(quiet_until, claimed_until) <= $1
		AND NOT EXISTS (SELECT 1 FROM access_request_mails m WHERE m.recipient_id = a.recipient_id)`, now)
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
