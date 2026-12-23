package competition

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) PublicSeries(ctx context.Context, slug string) (Series, error) {
	return scanSeries(s.pool.QueryRow(ctx, `SELECT `+seriesCols+` FROM competition_series
		WHERE slug = $1 AND public AND archived_at IS NULL`, slug))
}

func (s *PostgresStore) publicRounds(ctx context.Context, seriesID uuid.UUID) ([]publicRound, error) {
	rows, err := s.pool.Query(ctx, `
		WITH shown (result_id, slug, name, event_name, starts_at, owner_team, published_at, version) AS (`+publicCompetitionsSQL+`
			AND c.series_id = $1)
		SELECT w.result_id, r.competition_id, w.slug, w.name, w.starts_at, n.id, COALESCE(n.name, '')
		FROM shown w
		JOIN competition_results r ON r.id = w.result_id
		JOIN competitions c ON c.id = r.competition_id
		JOIN events e ON e.id = c.event_id
		LEFT JOIN seasons n ON n.id = e.season_id AND n.archived_at IS NULL
		ORDER BY w.starts_at NULLS LAST, c.created_at, c.id`, seriesID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (publicRound, error) {
		var r publicRound
		var season string
		err := row.Scan(&r.resultID, &r.CompetitionID, &r.slug, &r.Name, &r.StartsAt, &r.SeasonID, &season)
		if r.SeasonID != nil {
			r.season = &PublicSeason{ID: *r.SeasonID, Name: season}
		}
		return r, err
	})
}
