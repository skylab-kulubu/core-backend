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

// The addresses the security notices are found by, and the notices not sent
// yet, go with the account.
func TestAnonymizationRemovesSecurityNoticesAndAddresses(t *testing.T) {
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
		for _, sql := range []string{
			`INSERT INTO account_security_addresses (user_id, primary_email, personal_email_digest) VALUES ($1, 'eski@example.test', '')`,
			`INSERT INTO account_security_notices (id, user_id, change, previous_email, occurred_at)
				VALUES (gen_random_uuid(), $1, 'primary_email_changed', 'eski@example.test', now())`,
		} {
			if _, err := pool.Exec(ctx, sql, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]int{person: 0, other: 2} {
		var left int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM account_security_addresses WHERE user_id = $1)
			+ (SELECT count(*) FROM account_security_notices WHERE user_id = $1)`, id).Scan(&left); err != nil || left != want {
			t.Fatalf("%d rows left, want %d: %v", left, want, err)
		}
	}
}
