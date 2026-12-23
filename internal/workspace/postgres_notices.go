package workspace

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

const noticeColumns = `n.id, n.team_group_id, n.body, n.pinned_until,
	COALESCE((SELECT array_agg(sc.group_id::text ORDER BY sc.group_id) FROM team_notice_scope sc WHERE sc.notice_id = n.id), '{}'),
	n.created_by, n.created_at, n.updated_at, n.archived_at`

func scanNotice(row pgx.Row) (TeamNotice, error) {
	var n TeamNotice
	err := row.Scan(&n.ID, &n.TeamGroupID, &n.Body, &n.PinnedUntil, &n.Scope, &n.createdBy, &n.CreatedAt, &n.UpdatedAt, &n.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return TeamNotice{}, ErrNotFound
	}
	n.CreatedAt, n.UpdatedAt = n.CreatedAt.UTC(), n.UpdatedAt.UTC()
	utcOf(&n.PinnedUntil, &n.ArchivedAt)
	return n, err
}

// noticeRoom keeps two requests from passing the Team's limit together: the
// count and the write are under one transaction lock.
func noticeRoom(ctx context.Context, tx pgx.Tx, team uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('team_notices:' || $1::text, 0))`, team); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_notices WHERE team_group_id = $1 AND archived_at IS NULL`, team).Scan(&n); err != nil {
		return err
	}
	if n >= MaxNotices {
		return tooMany(CodeTooManyNotices, "a Team has at most 500 notices; archive one", MaxNotices)
	}
	return nil
}

// CreateNotice writes a new notice with its scope.
func (s *PostgresStore) CreateNotice(ctx context.Context, n TeamNotice) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := noticeRoom(ctx, tx, n.TeamGroupID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_notices (id, team_group_id, body, pinned_until, created_by, created_at, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $5, $6)`, n.ID, n.TeamGroupID, n.Body, n.PinnedUntil, n.createdBy, n.CreatedAt); err != nil {
		return err
	}
	if err := writeScope(ctx, tx, "team_notice_scope", "notice_id", n.ID, n.Scope); err != nil {
		return err
	}
	if err := queueWork(ctx, tx, s.notify().Notices, mailoutbox.KindTeamNoticePosted, n.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdateNotice writes in over the stored notice and answers it. errConflict
// when what the caller's access was decided on (was: its scope, its archive)
// changed since.
func (s *PostgresStore) UpdateNotice(ctx context.Context, was TeamNotice, in NoticeInput, by uuid.UUID, now time.Time) (TeamNotice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return TeamNotice{}, err
	}
	defer tx.Rollback(ctx)
	if in.Archived != nil && !*in.Archived && was.ArchivedAt != nil {
		if err := noticeRoom(ctx, tx, was.TeamGroupID); err != nil {
			return TeamNotice{}, err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM team_notices WHERE id = $1 FOR NO KEY UPDATE`, was.ID); err != nil {
		return TeamNotice{}, err
	}
	stored, err := scanNotice(tx.QueryRow(ctx, `SELECT `+noticeColumns+` FROM team_notices n WHERE n.id = $1`, was.ID))
	if err != nil {
		return TeamNotice{}, err
	}
	if !decidedOn(was.Scope, stored.Scope, was.ArchivedAt, stored.ArchivedAt) {
		return TeamNotice{}, errConflict
	}
	n, err := in.applyTo(stored, now)
	if err != nil {
		return TeamNotice{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE team_notices SET body = $2, pinned_until = $3, updated_by = $4, updated_at = $5,
			archived_at = CASE WHEN $6::boolean IS NULL THEN archived_at WHEN $6 THEN COALESCE(archived_at, $5) END,
			archived_by = CASE WHEN $6::boolean IS NULL THEN archived_by WHEN $6 THEN COALESCE(archived_by, $4) END
		WHERE id = $1`, n.ID, n.Body, n.PinnedUntil, by, now, in.Archived); err != nil {
		return TeamNotice{}, err
	}
	if in.Scope != nil {
		if err := writeScope(ctx, tx, "team_notice_scope", "notice_id", n.ID, *in.Scope); err != nil {
			return TeamNotice{}, err
		}
	}
	if n, err = scanNotice(tx.QueryRow(ctx, `SELECT `+noticeColumns+` FROM team_notices n WHERE n.id = $1`, was.ID)); err != nil {
		return TeamNotice{}, err
	}
	return n, tx.Commit(ctx)
}

// GetNotice reads a Team's notice, archived or not.
func (s *PostgresStore) GetNotice(ctx context.Context, teamID, id uuid.UUID) (TeamNotice, error) {
	return scanNotice(s.pool.QueryRow(ctx, `SELECT `+noticeColumns+` FROM team_notices n WHERE n.id = $1 AND n.team_group_id = $2`, id, teamID))
}

// ListNotices lists a Team's notices: the pinned ones first, then the
// newest; archived, only the archived ones, the last archived first.
func (s *PostgresStore) ListNotices(ctx context.Context, teamID uuid.UUID, archived bool, now time.Time) ([]TeamNotice, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+noticeColumns+` FROM team_notices n
		WHERE n.team_group_id = $1 AND (n.archived_at IS NOT NULL) = $2
		ORDER BY n.archived_at DESC NULLS LAST, COALESCE(n.pinned_until > $3, false) DESC, n.created_at DESC, n.id`, teamID, archived, now)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanNotice)
}
