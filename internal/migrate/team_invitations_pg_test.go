package migrate_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

func TestTeamInvitationsMigration(t *testing.T) {
	ctx := t.Context()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const version = "20261223130000"
	down := readDown(t, version+"_team_invitations.down.sql")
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
	insert := func(inviter uuid.UUID, email any, status string) error {
		_, err := pool.Exec(ctx, `INSERT INTO team_invitations (id, group_id, group_path, email, inviter_id, status, created_at, expires_at, finished_at)
			VALUES (gen_random_uuid(), $1, '/UYELER/ARGE/WEBLAB', $2, $3, $4, now(), now() + interval '14 days', CASE WHEN $4 = 'pending' THEN NULL ELSE now() END)`,
			group, email, inviter, status)
		return err
	}
	if err := insert(uuid.New(), "a@example.test", "pending"); !subjectlock.IsInactiveAccountReference(err) {
		t.Fatalf("an inviter without an account: %v", err)
	}
	for name, err := range map[string]error{
		"a waiting one without an address": insert(person, nil, "pending"),
		"a finished one with its address":  insert(person, "a@example.test", "revoked"),
		"an unknown status":                insert(person, nil, "lost"),
	} {
		if err == nil {
			t.Errorf("%s was stored", name)
		}
	}
	if err := insert(person, "a@example.test", "pending"); err != nil {
		t.Fatal(err)
	}
	if err := insert(person, "a@example.test", "pending"); err == nil || !strings.Contains(err.Error(), "team_invitations_open_idx") {
		t.Fatalf("a second waiting one: %v", err)
	}
	if err := insert(person, nil, "expired"); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, down); err == nil {
		t.Fatal("down dropped a waiting invitation")
	}
	if _, err := pool.Exec(ctx, `UPDATE team_invitations SET status='void', email=NULL, finished_at=now() WHERE status='pending'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	rerun(1)
	rerun(0)
}
