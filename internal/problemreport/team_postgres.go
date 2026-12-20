package problemreport

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Stop showing a report as soon as erasure is requested, including in the
// interval between reading its authorization inputs and reading its text.
const visibleReport = `EXISTS (SELECT 1 FROM users u WHERE u.id=r.reporter_id AND u.account_state='active')
 AND NOT EXISTS (SELECT 1 FROM account_deletion_requests d WHERE d.subject_id=r.reporter_id)`

func (s *PostgresStore) teamList(ctx context.Context, q teamFilter) ([]TeamSummary, error) {
	apps := make([]string, len(q.scopes))
	teams := make([]uuid.UUID, len(q.scopes))
	every := make([]bool, len(q.scopes))
	for i, scope := range q.scopes {
		apps[i], teams[i], every[i] = scope.app, scope.team, scope.everyOwner
	}
	var open, at, id any
	if q.after != nil {
		open, at, id = q.after.status == "open", q.after.at, q.after.id
	}
	// Unnest the arrays together. Independent IN predicates would include
	// reports reassigned from one of the caller's Teams to another.
	rows, err := s.pool.Query(ctx, `SELECT r.id,r.app,r.kind,left(r.description,160),r.app_version,r.platform,r.status,r.created_at
 FROM problem_reports r
 WHERE EXISTS (SELECT 1 FROM unnest($1::text[],$2::uuid[],$8::boolean[]) s(app,team,every_owner)
   WHERE s.app=r.app AND (s.every_owner OR s.team=r.team_group_id))
 AND ($3::text='' OR r.status=$3)
 AND ($4::boolean IS NULL OR (r.status='open',r.created_at,r.id) < ($4,$5::timestamptz,$6::uuid))
 AND `+visibleReport+`
 ORDER BY (r.status='open') DESC,r.created_at DESC,r.id DESC LIMIT $7`,
		apps, teams, q.status, open, at, id, q.limit, every)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	var items []TeamSummary
	for rows.Next() {
		var item TeamSummary
		if err := rows.Scan(&item.ID, &item.App, &item.Kind, &item.Preview, &item.AppVersion, &item.Platform, &item.Status, &item.CreatedAt); err != nil {
			return nil, ErrUnavailable
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return items, nil
}

func (s *PostgresStore) teamReference(ctx context.Context, id uuid.UUID) (reportRef, error) {
	var ref reportRef
	err := s.pool.QueryRow(ctx, `SELECT app,team_group_id,reporter_id FROM problem_reports r
 WHERE r.id=$1 AND `+visibleReport, id).Scan(&ref.app, &ref.team, &ref.reporter)
	if errors.Is(err, pgx.ErrNoRows) {
		return reportRef{}, ErrNotFound
	}
	if err != nil {
		return reportRef{}, ErrUnavailable
	}
	return ref, nil
}

func (s *PostgresStore) teamDetail(ctx context.Context, id uuid.UUID, ref reportRef, showReporter bool) (TeamDetail, error) {
	var d TeamDetail
	var name string
	c := &d.Context
	err := s.pool.QueryRow(ctx, `SELECT `+reportCols+`,
 CASE WHEN $5::boolean THEN (SELECT btrim(concat_ws(' ',u.first_name,u.last_name)) FROM users u WHERE u.id=r.reporter_id) ELSE '' END
 FROM problem_reports r WHERE r.id=$1 AND r.app=$2 AND r.team_group_id=$3 AND r.reporter_id=$4 AND `+visibleReport,
		id, ref.app, ref.team, ref.reporter, showReporter).Scan(&d.ID, &d.App, &d.Kind, &d.Description, &c.AppVersion, &c.Platform, &c.OSVersion, &c.Device, &c.Locale, &c.Screen,
		&d.Status, &d.Answer, &d.CreatedAt, &d.UpdatedAt, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return TeamDetail{}, ErrNotFound
	}
	if err != nil {
		return TeamDetail{}, ErrUnavailable
	}
	if showReporter {
		d.Reporter = &Reporter{ID: ref.reporter, DisplayName: name}
	}
	return d, nil
}
