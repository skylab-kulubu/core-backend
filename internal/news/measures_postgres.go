package news

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The counts of the News's e-mails (news_mail_totals, migration
// 20261225300000).

// records are the News of ids, without their versions; one that is not
// there is left out.
func (s *PostgresStore) records(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]News, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+newsColumns+` FROM news n WHERE n.id = ANY($1::uuid[])`, idStrings(ids))
	if err != nil {
		return nil, err
	}
	list, err := collect(rows, scanNews)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]News, len(list))
	for _, n := range list {
		out[n.ID] = n
	}
	return out, nil
}

// emailMeasures are the counts kept for ids; one SkyNotify never answered
// about has none.
func (s *PostgresStore) emailMeasures(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*EmailMeasure, error) {
	rows, err := s.pool.Query(ctx, `SELECT news_id, sends, recipients, sent, undelivered, tracked, openers, clickers, small_group, read_at
		FROM news_mail_totals WHERE news_id = ANY($1::uuid[]) AND read_at IS NOT NULL`, idStrings(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]*EmailMeasure{}
	for rows.Next() {
		var id uuid.UUID
		var m EmailMeasure
		if err := rows.Scan(&id, &m.Sends, &m.Recipients, &m.Sent, &m.Undelivered, &m.Tracked, &m.Openers, &m.Clickers,
			&m.SmallGroup, &m.ReadAt); err != nil {
			return nil, err
		}
		m.ReadAt = m.ReadAt.UTC()
		out[id] = &m
	}
	return out, rows.Err()
}

// claimMeasure takes the News due longest, one never read first, and puts its
// next reading an hour away, so that no other core asks meanwhile and one
// SkyNotify does not answer about is asked about again then. A News published
// again after a daily reading is due at once. ErrNotFound: none is due.
func (s *PostgresStore) claimMeasure(ctx context.Context, now time.Time) (dueMeasure, error) {
	var d dueMeasure
	err := s.pool.QueryRow(ctx, `WITH due AS (
			SELECT n.id, n.published_slug, p.published_at
			FROM news n
			CROSS JOIN LATERAL (SELECT max(v.published_at) AS published_at FROM news_versions v WHERE v.news_id = n.id) p
			LEFT JOIN news_mail_totals t ON t.news_id = n.id
			WHERE n.published_slug IS NOT NULL AND (p.published_at > $2 OR t.tracking_open_until > $1)
				AND (t.news_id IS NULL OR t.next_read_at <= $1 OR p.published_at > $3 AND t.next_read_at > $4)
			ORDER BY t.next_read_at NULLS FIRST, n.id LIMIT 1
		), claimed AS (
			INSERT INTO news_mail_totals AS t (news_id, next_read_at) SELECT id, $4 FROM due
			ON CONFLICT (news_id) DO UPDATE SET next_read_at = EXCLUDED.next_read_at
				WHERE t.next_read_at <= $1 OR t.next_read_at > EXCLUDED.next_read_at
			RETURNING news_id
		)
		SELECT due.id, due.published_slug, due.published_at FROM due JOIN claimed ON claimed.news_id = due.id`,
		now, now.Add(-measureFor), now.Add(-measureOften), now.Add(measureOftenEvery)).Scan(&d.NewsID, &d.Slug, &d.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return dueMeasure{}, ErrNotFound
	}
	return d, err
}

// keepEmailMeasure writes what SkyNotify answered. When it no longer knows
// what the tracked recipients did (their mails are 90 days old), or counts
// none of them any more, the last counts of them stay.
func (s *PostgresStore) keepEmailMeasure(ctx context.Context, id uuid.UUID, m EmailMeasure, openUntil *time.Time, next time.Time) error {
	forgotten := m.Sends > 0 && m.Tracked == nil && !m.SmallGroup
	_, err := s.pool.Exec(ctx, `UPDATE news_mail_totals SET sends = $2, recipients = $3, sent = $4, undelivered = $5,
			tracked = CASE WHEN $6 THEN tracked ELSE $7 END, openers = CASE WHEN $6 THEN openers ELSE $8 END,
			clickers = CASE WHEN $6 THEN clickers ELSE $9 END, small_group = CASE WHEN $6 THEN small_group ELSE $10 END,
			read_at = $11, tracking_open_until = $12, next_read_at = $13
		WHERE news_id = $1`,
		id, m.Sends, m.Recipients, m.Sent, m.Undelivered, forgotten, m.Tracked, m.Openers, m.Clickers, m.SmallGroup, m.ReadAt, openUntil, next)
	return err
}
