package news

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// surfaceRequestsOf reads the versions' requests, in one query.
func surfaceRequestsOf(ctx context.Context, q querier, versions []uuid.UUID) (map[uuid.UUID][]SurfaceRequest, error) {
	out := map[uuid.UUID][]SurfaceRequest{}
	if len(versions) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT version_id, surface, state, asked_at, team_group_id, decided_by, decided_at, note
		FROM news_surface_requests WHERE version_id = ANY($1::uuid[]) ORDER BY asked_at, surface`, uuidStrings(versions))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var version uuid.UUID
		var r SurfaceRequest
		if err := rows.Scan(&version, &r.Surface, &r.State, &r.AskedAt, &r.TeamID, &r.DecidedBy, &r.DecidedAt, &r.Note); err != nil {
			return nil, err
		}
		r.AskedAt = r.AskedAt.UTC()
		utc(&r.DecidedAt)
		out[version] = append(out[version], r)
	}
	return out, rows.Err()
}

// withRequests reads the requests of the waiting versions read with the
// records (withVersions), and who sent those waiting for YK.
func withRequests(ctx context.Context, q querier, list []News) error {
	var ids []uuid.UUID
	for _, n := range list {
		if n.Pending != nil {
			ids = append(ids, n.Pending.ID)
		}
	}
	requests, err := surfaceRequestsOf(ctx, q, ids)
	if err != nil {
		return err
	}
	managers, err := sentByManager(ctx, q, list)
	if err != nil {
		return err
	}
	for _, n := range list {
		if n.Pending != nil {
			n.Pending.SurfaceRequests, n.Pending.sentByManager = requests[n.Pending.ID], managers[n.Pending.ID]
		}
	}
	return nil
}

// sentByManager are the versions waiting for YK that news:manage submitted,
// in one query.
func sentByManager(ctx context.Context, q querier, list []News) (map[uuid.UUID]bool, error) {
	var news, versions []uuid.UUID
	for _, n := range list {
		if n.Pending != nil && n.Pending.State == StateInReview {
			news, versions = append(news, n.ID), append(versions, n.Pending.ID)
		}
	}
	out := map[uuid.UUID]bool{}
	if len(versions) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT version_id FROM news_events
		WHERE news_id = ANY($1::uuid[]) AND version_id = ANY($2::uuid[]) AND kind = $3 AND actor_basis = $4`,
		uuidStrings(news), uuidStrings(versions), EventSubmitted, BasisManager)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// withAnswers reads the requests of the history's versions: Terms leaves out
// the sites that took a version off before its time.
func withAnswers(ctx context.Context, q querier, versions []Version) error {
	ids := make([]uuid.UUID, 0, len(versions))
	for _, v := range versions {
		ids = append(ids, v.ID)
	}
	requests, err := surfaceRequestsOf(ctx, q, ids)
	if err != nil {
		return err
	}
	for i := range versions {
		versions[i].SurfaceRequests = requests[versions[i].ID]
	}
	return nil
}

// siteRequestLimit bounds the answer; every row is a version waiting for YK,
// at most seven days.
const siteRequestLimit = 200

// siteRequests are the requests for the sites keys whose version waits for YK
// now, of one News when newsID is set.
func (s *PostgresStore) siteRequests(ctx context.Context, keys []string, newsID *uuid.UUID) ([]SiteRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT n.id, v.id, v.number, n.kind, v.title, v.summary, n.owner_team_group_id, r.surface, r.state,
			r.asked_at, r.decided_by, r.decided_at, r.note,
			`+onSite+` IS TRUE
		FROM news_surface_requests r
		JOIN news n ON n.pending_version_id = r.version_id
		JOIN news_versions v ON v.id = r.version_id
		LEFT JOIN news_versions l ON l.id = n.live_version_id
		WHERE r.surface = ANY($1::text[]) AND v.state = 'in_review' AND n.trashed_at IS NULL AND n.archived_at IS NULL
		  AND ($2::uuid IS NULL OR n.id = $2)
		ORDER BY r.asked_at, n.id, r.surface LIMIT $3`, keys, newsID, siteRequestLimit)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (SiteRequest, error) {
		var r SiteRequest
		err := row.Scan(&r.NewsID, &r.VersionID, &r.VersionNumber, &r.Kind, &r.Title, &r.Summary, &r.ownerID, &r.Site.Key, &r.State,
			&r.AskedAt, &r.DecidedBy, &r.DecidedAt, &r.Note, &r.OnSite)
		r.AskedAt = r.AskedAt.UTC()
		utc(&r.DecidedAt)
		return r, err
	})
}

// onSite: the News n is published with its live version l on the site
// r.surface.
const onSite = `(l.id IS NOT NULL AND n.unpublished_at IS NULL AND n.expired_at IS NULL AND n.archived_at IS NULL
	AND n.trashed_at IS NULL AND r.surface = ANY(COALESCE(l.approved_surfaces, l.surfaces)))`

// siteNews are the News live on the site key, or approved to be, the latest
// change first.
func (s *PostgresStore) siteNews(ctx context.Context, key string, limit int, after *Cursor) ([]SiteNews, error) {
	var at, id any
	if after != nil {
		at, id = after.UpdatedAt, after.ID
	}
	rows, err := s.pool.Query(ctx, `SELECT * FROM (
			SELECT n.id, n.kind, COALESCE(CASE WHEN `+onSite+` THEN l.title END, p.title) AS title, COALESCE(n.slug, '') AS slug,
				n.owner_team_group_id, `+onSite+` IS TRUE AS live, CASE WHEN `+onSite+` THEN l.published_at END AS published_at,
				p.approved_publish_at, p.id IS NOT NULL AS scheduled, n.updated_at
			FROM news n
			CROSS JOIN (SELECT $1::text AS surface) r
			LEFT JOIN news_versions l ON l.id = n.live_version_id
			LEFT JOIN news_versions p ON p.id = n.pending_version_id AND p.state = 'approved' AND r.surface = ANY(p.approved_surfaces)
				AND NOT EXISTS (SELECT 1 FROM news_surface_requests x
					WHERE x.version_id = p.id AND x.surface = r.surface AND x.state = 'removed')
			WHERE n.trashed_at IS NULL AND n.archived_at IS NULL) x
		WHERE (x.live OR x.scheduled) AND ($2::timestamptz IS NULL OR (x.updated_at, x.id) < ($2::timestamptz, $3::uuid))
		ORDER BY x.updated_at DESC, x.id DESC LIMIT $4`, key, at, id, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(row pgx.Row) (SiteNews, error) {
		var n SiteNews
		var scheduled bool
		err := row.Scan(&n.NewsID, &n.Kind, &n.Title, &n.Slug, &n.ownerID, &n.Live, &n.PublishedAt, &n.ScheduledAt, &scheduled,
			&n.cursor.UpdatedAt)
		n.cursor.ID = n.NewsID
		utc(&n.PublishedAt, &n.ScheduledAt)
		return n, err
	})
}
