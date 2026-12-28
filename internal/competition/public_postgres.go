package competition

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// publicCompetitionsSQL is PublicStore's rule, the only place it is written
// for the database: every public read starts from it.
const publicCompetitionsSQL = `
	SELECT r.id, c.slug, c.name, e.name, e.start_date, COALESCE(e.owner_team, ''), r.published_at, r.version
	FROM competitions c
	JOIN events e ON e.id = c.event_id
	JOIN LATERAL (
		SELECT id, version, published_at FROM competition_results
		WHERE competition_id = c.id ORDER BY version DESC LIMIT 1
	) r ON true
	WHERE c.public_results AND c.archived_at IS NULL AND c.status <> 'cancelled'
	  AND e.status = 'published' AND e.archived_at IS NULL`

func scanPublicCompetition(row pgx.Row) (PublicCompetition, uuid.UUID, error) {
	var c PublicCompetition
	var result uuid.UUID
	var team string
	err := row.Scan(&result, &c.Slug, &c.Name, &c.Event.Name, &c.Event.StartsAt, &team, &c.PublishedAt, &c.Version)
	c.OwnerTeam = publicTeam(team)
	return c, result, err
}

func (s *PostgresStore) PublicCompetitions(ctx context.Context, f PublicFilter) ([]PublicCompetition, error) {
	rows, err := s.pool.Query(ctx, publicCompetitionsSQL+`
		  AND ($1 = '' OR e.owner_team = $1)
		  AND ($2::uuid IS NULL OR e.id = $2)
		  AND ($4 = '' OR (r.published_at, c.slug) < ($3::timestamptz, $4))
		  AND ($6 = '' OR EXISTS (SELECT 1 FROM competition_series sr
			WHERE sr.id = c.series_id AND sr.slug = $6 AND sr.public AND sr.archived_at IS NULL))
		ORDER BY r.published_at DESC, c.slug DESC
		LIMIT $5`, f.OwnerTeam, f.EventID, f.After.At, f.After.Slug, f.Limit, f.Series)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PublicCompetition, error) {
		c, _, err := scanPublicCompetition(row)
		return c, err
	})
}

// PublicSlug is the slug of the Competition's public result page now, "" while
// it has none.
func (s *PostgresStore) PublicSlug(ctx context.Context, id uuid.UUID) (string, error) {
	c, _, err := scanPublicCompetition(s.pool.QueryRow(ctx, publicCompetitionsSQL+` AND c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return c.Slug, err
}

func (s *PostgresStore) PublicResult(ctx context.Context, slug string) (PublicResult, error) {
	c, result, err := scanPublicCompetition(s.pool.QueryRow(ctx, publicCompetitionsSQL+` AND c.slug = $1`, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return PublicResult{}, ErrNotFound
	}
	if err != nil {
		return PublicResult{}, err
	}
	rows, err := queryResultRows(ctx, s.pool, result)
	if err != nil {
		return PublicResult{}, err
	}
	out := PublicResult{PublicCompetition: c, Rows: make([]PublicRow, len(rows))}
	for i, r := range rows {
		out.Rows[i] = publicRow(r)
	}
	return out, nil
}
