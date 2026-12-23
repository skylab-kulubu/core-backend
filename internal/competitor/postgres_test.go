package competitor_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The store writes without the service's existence check, so every refusal
// here comes from the database's UNIQUE (user_id, event_id).
func TestPostgresDuplicateEntryIsCompetitorExists(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := pool.QueryRow(ctx, `
		SELECT conname FROM pg_constraint
		WHERE conrelid = 'competitors'::regclass AND contype = 'u'`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if key != "competitors_user_id_event_id_key" {
		t.Fatalf("unique constraint = %q", key)
	}
	users := user.NewService(user.NewPostgresStore(pool))
	person := func(email string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if _, _, err := users.Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ada, grace := person("ada@example.test"), person("grace@example.test")
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{
		Name: "Duplicate entry", Location: "YTÜ", OwnerTeam: "WEBLAB",
	})
	if err != nil {
		t.Fatal(err)
	}
	store := competitor.NewPostgresStore(pool)
	wantExists := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, competitor.ErrConflict) || !errors.Is(err, competitor.ErrCompetitorExists) {
			t.Fatalf("%s: %v, want ErrCompetitorExists", what, err)
		}
	}

	// Concurrent first entries of the same pair: one lands.
	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = store.Create(ctx, competitor.Competitor{UserID: ada, EventID: ev.ID})
		}()
	}
	wg.Wait()
	landed := 0
	for _, err := range errs {
		if err == nil {
			landed++
			continue
		}
		wantExists("concurrent create", err)
	}
	if landed != 1 {
		t.Fatalf("%d of %d concurrent creates landed", landed, writers)
	}

	// A withdrawn entry still holds the pair.
	entries, err := store.ListByEvent(ctx, ev.ID)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v %v", entries, err)
	}
	first := entries[0]
	if err := store.Withdraw(ctx, first.ID, nil); err != nil {
		t.Fatal(err)
	}
	_, err = store.Create(ctx, competitor.Competitor{UserID: ada, EventID: ev.ID})
	wantExists("create over a withdrawn entry", err)
	if err := store.Reinstate(ctx, first.ID, nil); err != nil {
		t.Fatal(err)
	}

	// Moving another entry onto the pair.
	other, err := store.Create(ctx, competitor.Competitor{UserID: grace, EventID: ev.ID})
	if err != nil {
		t.Fatal(err)
	}
	other.UserID = ada
	_, err = store.Update(ctx, other)
	wantExists("update onto a taken pair", err)
	if got, err := store.Get(ctx, other.ID); err != nil || got.UserID != grace {
		t.Fatalf("entry after refusal: %+v %v", got, err)
	}
}
