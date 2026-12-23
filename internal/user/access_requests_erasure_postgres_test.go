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

// An erased person's access requests go, and those they decided forget them;
// no mail to the person or about them stays.
func TestAnonymizationErasesAccessRequests(t *testing.T) {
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
	for _, r := range []struct {
		requester uuid.UUID
		status    string
		by        *uuid.UUID
	}{{person, "pending", nil}, {person, "denied", &other}, {other, "approved", &person}, {other, "pending", nil}} {
		if _, err := pool.Exec(ctx, `INSERT INTO access_requests (id, requester_id, group_id, group_path, justification, status, created_at, expires_at, finished_at, decided_by)
			VALUES (gen_random_uuid(), $1, gen_random_uuid(), '/UYELER/ARGE/WEBLAB', CASE WHEN $2 = 'pending' THEN 'neden' END, $2, now(), now() + interval '14 days',
				CASE WHEN $2 = 'pending' THEN NULL ELSE now() END, $3)`, r.requester, r.status, r.by); err != nil {
			t.Fatal(err)
		}
	}
	// To the person about another's request, about their own, and one that
	// has nothing to do with them.
	if _, err := pool.Exec(ctx, `INSERT INTO access_request_mails (id, request_id, recipient_id, notice, occurred_at, next_attempt_at)
		SELECT gen_random_uuid(), id, $1::uuid, 'new', now(), now() FROM access_requests WHERE status = 'pending'
		UNION ALL SELECT gen_random_uuid(), id, $2::uuid, 'reminder', now(), now() FROM access_requests WHERE status = 'pending'`, person, other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO access_request_approvers VALUES ($1, now(), now()), ($2, now(), now())`, person, other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE access_request_mails SET found = ARRAY[$1, $2]::uuid[]`, person, other); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
	}
	var mails, theirs int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE m.recipient_id = $1 AND r.requester_id = $1 AND m.found = ARRAY[$1]::uuid[])
		FROM access_request_mails m JOIN access_requests r ON r.id = m.request_id`, other).Scan(&mails, &theirs); err != nil || mails != 1 || theirs != 1 {
		t.Fatalf("%d mails left, %d the other's own: %v", mails, theirs, err)
	}
	var turns, theirTurn int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE recipient_id = $1) FROM access_request_approvers`, other).
		Scan(&turns, &theirTurn); err != nil || turns != 1 || theirTurn != 1 {
		t.Fatalf("%d turns left, %d the other's: %v", turns, theirTurn, err)
	}
	var left, others, waiting, named int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE requester_id = $1), count(justification), count(decided_by) FROM access_requests`, other).
		Scan(&left, &others, &waiting, &named); err != nil || left != 2 || others != 2 || waiting != 1 || named != 0 {
		t.Fatalf("%d left, %d of the other, %d waiting, %d with a decider: %v", left, others, waiting, named, err)
	}
}
