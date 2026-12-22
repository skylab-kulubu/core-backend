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

// An erased person's waiting invitations end, those sent to their addresses
// too, no invitation names them, and the counts of their addresses go.
func TestAnonymizationErasesTeamInvitations(t *testing.T) {
	ctx := context.Background()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	person, other := uuid.New(), uuid.New()
	address := func(id uuid.UUID) string { return id.String() + "@example.test" }
	for _, id := range []uuid.UUID{person, other} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: address(id)}); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(inviter uuid.UUID, email, status any, accepted any) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO team_invitations
				(id, group_id, group_path, email, inviter_id, status, created_at, expires_at, finished_at, accepted_user_id)
			VALUES ($1, gen_random_uuid(), '/UYELER/ARGE/WEBLAB', $2, $3, $4, now(), now() + interval '14 days',
				CASE WHEN $4 = 'pending' THEN NULL ELSE now() END, $5)`, id, email, inviter, status, accepted); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sent := insert(person, "someone@example.test", "pending", nil)
	received := insert(other, address(person), "pending", nil)
	late := insert(other, address(person), "pending", nil)
	if _, err := pool.Exec(ctx, `UPDATE team_invitations SET created_at = now() - interval '15 days', expires_at = now() - interval '1 minute' WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}
	joined := insert(other, nil, "accepted", person)
	revoked := insert(person, nil, "revoked", nil)
	untouched := insert(other, "someone@example.test", "pending", nil)
	if _, err := pool.Exec(ctx, `INSERT INTO team_invitation_address_counts (email_sha256, day, n)
		SELECT digest, current_date, 1 FROM unnest($1::bytea[]) digest`, [][]byte{user.InvitationCountDigest(address(person)), user.InvitationCountDigest(address(other))}); err != nil {
		t.Fatal(err)
	}

	if _, err := users.RequestDeletion(ctx, person, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := users.AnonymizeAccount(ctx, person, time.Now().UTC(), []string{" " + address(person)}); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		status            string
		email             bool
		inviter, accepted *uuid.UUID
	}
	want := map[uuid.UUID]row{
		sent:      {status: "void"},
		received:  {status: "declined", inviter: &other},
		late:      {status: "expired", inviter: &other},
		joined:    {status: "accepted", inviter: &other},
		revoked:   {status: "revoked"},
		untouched: {status: "pending", email: true, inviter: &other},
	}
	same := func(a, b *uuid.UUID) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	for id, w := range want {
		var got row
		if err := pool.QueryRow(ctx, `SELECT status, email IS NOT NULL, inviter_id, accepted_user_id FROM team_invitations WHERE id = $1`, id).
			Scan(&got.status, &got.email, &got.inviter, &got.accepted); err != nil {
			t.Fatal(err)
		}
		if got.status != w.status || got.email != w.email || !same(got.inviter, w.inviter) || !same(got.accepted, w.accepted) {
			t.Errorf("%+v, want %+v", got, w)
		}
	}
	var counts, others int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE email_sha256 = $1) FROM team_invitation_address_counts`, user.InvitationCountDigest(address(other))).
		Scan(&counts, &others); err != nil || counts != 1 || others != 1 {
		t.Fatalf("%d counts, %d of the other: %v", counts, others, err)
	}
}

// The count of an address is its mailbox's: a "+tag" is left out, nothing
// else is folded.
func TestInvitationCountDigest(t *testing.T) {
	t.Parallel()
	digest := func(address string) string { return string(user.InvitationCountDigest(address)) }
	if digest("ada+skylab+2@example.test") != digest("ada@example.test") {
		t.Error("a tag counts apart")
	}
	for _, other := range []string{"a.da@example.test", "ada@mail.example.test", "+ada@example.test", "adas@example.test"} {
		if digest(other) == digest("ada@example.test") {
			t.Errorf("%s counts as ada", other)
		}
	}
}
