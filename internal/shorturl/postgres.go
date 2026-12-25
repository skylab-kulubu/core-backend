package shorturl

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct {
	pool      *pgxpool.Pool
	hitBudget time.Duration
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, hitBudget: HitBudget}
}

// WithHitBudget is the store with another HitBudget: a test that counts every
// click on a busy machine takes a long one.
func (s *PostgresStore) WithHitBudget(budget time.Duration) *PostgresStore {
	return &PostgresStore{pool: s.pool, hitBudget: budget}
}

const urlCols = `id, alias, url, click_count, created_by, form_id, event_id, news_id, page_news_id, label, disabled_at, disabled_by, created_at, updated_at`

func (s *PostgresStore) Create(ctx context.Context, u URL) (URL, error) {
	if u.ID == uuid.Nil {
		u.ID = uuid.New()
	}
	got, err := insertURL(ctx, s.pool, u)
	return got, mapURLErr(err)
}

func insertURL(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, u URL) (URL, error) {
	return scanURL(q.QueryRow(ctx, `
		INSERT INTO urls (id, alias, url, click_count, created_by, form_id, event_id, news_id, page_news_id, label)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+urlCols, u.ID, u.Alias, u.URL, u.ClickCount, u.CreatedBy, u.FormID, u.EventID, u.NewsID, u.PageNewsID, u.Label))
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (URL, error) {
	return s.get(ctx, id, false)
}

func (s *PostgresStore) GetIncludingDisabled(ctx context.Context, id uuid.UUID) (URL, error) {
	return s.get(ctx, id, true)
}

func (s *PostgresStore) get(ctx context.Context, id uuid.UUID, includeDisabled bool) (URL, error) {
	q := `SELECT ` + urlCols + ` FROM urls WHERE id = $1`
	if !includeDisabled {
		q += ` AND disabled_at IS NULL`
	}
	u, err := scanURL(s.pool.QueryRow(ctx, q, id))
	return u, mapURLErr(err)
}

func (s *PostgresStore) GetByAlias(ctx context.Context, alias string) (URL, error) {
	u, err := scanURL(s.pool.QueryRow(ctx, `SELECT `+urlCols+` FROM urls WHERE alias = $1 AND disabled_at IS NULL`, alias))
	return u, mapURLErr(err)
}

func (s *PostgresStore) GetByRetiredAlias(ctx context.Context, alias string) (URL, error) {
	u, err := scanURL(s.pool.QueryRow(ctx, `
		SELECT `+urlCols+` FROM urls
		WHERE id = (SELECT url_id FROM url_retired_aliases WHERE alias = $1)
		  AND disabled_at IS NULL`, alias))
	return u, mapURLErr(err)
}

func (s *PostgresStore) AliasDisabled(ctx context.Context, alias string) (bool, error) {
	var disabled bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM urls WHERE alias = $1 AND disabled_at IS NOT NULL)
		    OR EXISTS (
		        SELECT 1 FROM url_retired_aliases r JOIN urls u ON u.id = r.url_id
		        WHERE r.alias = $1 AND u.disabled_at IS NOT NULL)`, alias).Scan(&disabled)
	return disabled, err
}

func (s *PostgresStore) GetByForm(ctx context.Context, formID uuid.UUID) (URL, error) {
	u, err := scanURL(s.pool.QueryRow(ctx, `SELECT `+urlCols+` FROM urls WHERE form_id = $1 AND disabled_at IS NULL`, formID))
	return u, mapURLErr(err)
}

func (s *PostgresStore) GetByNews(ctx context.Context, newsID uuid.UUID) (URL, error) {
	u, err := scanURL(s.pool.QueryRow(ctx, urlByNews, newsID))
	return u, mapURLErr(err)
}

const urlByNews = `SELECT ` + urlCols + ` FROM urls WHERE news_id = $1 AND disabled_at IS NULL`

func (s *PostgresStore) OpenNewsLink(ctx context.Context, u URL) (link URL, opened bool, err error) {
	if u.ID == uuid.Nil {
		u.ID = uuid.New()
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if u.CreatedBy != nil {
			// Before the News, as Account erasure takes them.
			if err := subjectlock.Lock(ctx, tx, *u.CreatedBy); err != nil {
				return err
			}
		}
		// One at a time for a News: the second finds the first one's link.
		if err := tx.QueryRow(ctx, `SELECT id FROM news WHERE id = $1 FOR NO KEY UPDATE`, u.NewsID).Scan(new(uuid.UUID)); err != nil {
			return err
		}
		if link, err = scanURL(tx.QueryRow(ctx, urlByNews, u.NewsID)); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		link, err = insertURL(ctx, tx, u)
		opened = err == nil
		return err
	})
	if err != nil {
		return URL{}, false, mapURLErr(err)
	}
	return link, opened, nil
}

