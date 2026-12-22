package attendancedisplay_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendancedisplay"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The Postgres store over a real schema: a link is found by its key's
// digest, seen once a minute, revoked once, on its own Event only, and
// forgets who made and revoked it when their account is erased.
func TestPostgresStore(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{Name: "ARTLAB", Location: "YTÜ", OwnerTeam: "YK"})
	if err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	maker := uuid.New()
	if _, _, err := users.Upsert(ctx, user.User{ID: maker, Email: "kapi@example.com", FirstName: "Kapı", LastName: "Görevlisi"}); err != nil {
		t.Fatal(err)
	}
	store := attendancedisplay.NewPostgresStore(pool)
	digest := attendancedisplay.Digest("ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	made, err := store.Insert(ctx, attendancedisplay.Display{
		ID: uuid.New(), EventID: ev.ID, Label: "Oditoryum", TTL: 90 * time.Second, CreatedBy: &maker,
	}, digest)
	if err != nil || made.CreatedAt.IsZero() || made.TTL != 90*time.Second {
		t.Fatalf("insert %+v %v", made, err)
	}
	if _, err := store.Insert(ctx, attendancedisplay.Display{ID: uuid.New(), EventID: ev.ID, Label: "Fuaye", TTL: time.Minute}, digest); err == nil {
		t.Fatal("two links with one key")
	}
	if _, err := store.ByKey(ctx, attendancedisplay.Digest("ZBCDEFGHIJKLMNOPQRSTUVWXYZ")); !errors.Is(err, attendancedisplay.ErrNotFound) {
		t.Fatalf("unknown key: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	seen := func() time.Time {
		t.Helper()
		d, err := store.ByKey(ctx, digest)
		if err != nil || d.ID != made.ID || d.LastSeenAt == nil {
			t.Fatalf("by key %+v %v", d, err)
		}
		return d.LastSeenAt.UTC()
	}
	for _, step := range []struct{ at, want time.Time }{
		{now, now}, {now.Add(59 * time.Second), now}, {now.Add(time.Minute), now.Add(time.Minute)},
	} {
		if err := store.Seen(ctx, made.ID, step.at); err != nil {
			t.Fatal(err)
		}
		if got := seen(); !got.Equal(step.want) {
			t.Fatalf("seen at %s: %s, want %s", step.at, got, step.want)
		}
	}

	if err := store.Revoke(ctx, uuid.New(), made.ID, &maker); !errors.Is(err, attendancedisplay.ErrNotFound) {
		t.Fatalf("revoke through another event: %v", err)
	}
	if err := store.Revoke(ctx, ev.ID, made.ID, &maker); err != nil {
		t.Fatal(err)
	}
	first, err := store.List(ctx, ev.ID)
	if err != nil || len(first) != 1 || first[0].RevokedAt == nil {
		t.Fatalf("list %+v %v", first, err)
	}
	other := uuid.New()
	if err := store.Revoke(ctx, ev.ID, made.ID, &other); err != nil {
		t.Fatal(err)
	}
	var createdBy, revokedBy *uuid.UUID
	var revokedAt time.Time
	read := func() {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT created_by, revoked_by, revoked_at FROM attendance_displays WHERE id = $1`, made.ID).
			Scan(&createdBy, &revokedBy, &revokedAt); err != nil {
			t.Fatal(err)
		}
	}
	if read(); revokedBy == nil || *revokedBy != maker || !revokedAt.Equal(*first[0].RevokedAt) {
		t.Fatalf("the second revocation changed the first: %v %v", revokedBy, revokedAt)
	}

	if _, err := users.RequestDeletion(ctx, maker, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, maker, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	if read(); createdBy != nil || revokedBy != nil {
		t.Fatalf("actors kept after erasure: %v %v", createdBy, revokedBy)
	}
}
