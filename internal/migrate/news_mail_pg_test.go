package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsMailVersion         = "20261224610000"
	newsMailValidateVersion = "20261224611000"
)

// undoNewsMail rolls back the News e-mail, which holds no row, while its table
// is there, so that an older News down can run and up brings both back.
func undoNewsMail(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.news_mail_outbox') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if !present {
		return
	}
	for version, name := range map[string]string{newsMailVersion: "_news_mail", newsMailValidateVersion: "_news_mail_validate"} {
		if _, err := pool.Exec(ctx, readDown(t, version+name+".down.sql")); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+version); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewsMailMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	news, version := uuid.New(), uuid.New()
	for _, sql := range []string{
		`INSERT INTO news (id, kind, source, created_at, updated_at) VALUES ('` + news.String() + `', 'haber', 'panel', now(), now())`,
		`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at)
			VALUES (gen_random_uuid(), 'mail_failed', '` + news.String() + `', 'approvers', now(), now())`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	row := func(key, audience string) error {
		_, err := pool.Exec(ctx, `INSERT INTO news_mail_outbox (id, news_id, version_id, version_number, audience_key, idempotency_key,
			audience, format, slug, inscribed_version, created_at, next_attempt_at)
			VALUES (gen_random_uuid(), $1, $2, 1, $3, $4, '{}', 'full', 'bir', 1, now(), now())`, news, version, audience, key)
		return err
	}
	if err := row("a", "members"); err != nil {
		t.Fatal(err)
	}
	if row("b", "members") == nil {
		t.Fatal("the same audience twice")
	}
	if row("a", "teams:x") == nil {
		t.Fatal("the same key twice")
	}
	// Down refuses, and changes nothing, while a send is recorded or an
	// approved e-mail waits.
	refused := func(why string) {
		t.Helper()
		if _, err := pool.Exec(ctx, readDown(t, newsMailVersion+"_news_mail.down.sql")); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("down with %s: %v", why, err)
		}
		var notices int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM news_notices WHERE kind = 'mail_failed'`).Scan(&notices); err != nil || notices != 1 {
			t.Fatalf("down with %s left %d notices: %v", why, notices, err)
		}
	}
	for _, step := range []struct{ why, leave string }{
		{"a send waiting", `UPDATE news_mail_outbox SET state = 'cancelled', done_at = now()`},
		{"a send that ended", `DELETE FROM news_mail_outbox`},
	} {
		refused(step.why)
		if _, err := pool.Exec(ctx, step.leave); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, created_at, updated_at) VALUES ($1, $2, 1, now(), now())`,
		version, news); err != nil {
		t.Fatal(err)
	}
	to := func(set string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE news_versions SET `+set+` WHERE id = $1`, version); err != nil {
			t.Fatal(err)
		}
	}
	to(`state = 'in_review', submitted_at = now()`)
	to(`state = 'approved', approval = 'approved', decided_at = now(), email_due = true`)
	refused("an approved e-mail waiting")
	// Withdrawn, the version waits for nothing: what it still says goes.
	to(`state = 'withdrawn'`)
	undoNewsMail(t, pool)
	var kinds int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM news_notices WHERE kind = 'mail_failed'`).Scan(&kinds); err != nil || kinds != 0 {
		t.Fatalf("%d notices left: %v", kinds, err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, newsMailVersion) || !recorded(t, pool, newsMailValidateVersion) {
		t.Fatalf("up again: %v", err)
	}
	if err := row("a", "members"); err != nil {
		t.Fatal(err)
	}
}
