package migrate_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const newsMailTotalsVersion = "20261225300000"

// undoNewsMeasures rolls back the News's measures, which refer to the News,
// so that an older News down can run and up brings them back.
func undoNewsMeasures(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, sql := range []string{
		readDown(t, newsShortLinksVersion+"_news_short_links.down.sql"),
		`DELETE FROM schema_migrations WHERE version IN (` + newsShortLinksVersion + `, ` + newsShortLinksBackfillVersion + `)`,
		readDown(t, newsMailTotalsVersion+"_news_mail_totals.down.sql"),
		`DELETE FROM schema_migrations WHERE version = ` + newsMailTotalsVersion,
	} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
}

// The counts go with their News; of a small group none is written down.
func TestNewsMailTotalsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	news := uuid.New()
	if err := exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO news_mail_totals (news_id, next_read_at) VALUES ($1, now())`, news); err != nil {
		t.Fatalf("not read yet: %v", err)
	}
	set := func(set string) error { return exec(`UPDATE news_mail_totals SET ` + set) }
	for name, bad := range map[string]string{
		"read without its counts":        `read_at = now()`,
		"counts of nobody's reading":     `sends = 1`,
		"a small group with its openers": `small_group = true, openers = 3`,
		"a small group with its size":    `small_group = true, tracked = 9`,
		"fewer than none":                `undelivered = -1`,
	} {
		if set(bad) == nil {
			t.Errorf("took %s", name)
		}
	}
	if err := set(`read_at = now(), sends = 1, recipients = 12, sent = 12, small_group = true`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM news WHERE id = $1`, news); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM news_mail_totals`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows outlive their News: %v", left, err)
	}
	undoNewsMeasures(t, pool)
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.news_mail_totals') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Fatalf("down left the table: %v", err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsMailTotalsVersion) {
		t.Fatalf("up again: %v", err)
	}
}
