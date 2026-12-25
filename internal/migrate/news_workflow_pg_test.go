package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	newsWorkflowVersion = "20261204120000"
	newsWorkflowDown    = newsWorkflowVersion + "_news_workflow.down.sql"
)

// The News workflow's guards (docs/news-workflow.md): a version
// that left the draft never changes its content (the Event's or Season's
// deletion still clears its link); a version moves only along the
// workflow and reaches approved or live only through YK's approval or as
// a narrowing of an approved one (a mutation that skips the approval is
// refused by the database); the record's pointers name versions in their
// states when the transaction commits; YK's terms never change after the
// approval. Up runs again over itself; down refuses while a version left
// its draft, drops it all once there is none.
func TestNewsWorkflowMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+newsWorkflowVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up over itself: %v", err)
	}
	if !recorded(t, pool, newsWorkflowVersion) {
		t.Fatal("not recorded")
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	in := func(fn func(tx pgx.Tx) error) error { return pgx.BeginFunc(ctx, pool, fn) }
	want := func(name, constraint string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("%s: %v, want %s", name, err, constraint)
		}
	}
	ok := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	ev, season := uuid.New(), uuid.New()
	ok("an Event", exec(`INSERT INTO events (id, name, location, owner_team, status) VALUES ($1, 'Hack', 'YTÜ', 'AIRLAB', 'published')`, ev))
	ok("a Season", exec(`INSERT INTO seasons (id, name, start_date, end_date, active) VALUES ($1, '2026', '2026-09-01', '2027-06-30', false)`, season))
	news, v1 := uuid.New(), uuid.New()
	ok("a News", exec(`INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, news))
	ok("its draft", exec(`INSERT INTO news_versions (id, news_id, number, title, event_id, season_id, created_at, updated_at)
		VALUES ($1, $2, 1, 'Başlık', $3, $4, now(), now())`, v1, news, ev, season))
	ok("the pointer", exec(`UPDATE news SET draft_version_id = $2 WHERE id = $1`, news, v1))

	want("a version written in review", "news_versions_guard", exec(`INSERT INTO news_versions (id, news_id, number, state,
		created_at, updated_at) VALUES ($1, $2, 2, 'in_review', now(), now())`, uuid.New(), news))
	want("a version written live without approval", "news_versions_approval_check", exec(`INSERT INTO news_versions (id, news_id,
		number, state, created_at, updated_at) VALUES ($1, $2, 2, 'live', now(), now())`, uuid.New(), news))

	// Submitted: the content is frozen.
	want("submitted, still the draft pointer's", "news_pointers", exec(`UPDATE news_versions SET state = 'in_review' WHERE id = $1`, v1))
	ok("submit", in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'in_review' WHERE id = $1`, v1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET draft_version_id = NULL, pending_version_id = $2 WHERE id = $1`, news, v1)
		return err
	}))
	for name, sql := range map[string]string{
		"its title":         `UPDATE news_versions SET title = 'Başka' WHERE id = $1`,
		"its surfaces":      `UPDATE news_versions SET surfaces = '{ana-site}' WHERE id = $1`,
		"its time":          `UPDATE news_versions SET publish_at = now() WHERE id = $1`,
		"its e-mail":        `UPDATE news_versions SET email = '{"requested":true}' WHERE id = $1`,
		"its Event by hand": `UPDATE news_versions SET event_id = NULL WHERE id = $1`,
		"its number":        `UPDATE news_versions SET number = 7 WHERE id = $1`,
		"another author":    `UPDATE news_versions SET created_by = gen_random_uuid() WHERE id = $1`,
	} {
		want(name, "news_versions_frozen", exec(sql, v1))
	}
	ok("its workflow columns", exec(`UPDATE news_versions SET reminded_at = now(), submitted_by = gen_random_uuid() WHERE id = $1`, v1))
	ok("erasure drops its people", exec(`UPDATE news_versions SET submitted_by = NULL, created_by = NULL WHERE id = $1`, v1))

	// The mutation the publisher must never see: a version out without YK.
	want("in review to live", "news_versions_approval_check", exec(`UPDATE news_versions SET state = 'live', published_at = now() WHERE id = $1`, v1))
	want("in review to approved, no approval", "news_versions_approval_check", exec(`UPDATE news_versions SET state = 'approved' WHERE id = $1`, v1))
	want("approved without a decision", "news_versions_approval_check",
		exec(`UPDATE news_versions SET state = 'approved', approval = 'approved' WHERE id = $1`, v1))
	want("in review to live with an approval", "news_versions_transition",
		exec(`UPDATE news_versions SET state = 'live', approval = 'approved', decided_at = now(), published_at = now() WHERE id = $1`, v1))
	want("restricted out of review", "news_versions_approval", exec(`UPDATE news_versions SET state = 'approved', approval = 'restricted'
		WHERE id = $1`, v1))
	want("back to draft", "news_versions_transition", exec(`UPDATE news_versions SET state = 'draft' WHERE id = $1`, v1))
	var publishable bool
	ok("publishable?", pool.QueryRow(ctx, `SELECT news_version_publishable($1)`, v1).Scan(&publishable))
	if publishable {
		t.Error("a version in review is publishable")
	}
	ok("YK's approval", exec(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_at = now(),
		approved_surfaces = '{ana-site}' WHERE id = $1`, v1))
	ok("publishable?", pool.QueryRow(ctx, `SELECT news_version_publishable($1)`, v1).Scan(&publishable))
	if !publishable {
		t.Error("an approved version is not publishable")
	}
	want("YK's terms afterwards", "news_versions_approval", exec(`UPDATE news_versions SET approved_surfaces = '{ana-site,artlab}' WHERE id = $1`, v1))
	want("the self-approval afterwards", "news_versions_approval", exec(`UPDATE news_versions SET self_approved = true WHERE id = $1`, v1))
	want("live without a time", "news_versions_approval_check", exec(`UPDATE news_versions SET state = 'live' WHERE id = $1`, v1))
	// Live without the pointer: refused when the transaction commits.
	want("live, not pointed at", "news_pointers", exec(`UPDATE news_versions SET state = 'live', published_at = now() WHERE id = $1`, v1))
	ok("go live", in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'live', published_at = now() WHERE id = $1`, v1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET live_version_id = $2, pending_version_id = NULL WHERE id = $1`, news, v1)
		return err
	}))
	want("the live pointer at a version in review", "news_pointers", in(func(tx pgx.Tx) error {
		v := uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, created_at, updated_at) VALUES ($1, $2, 2, now(), now())`, v, news); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'in_review' WHERE id = $1`, v); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET live_version_id = $2 WHERE id = $1`, news, v)
		return err
	}))
	want("two live versions", "news_versions_one_live_idx", exec(`INSERT INTO news_versions (id, news_id, number, state, approval,
		restricted_from_version_id, published_at, created_at, updated_at) VALUES ($1, $2, 3, 'live', 'restricted', $3, now(), now(), now())`,
		uuid.New(), news, v1))
	// A restrictive change: the live version gives way to its narrowing,
	// which keeps its texts.
	v2 := uuid.New()
	want("a narrowing that rewrites the title", "news_versions_restricted", in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'superseded' WHERE id = $1`, v1); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, state, approval, restricted_from_version_id,
			published_at, title, event_id, season_id, created_at, updated_at)
			VALUES ($1, $2, 3, 'live', 'restricted', $3, now(), 'Başka', $4, $5, now(), now())`, uuid.New(), news, v1, ev, season)
		return err
	}))
	ok("a narrowing", in(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE news_versions SET state = 'superseded' WHERE id = $1`, v1); err != nil {
			return err
		}
		// Its time is the narrowed one's (20261205120000).
		if _, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, state, approval, restricted_from_version_id,
			published_at, approved_surfaces, approved_publish_at, title, event_id, season_id, created_at, updated_at)
			VALUES ($1, $2, 3, 'live', 'restricted', $3, now(), '{ana-site}', (SELECT published_at FROM news_versions WHERE id = $3),
			'Başlık', $4, $5, now(), now())`,
			v2, news, v1, ev, season); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE news SET live_version_id = $2 WHERE id = $1`, news, v2)
		return err
	}))
	want("a narrowing of nothing", "news_versions_approval_check", exec(`INSERT INTO news_versions (id, news_id, number, state, approval,
		published_at, created_at, updated_at) VALUES ($1, $2, 4, 'live', 'restricted', now(), now(), now())`, uuid.New(), news))

	// The Event's and the Season's deletion clear the links of the frozen
	// versions (ON DELETE SET NULL) and nothing else.
	ok("the Event's deletion", exec(`DELETE FROM events WHERE id = $1`, ev))
	ok("the Season's deletion", exec(`DELETE FROM seasons WHERE id = $1`, season))
	var cleared bool
	ok("cleared?", pool.QueryRow(ctx, `SELECT event_id IS NULL AND season_id IS NULL AND title = 'Başlık' FROM news_versions WHERE id = $1`, v1).Scan(&cleared))
	if !cleared {
		t.Error("the links were not cleared")
	}

	ok("a notice", exec(`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at) VALUES ($1, 'published', $2, 'person', now(), now())`,
		uuid.New(), news))
	want("a notice of no kind", "news_notices_kind_check", exec(`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at)
		VALUES ($1, 'x', $2, 'person', now(), now())`, uuid.New(), news))
	want("the Leaders of no Team", "news_notices_audience_check", exec(`INSERT INTO news_notices (id, kind, news_id, audience, created_at, due_at)
		VALUES ($1, 'reminder', $2, 'leaders', now(), now())`, uuid.New(), news))

	// Down refuses while a version left its draft.
	if err := exec(readDown(t, newsWorkflowDown)); err == nil || !strings.Contains(err.Error(), "refusing to drop the News workflow") {
		t.Fatalf("down with versions: %v", err)
	}
	ok("empty", exec(`DELETE FROM news`))
	undoNewsWorkflow(t, pool)
	var gone bool
	ok("gone?", pool.QueryRow(ctx, `SELECT to_regclass('public.news_notices') IS NULL AND NOT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'news_versions' AND column_name = 'approval')`).Scan(&gone))
	if !gone {
		t.Error("down left the workflow")
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// undoNewsWorkflow rolls back the workflow's migration (and the
// publisher's and the narrowing check's after it) so that the News
// foundation's down can run; applying again brings it back.
func undoNewsWorkflow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	undoNewsMeasures(t, pool)
	undoNewsSurfaceRequests(t, pool)
	undoNewsPublisher(t, pool)
	if _, err := pool.Exec(context.Background(), readDown(t, newsWorkflowDown)); err != nil {
		t.Fatalf("news workflow down: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version = `+newsWorkflowVersion); err != nil {
		t.Fatal(err)
	}
}
