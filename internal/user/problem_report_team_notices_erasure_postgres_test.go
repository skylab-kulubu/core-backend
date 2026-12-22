package user_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestAnonymizationRemovesTeamNoticeRecipient(t *testing.T) {
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	if _, _, err := user.NewService(users).Ensure(ctx, person, user.Profile{Email: person.String() + "@example.test"}); err != nil {
		t.Fatal(err)
	}
	notice := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO problem_report_team_notices(id,app,team_group_id,report_count,sealed_at,recipients)
        VALUES ($1,'skyapp',gen_random_uuid(),2,now(),$2)`, notice, []uuid.UUID{person, other}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	var left []uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT recipients FROM problem_report_team_notices WHERE id=$1`, notice).Scan(&left); err != nil || !slices.Equal(left, []uuid.UUID{other}) {
		t.Fatalf("recipients %v: %v", left, err)
	}
}
