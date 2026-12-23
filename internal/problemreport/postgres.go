package problemreport

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct {
	pool *pgxpool.Pool
	// notifyTeams queues a team notice with each new report
	// (PROBLEM_REPORT_TEAM_NOTICES). Off, Create writes the report alone.
	notifyTeams atomic.Bool
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

const reportCols = `id, app, kind, description, app_version, platform, os_version, device, locale, screen,
 status, answer, created_at, updated_at`

// Keep the base projection identical for inserts and team updates.
func reportScanTargets(r *Report) []any {
	c := &r.Context
	return []any{&r.ID, &r.App, &r.Kind, &r.Description, &c.AppVersion, &c.Platform, &c.OSVersion, &c.Device, &c.Locale, &c.Screen,
		&r.Status, &r.Answer, &r.CreatedAt, &r.UpdatedAt}
}

func scanReport(row pgx.Row) (Report, error) {
	var r Report
	err := row.Scan(reportScanTargets(&r)...)
	return r, err
}

func scanReportWithImages(row pgx.Row) (Report, error) {
	var r Report
	err := row.Scan(append(reportScanTargets(&r), &r.MediaIDs)...)
	return r, err
}

// Check again inside the transaction so even a replay cannot return a
// private answer after the account has requested deletion.
const activeReporter = `EXISTS (SELECT 1 FROM users WHERE id=$1 AND account_state='active')
 AND NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id=$1)`

func (s *PostgresStore) Mine(ctx context.Context, reporter uuid.UUID) ([]Report, error) {
	// The screenshots never leave core in this list: the reporter reads
	// them per report, through fresh links.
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
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
	if !validMediaIDs(in.MediaIDs) {
		return Report{}, invalidImages()
	}
	// Uploads carry no app field. Enforce the same single-app boundary
	// as upload without restricting text reports or changing key conflicts.
	wrongImageApp := len(in.MediaIDs) > 0 && in.App != media.ProblemReportImageApp
	if len(keyHash) > 0 {
		// Compare the original ordered IDs, including images no longer
		// readable. A successful retry cannot require pending uploads.
		r, err := scanReportWithImages(tx.QueryRow(ctx, `SELECT `+reportCols+`,
 ARRAY(SELECT i.media_id FROM problem_report_images i WHERE i.report_id=r.id ORDER BY i.position)
 FROM problem_reports r WHERE reporter_id=$1 AND request_hash=$2`, reporter, keyHash))
		if err == nil {
			if r.App != in.App || r.Kind != in.Kind || r.Description != in.Description || r.Context != in.Context || !slices.Equal(r.MediaIDs, in.MediaIDs) {
				return Report{}, ErrIdempotencyConflict
			}
			if wrongImageApp {
				return Report{}, invalidImages()
			}
			return r, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Report{}, ErrUnavailable
		}
	}
	if wrongImageApp {
		return Report{}, invalidImages()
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
	if len(in.MediaIDs) > 0 {
		if err := lockPendingImages(ctx, tx, reporter, in.MediaIDs); err != nil {
			return Report{}, err
		}
	}
	c := in.Context
	r, err := scanReport(tx.QueryRow(ctx, `INSERT INTO problem_reports
 (id, reporter_id, team_group_id, app, kind, description, app_version, platform, os_version, device, locale, screen, request_hash)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING `+reportCols,
		uuid.New(), reporter, team, in.App, in.Kind, in.Description, c.AppVersion, c.Platform, c.OSVersion, c.Device, c.Locale, c.Screen, keyHash))
	if subjectlock.IsInactiveAccountReference(err) {
		return Report{}, ErrForbidden
	}
	if err != nil {
		return Report{}, ErrUnavailable
	}
	if len(in.MediaIDs) > 0 {
		if err := attachImages(ctx, tx, r.ID, in.MediaIDs); err != nil {
			return Report{}, err
		}
		r.MediaIDs = slices.Clone(in.MediaIDs)
	}
	if s.notifyTeams.Load() {
		if err := queueTeamNotice(ctx, tx, in.App, team); err != nil {
			return Report{}, ErrUnavailable
		}
	}
	if tx.Commit(ctx) != nil {
		return Report{}, ErrUnavailable
	}
	return r, nil
}
