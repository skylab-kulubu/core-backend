package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// A Competition's staff goes with the account (docs/competitions.md
// "Staff"), taken back or not; the assignments the erased account made or
// took back stay, without who did.
func TestAnonymizationRemovesTheCompetitionStaff(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{person: "staff@example.test", other: "other@example.test"} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
	}
	event, competition := uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'AGC', 'YTÜ', 'AGC')`, event)
	exec(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'AGC Hafta 1')`, competition, event)
	for _, row := range []struct {
		who, by uuid.UUID
		revoked bool
	}{{person, other, true}, {person, other, false}, {other, person, true}, {other, person, false}} {
		exec(`INSERT INTO competition_staff (id, competition_id, user_id, granted_by, revoked_at, revoked_by)
			VALUES (gen_random_uuid(), $1, $2, $3::uuid, CASE WHEN $4 THEN now() END, CASE WHEN $4 THEN $3::uuid END)`, competition, row.who, row.by, row.revoked)
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	var rows, theirs, byThem int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE user_id = $1),
		count(*) FILTER (WHERE granted_by = $1 OR revoked_by = $1) FROM competition_staff`, person).Scan(&rows, &theirs, &byThem); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || theirs != 0 || byThem != 0 {
		t.Fatalf("rows %d, the person's %d, by the person %d", rows, theirs, byThem)
	}
}
