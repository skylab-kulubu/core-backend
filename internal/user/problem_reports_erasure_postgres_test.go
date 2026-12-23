package user_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestAnonymizationErasesProblemReports(t *testing.T) {
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{person, other} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: id.String() + "@example.test"}); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(reporter, responder uuid.UUID) error {
		_, err := pool.Exec(ctx, `INSERT INTO problem_reports
   (id,reporter_id,team_group_id,app,kind,description,answer,answered_by,status)
   VALUES(gen_random_uuid(),$1,gen_random_uuid(),'skyapp','bug','An example report','fixed',$2,'closed')`, reporter, responder)
		return err
	}
	if err := insert(person, other); err != nil {
		t.Fatal(err)
	}
	if err := insert(other, person); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if !subjectlock.IsInactiveAccountReference(insert(person, other)) || !subjectlock.IsInactiveAccountReference(insert(other, person)) {
		t.Fatal("inactive subject attached")
	}
	for range 2 {
		if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	var total, kept int
	if err := pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE reporter_id=$1 AND answered_by IS NULL AND answer='fixed') FROM problem_reports`, other).Scan(&total, &kept); err != nil || total != 1 || kept != 1 {
		t.Fatalf("total %d, retained %d, error %v", total, kept, err)
	}
	if !subjectlock.IsInactiveAccountReference(insert(person, other)) {
		t.Fatal("recreated report after erasure")
	}
}
