package migrate_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

func TestAccessReviewsMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version, mails = "20261223180000", "20261223181000"
	down := readDown(t, mails+"_access_review_mails.down.sql") + readDown(t, version+"_access_reviews.down.sql")
	rerun := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+version+`, `+mails+`)`); err != nil {
			t.Fatal(err)
		}
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) || !recorded(t, pool, mails) {
			t.Fatalf("wanted %d applications: %+v, %v", want, r, err)
		}
	}
	rerun(0)

	person, season := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'person@example.test', 'A', 'B')`, person); err != nil {
		t.Fatal(err)
	}
	review := func(id uuid.UUID, kind string, season any, scopes, status string, by any) error {
		_, err := pool.Exec(ctx, `INSERT INTO access_reviews (id, kind, season_id, scopes, dry_run, opens_at, closes_at, status, created_by, created_at, opened_at, closed_at)
			VALUES ($1, $2, $3, $4::text[], true, now(), now() + interval '3 days', $5, $6, now(),
			        CASE WHEN $5 = 'opening' THEN NULL ELSE now() END, CASE WHEN $5 = 'closed' THEN now() END)`,
			id, kind, season, scopes, status, by)
		return err
	}
	if err := review(uuid.New(), "manual", nil, "{admin}", "open", uuid.New()); !subjectlock.IsInactiveAccountReference(err) {
		t.Fatalf("a starter without an account: %v", err)
	}
	for name, err := range map[string]error{
		"a yearly one without its season": review(uuid.New(), "yearly", nil, "{admin}", "opening", nil),
		"a manual one with a season":      review(uuid.New(), "manual", season, "{admin}", "opening", nil),
		"no scope":                        review(uuid.New(), "manual", nil, "{}", "opening", nil),
		"an unknown scope":                review(uuid.New(), "manual", nil, "{admin,board}", "opening", nil),
		"an unknown status":               review(uuid.New(), "manual", nil, "{admin}", "paused", nil),
	} {
		if err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	yearly := uuid.New()
	if err := review(yearly, "yearly", season, "{team_member,role_group,app_assignment,admin}", "closed", nil); err != nil {
		t.Fatal(err)
	}
	if err := review(uuid.New(), "yearly", season, "{admin}", "opening", nil); err == nil || !strings.Contains(err.Error(), "access_reviews_yearly_idx") {
		t.Fatalf("a season's second yearly review: %v", err)
	}
	// One that never opened leaves the season to another.
	if _, err := pool.Exec(ctx, `UPDATE access_reviews SET opened_at = NULL WHERE id = $1`, yearly); err != nil {
		t.Fatal(err)
	}
	if err := review(uuid.New(), "yearly", season, "{admin}", "closed", nil); err != nil {
		t.Fatalf("after one that never opened: %v", err)
	}
	open := uuid.New()
	if err := review(open, "manual", nil, "{team_member,app_assignment}", "open", person); err != nil {
		t.Fatal(err)
	}
	if err := review(uuid.New(), "manual", nil, "{admin}", "opening", nil); err == nil || !strings.Contains(err.Error(), "access_reviews_one_open_idx") {
		t.Fatalf("a second review at a time: %v", err)
	}

	group, member := uuid.New(), uuid.New()
	item := func(scope string, group, path, client, role any, decision, by any) error {
		_, err := pool.Exec(ctx, `INSERT INTO access_review_items (id, review_id, scope, group_id, group_path, client_id, role_name, user_id, decision, decided_by, decided_at)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8::text, $9, CASE WHEN $8::text IS NOT NULL THEN now() END)`,
			open, scope, group, path, client, role, member, decision, by)
		return err
	}
	const path = "/UYELER/ARGE/WEBLAB"
	for name, err := range map[string]error{
		"a membership without its Group":       item("team_member", nil, nil, nil, nil, nil, nil),
		"an assignment without its role":       item("app_assignment", nil, nil, "forms", nil, nil, nil),
		"an assignment with a Group":           item("app_assignment", group, path, "forms", "skyforms:access", nil, nil),
		"an unknown answer":                    item("team_member", group, path, nil, nil, "maybe", person),
		"a reviewer without an answer":         item("team_member", group, path, nil, nil, nil, person),
		"an answer by someone with no account": item("team_member", group, path, nil, nil, "keep", uuid.New()),
	} {
		if err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	for range 2 {
		err := item("team_member", group, path, nil, nil, "keep", person)
		if err != nil && !strings.Contains(err.Error(), "access_review_items_member_idx") {
			t.Fatal(err)
		}
		if err := item("app_assignment", nil, nil, "forms", "skyforms:access", nil, nil); err != nil && !strings.Contains(err.Error(), "access_review_items_assignment_idx") {
			t.Fatal(err)
		}
	}
	var items int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM access_review_items`).Scan(&items); err != nil || items != 2 {
		t.Fatalf("%d items, %v", items, err)
	}

	mail := func(notice string, content string) error {
		_, err := pool.Exec(ctx, `INSERT INTO access_review_mails (id, review_id, notice, recipient_id, content, due_at, next_attempt_at)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, now(), now())`, open, notice, member, content)
		return err
	}
	if err := mail("opened", `{}`); err != nil {
		t.Fatal(err)
	}
	if mail("opened", `{}`) == nil || mail("board", `{}`) == nil || mail("closing", `[]`) == nil {
		t.Fatal("the same mail twice, an unknown notice or no content was stored")
	}

	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down dropped a running review")
	}
	if _, err := pool.Exec(ctx, `UPDATE access_reviews SET status = 'closed', closed_at = now() WHERE id = $1`, open); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	rerun(2)
	rerun(0)
}
