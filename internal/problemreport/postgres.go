package problemreport

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

const reportCols = `id, app, kind, description, app_version, platform, os_version, device, locale, screen,
 status, answer, created_at, updated_at`

func scanReport(row pgx.Row) (Report, error) {
	var r Report
	c := &r.Context
	err := row.Scan(&r.ID, &r.App, &r.Kind, &r.Description, &c.AppVersion, &c.Platform, &c.OSVersion, &c.Device, &c.Locale, &c.Screen,
		&r.Status, &r.Answer, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// Check again inside the transaction so even a replay cannot return a
// private answer after the account has requested deletion.
const activeReporter = `EXISTS (SELECT 1 FROM users WHERE id=$1 AND account_state='active')
 AND NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id=$1)`

func (s *PostgresStore) Mine(ctx context.Context, reporter uuid.UUID) ([]Report, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+reportCols+` FROM problem_reports
 WHERE reporter_id=$1 AND `+activeReporter+` ORDER BY created_at DESC, id DESC`, reporter)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	reports := make([]Report, 0)
	for rows.Next() {
		r, err := scanReport(rows)
		if err != nil {
			return nil, ErrUnavailable
		}
		reports = append(reports, r)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return reports, nil
}

const dailyLimit = 5

// Create serializes each person's retries, rolling quota and insertion
// with account deletion. Storage errors can contain a failed row, so never
// pass them on to the caller.
func (s *PostgresStore) Create(ctx context.Context, reporter, team uuid.UUID, in Input, keyHash []byte) (Report, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Report{}, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if err := subjectlock.Lock(ctx, tx, reporter); err != nil {
		return Report{}, ErrUnavailable
	}
	var active bool
	if err := tx.QueryRow(ctx, "SELECT "+activeReporter, reporter).Scan(&active); err != nil {
		return Report{}, ErrUnavailable
	}
	if !active {
		return Report{}, ErrForbidden
	}
	if len(keyHash) > 0 {
		r, err := scanReport(tx.QueryRow(ctx, `SELECT `+reportCols+` FROM problem_reports WHERE reporter_id=$1 AND request_hash=$2`, reporter, keyHash))
		if err == nil {
			if r.App != in.App || r.Kind != in.Kind || r.Description != in.Description || r.Context != in.Context {
				return Report{}, ErrIdempotencyConflict
			}
			return r, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Report{}, ErrUnavailable
		}
	}
	// statement_timestamp starts after the subject lock was granted. A request
	// waiting across the oldest entry's expiry should get the freed slot.
	var count int
	var retrySeconds int64
	if err := tx.QueryRow(ctx, `SELECT count(*),
  COALESCE(ceil(extract(epoch FROM min(created_at) + interval '24 hours' - statement_timestamp())), 0)::bigint
  FROM problem_reports WHERE reporter_id=$1 AND created_at > statement_timestamp() - interval '24 hours'`, reporter).Scan(&count, &retrySeconds); err != nil {
		return Report{}, ErrUnavailable
	}
	if count >= dailyLimit {
		return Report{}, &RateLimitError{RetryAfter: time.Duration(retrySeconds) * time.Second}
	}
	c := in.Context
	r, err := scanReport(tx.QueryRow(ctx, `INSERT INTO problem_reports
 (id, reporter_id, team_group_id, app, kind, description, app_version, platform, os_version, device, locale, screen, request_hash)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING `+reportCols,
		uuid.New(), reporter, team, in.App, in.Kind, in.Description, c.AppVersion, c.Platform, c.OSVersion, c.Device, c.Locale, c.Screen, keyHash))
	if subjectlock.IsInactiveAccountReference(err) {
		return Report{}, ErrForbidden
	}
	if err != nil || tx.Commit(ctx) != nil {
		return Report{}, ErrUnavailable
	}
	return r, nil
}