func (s *PostgresStore) ListByEvent(ctx context.Context, eventID uuid.UUID) ([]URL, error) {
	return s.list(ctx, `SELECT `+urlCols+` FROM urls WHERE event_id = $1 AND disabled_at IS NULL ORDER BY created_at DESC`, eventID)
}

func (s *PostgresStore) ListByCreator(ctx context.Context, userID uuid.UUID) ([]URL, error) {
	return s.ListByCreatorLifecycle(ctx, userID, lifecycle.CurrentOnly)
}

func (s *PostgresStore) ListByCreatorLifecycle(ctx context.Context, userID uuid.UUID, visibility lifecycle.Visibility) ([]URL, error) {
	q := `SELECT ` + urlCols + ` FROM urls WHERE created_by = $1`
	if condition := visibility.SQLCondition("disabled_at"); condition != "" {
		q += ` AND ` + condition
	}
	return s.list(ctx, q+` ORDER BY created_at DESC`, userID)
}

func (s *PostgresStore) ListAll(ctx context.Context) ([]URL, error) {
	return s.list(ctx, `SELECT `+urlCols+` FROM urls WHERE disabled_at IS NULL ORDER BY created_at DESC`)
}

func (s *PostgresStore) ListLifecycle(ctx context.Context, visibility lifecycle.Visibility) ([]URL, error) {
	q := `SELECT ` + urlCols + ` FROM urls`
	if condition := visibility.SQLCondition("disabled_at"); condition != "" {
		q += ` WHERE ` + condition
	}
	return s.list(ctx, q+` ORDER BY created_at DESC`)
}

