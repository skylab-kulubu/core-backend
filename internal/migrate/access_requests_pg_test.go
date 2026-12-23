package migrate_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

func TestAccessRequestsMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version = "20261223200000"
	down := readDown(t, version+"_access_requests.down.sql")
	rerun := func(want int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version=`+version); err != nil {
			t.Fatal(err)
		}
		r, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(r.Applied) != want || !recorded(t, pool, version) {
			t.Fatalf("wanted %d applications: %+v, %v", want, r, err)
		}
	}
	rerun(0)

	person, group := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email, first_name, last_name) VALUES ($1, 'person@example.test', 'A', 'B')`, person); err != nil {
		t.Fatal(err)
	}
	insert := func(requester uuid.UUID, justification any, status string, by any) error {
		_, err := pool.Exec(ctx, `INSERT INTO access_requests (id, requester_id, group_id, group_path, justification, status, created_at, expires_at, finished_at, decided_by)
			VALUES (gen_random_uuid(), $1, $2, '/UYELER/ARGE/WEBLAB', $3, $4, now(), now() + interval '14 days', CASE WHEN $4 = 'pending' THEN NULL ELSE now() END, $5)`,
			requester, group, justification, status, by)
		return err
	}
	for name, err := range map[string]error{
		"a person without an account":          insert(uuid.New(), nil, "pending", nil),
		"a decision by one without an account": insert(person, nil, "denied", uuid.New()),
	} {
		if !subjectlock.IsInactiveAccountReference(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"a finished one with its justification": insert(person, "neden", "denied", person),
		"a waiting one somebody decided":        insert(person, nil, "pending", person),
		"a long justification":                  insert(person, strings.Repeat("ğ", 501), "pending", nil),
		"an unknown status":                     insert(person, nil, "lost", nil),
	} {
		if err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if err := insert(person, strings.Repeat("ğ", 500), "pending", nil); err != nil {
		t.Fatal(err)
	}
	if err := insert(person, nil, "pending", nil); err == nil || !strings.Contains(err.Error(), "access_requests_open_idx") {
		t.Fatalf("a second waiting one: %v", err)
	}
	if err := insert(person, nil, "approved", person); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down dropped a waiting request")
	}
	if _, err := pool.Exec(ctx, `UPDATE access_requests SET status='void', justification=NULL, finished_at=now() WHERE status='pending'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	rerun(1)
	rerun(0)
}