func (s *PostgresStore) Update(ctx context.Context, u URL) (URL, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return URL{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var previous string
	if err := tx.QueryRow(ctx, `SELECT alias FROM urls WHERE id = $1 AND disabled_at IS NULL FOR UPDATE`, u.ID).Scan(&previous); err != nil {
		return URL{}, mapURLErr(err)
	}
	if previous != u.Alias {
		if _, err := tx.Exec(ctx, `
			INSERT INTO url_retired_aliases (alias, url_id) VALUES ($1, $2)
			ON CONFLICT (alias) DO UPDATE SET url_id = EXCLUDED.url_id, retired_at = now()`, previous, u.ID); err != nil {
			return URL{}, mapURLErr(err)
		}
		// Only the exact spelling comes back: a case-only rename (Foo → foo)
		// must keep the Foo it just retired, because redirects match exactly.
		if _, err := tx.Exec(ctx, `DELETE FROM url_retired_aliases WHERE alias = $1 AND url_id = $2`, u.Alias, u.ID); err != nil {
			return URL{}, mapURLErr(err)
		}
	}
	got, err := scanURL(tx.QueryRow(ctx, `
		UPDATE urls SET alias = $2, url = $3, label = $4, page_news_id = $5, updated_at = now()
		WHERE id = $1 AND disabled_at IS NULL
		RETURNING `+urlCols, u.ID, u.Alias, u.URL, u.Label, u.PageNewsID))
	if err != nil {
		return URL{}, mapURLErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return URL{}, err
	}
	return got, nil
}

func (s *PostgresStore) BindForm(ctx context.Context, id, formID uuid.UUID, eventID *uuid.UUID, label string) (URL, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return URL{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		UPDATE urls SET form_id = NULL, event_id = NULL, updated_at = now()
		WHERE form_id = $1 AND id <> $2 AND disabled_at IS NULL`, formID, id); err != nil {
		return URL{}, mapURLErr(err)
	}
	got, err := scanURL(tx.QueryRow(ctx, `
		UPDATE urls SET form_id = $2, event_id = $3, label = $4, updated_at = now()
		WHERE id = $1 AND disabled_at IS NULL
		RETURNING `+urlCols, id, formID, eventID, label))
	if err != nil {
		return URL{}, mapURLErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return URL{}, err
	}
	return got, nil
}

func (s *PostgresStore) ReleaseForm(ctx context.Context, id uuid.UUID) (URL, error) {
	got, err := scanURL(s.pool.QueryRow(ctx, `
		UPDATE urls SET form_id = NULL, event_id = NULL, updated_at = now()
		WHERE id = $1
		RETURNING `+urlCols, id))
	return got, mapURLErr(err)
}

func (s *PostgresStore) AliasTaken(ctx context.Context, alias string, except uuid.UUID) (bool, error) {
	var taken bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM urls WHERE lower(alias) = lower($1) AND id <> $2)
		    OR EXISTS (SELECT 1 FROM url_retired_aliases WHERE lower(alias) = lower($1) AND url_id IS DISTINCT FROM $2)`,
		alias, except).Scan(&taken)
	return taken, err
}

func (s *PostgresStore) FormSources(ctx context.Context, formID uuid.UUID, since time.Time) ([]SourceCount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT h.utm_source, count(*), count(*) FILTER (WHERE h.utm_medium = 'qr' OR h.utm_source = 'qr')
		FROM url_hits h
		JOIN urls u ON u.id = h.url_id
		WHERE (u.form_id = $1::uuid OR position($1::uuid::text IN lower(u.url)) > 0)
		  AND h.at >= $2
		GROUP BY h.utm_source
		ORDER BY count(*) DESC, h.utm_source`, formID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SourceCount, 0)
	for rows.Next() {
		var c SourceCount
		if err := rows.Scan(&c.Source, &c.Count, &c.Scans); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) Disable(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if actorID != nil {
		// RecordHit acquires the subject advisory lock before it mutates the URL
		// row. Do the same here before the disabled_by trigger can take the lock
		// after locking that row; inverse URL->subject ordering deadlocks with a
		// concurrent attributed hit.
		if err := subjectlock.Lock(ctx, tx, *actorID); err != nil {
			return err
		}
		var allowed bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM users WHERE id=$1 AND account_state='active')
			   AND NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id=$1)
		`, *actorID).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE urls
		SET disabled_at = now(), disabled_by = $2, updated_at = now()
		WHERE id = $1 AND disabled_at IS NULL`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM urls WHERE id=$1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) Restore(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE urls
		SET disabled_at = NULL,
			disabled_by = NULL,
			updated_at = CASE WHEN disabled_at IS NOT NULL THEN now() ELSE updated_at END
		WHERE id = $1`, id)
	if err != nil {
		// urls_current_form_idx, urls_current_news_idx: the form or the News got
		// another link while this one was disabled.
		return mapURLErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// HitBudget is how long writing a click may take in all, whatever it waits
// for: a connection, the clicker's account, the link, its News. The person
// waits for the hop meanwhile; past it the hop goes on and the click is lost
// (lostClicks). Those who open one link at once write one after the other.
const HitBudget = time.Second

func (s *PostgresStore) RecordHit(ctx context.Context, id uuid.UUID, hit Hit) (URL, error) {
	if hit.ID == uuid.Nil {
		hit.ID = uuid.New()
	}
	if hit.CreatedAt.IsZero() {
		hit.CreatedAt = time.Now().UTC()
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, s.hitBudget)
	defer cancel()
	// PostgreSQL ends a statement that waits a little before the budget does,
	// which would cost the connection too.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		BeginQuery: "BEGIN; SET LOCAL statement_timeout = " + strconv.FormatInt((s.hitBudget*4/5).Milliseconds(), 10),
	})
	if err != nil {
		return URL{}, err
	}
	defer func() { _ = tx.Rollback(caller) }()
	attributedUserID := hit.UserID
	if attributedUserID != nil {
		if err := subjectlock.Lock(ctx, tx, *attributedUserID); err != nil {
			return URL{}, err
		}
		var allowed bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND account_state = 'active')
			   AND NOT EXISTS (SELECT 1 FROM account_deletion_requests WHERE subject_id = $1)
		`, *attributedUserID).Scan(&allowed); err != nil {
			return URL{}, err
		}
		if !allowed {
			attributedUserID = nil
		}
	}
	var alias, target string
	if err := tx.QueryRow(ctx, `SELECT alias, url FROM urls WHERE id = $1 AND disabled_at IS NULL`, id).Scan(&alias, &target); err != nil {
		return URL{}, mapURLErr(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO url_hits (
			id, url_id, alias, at, ip, user_agent, referer, user_id,
			utm_source, utm_medium, utm_campaign, utm_term, utm_content
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		hit.ID, id, alias, hit.CreatedAt, hit.IP, hit.UserAgent, hit.Referer, attributedUserID,
		hit.UTM.Source, hit.UTM.Medium, hit.UTM.Campaign, hit.UTM.Term, hit.UTM.Content); err != nil {
		return URL{}, mapURLErr(err)
	}
	// The News's day goes in the same statement: a click on its link costs no
	// round trip more than any other.
	click := newsClickOf(target, hit)
	u, err := scanURL(tx.QueryRow(ctx, `
		WITH hit AS (
			UPDATE urls SET click_count = click_count + 1, updated_at = now()
			WHERE id = $1 AND disabled_at IS NULL
			RETURNING `+urlCols+`
		), counted AS (
			INSERT INTO news_click_days AS d (news_id, day, source, clicks, scans, automated)
			SELECT page_news_id, $2::text::date, $3::text, $4::bigint, $5::bigint, $6::bigint FROM hit WHERE page_news_id IS NOT NULL
			ON CONFLICT (news_id, day, source) DO UPDATE SET clicks = d.clicks + EXCLUDED.clicks,
				scans = d.scans + EXCLUDED.scans, automated = d.automated + EXCLUDED.automated
		)
		SELECT `+urlCols+` FROM hit`, id, click.Day, click.Source, click.Clicks, click.Scans, click.Automated))
	if err != nil {
		return URL{}, mapURLErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return URL{}, err
	}
	return u, nil
}

func (s *PostgresStore) PruneHits(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `
		WITH deleted AS (
			DELETE FROM url_hits
			WHERE at < $1
			RETURNING url_id
		), affected AS (
			SELECT url_id, COUNT(*) AS deleted_count
			FROM deleted
			GROUP BY url_id
		)
		UPDATE urls
		SET click_count = GREATEST(urls.click_count - affected.deleted_count, 0), updated_at = now()
		FROM affected
		WHERE urls.id = affected.url_id`, before)
	return err
}

func (s *PostgresStore) ListHits(ctx context.Context, id uuid.UUID, since time.Time) ([]Hit, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, url_id, alias, at, ip, user_agent, referer, user_id,
			utm_source, utm_medium, utm_campaign, utm_term, utm_content
		FROM url_hits
		WHERE url_id = $1 AND at >= $2
		ORDER BY at DESC, id DESC`, id, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Hit, 0)
	for rows.Next() {
		var h Hit
		if err := rows.Scan(
			&h.ID, &h.URLID, &h.Alias, &h.CreatedAt, &h.IP, &h.UserAgent, &h.Referer, &h.UserID,
			&h.UTM.Source, &h.UTM.Medium, &h.UTM.Campaign, &h.UTM.Term, &h.UTM.Content,
		); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *PostgresStore) list(ctx context.Context, q string, args ...any) ([]URL, error) {
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]URL, 0)
	for rows.Next() {
		u, err := scanURL(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

type urlRow interface {
	Scan(dest ...any) error
}

func scanURL(row urlRow) (URL, error) {
	var u URL
	var created, updated time.Time
	err := row.Scan(&u.ID, &u.Alias, &u.URL, &u.ClickCount, &u.CreatedBy, &u.FormID, &u.EventID, &u.NewsID, &u.PageNewsID, &u.Label, &u.DisabledAt, &u.DisabledBy, &created, &updated)
	u.CreatedAt = created
	u.UpdatedAt = updated
	return u, err
}

func mapURLErr(err error) error {
	if err == nil {
		return nil
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return ErrForbidden
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return err
}
