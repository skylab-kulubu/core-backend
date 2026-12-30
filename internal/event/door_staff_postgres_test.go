package event_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestCreateRollsBackEventWhenDoorStaffGuardRejects(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	store := event.NewPostgresStore(pool)
	eventID, nobody := uuid.New(), uuid.New()
	_, err := store.Create(ctx, event.Event{
		ID: eventID, Name: "Atomic create", Location: "YTÜ", OwnerTeam: "WEBLAB",
		DoorStaffIDs: []uuid.UUID{nobody},
	})
	var refused *event.DoorStaffError
	if !errors.As(err, &refused) || refused.ID != nobody {
		t.Fatalf("create error = %v, want the person named", err)
	}
	var events, staff int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE id=$1`, eventID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_door_staff WHERE event_id=$1`, eventID).Scan(&staff); err != nil {
		t.Fatal(err)
	}
	if events != 0 || staff != 0 {
		t.Fatalf("rejected create persisted event=%d staff=%d", events, staff)
	}
}

func TestUpdateRollsBackEventAndDoorStaffReplacementWhenGuardRejects(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewPostgresStore(pool)
	staffID := uuid.New()
	if _, _, err := user.NewService(users).Ensure(ctx, staffID, user.Profile{Email: "door-staff@example.test"}); err != nil {
		t.Fatal(err)
	}
	store := event.NewPostgresStore(pool)
	created, err := store.Create(ctx, event.Event{
		Name: "Original", Location: "YTÜ", OwnerTeam: "WEBLAB", DoorStaffIDs: []uuid.UUID{staffID},
	})
	if err != nil {
		t.Fatal(err)
	}
	changed := created
	changed.Name = "Should roll back"
	nobody := uuid.New()
	changed.DoorStaffIDs = []uuid.UUID{staffID, nobody}
	var refused *event.DoorStaffError
	if _, err := store.Update(ctx, changed); !errors.As(err, &refused) || refused.ID != nobody {
		t.Fatalf("update error = %v, want the person named", err)
	}
	after, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != "Original" || len(after.DoorStaffIDs) != 1 || after.DoorStaffIDs[0] != staffID {
		t.Fatalf("rejected update partially committed: %+v", after)
	}
}

// A door staff whose account is being erased stays until the erasure takes
// them off: another change of the Event is written, and the list keeps them.
func TestUpdateKeepsDoorStaffWhoseAccountIsBeingErased(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewPostgresStore(pool)
	leaving, staying, added := uuid.New(), uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]string{leaving: "leaving@example.test", staying: "staying@example.test", added: "added@example.test"} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: email}); err != nil {
			t.Fatal(err)
		}
	}
	store := event.NewPostgresStore(pool)
	created, err := store.Create(ctx, event.Event{
		Name: "Original", Location: "YTÜ", OwnerTeam: "WEBLAB", DoorStaffIDs: []uuid.UUID{leaving, staying},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, leaving); err != nil {
		t.Fatal(err)
	}
	changed := created
	changed.Name = "Renamed"
	changed.DoorStaffIDs = []uuid.UUID{leaving, added}
	updated, err := store.Update(ctx, changed)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Renamed" || len(updated.DoorStaffIDs) != 2 ||
		!slices.Contains(updated.DoorStaffIDs, leaving) || !slices.Contains(updated.DoorStaffIDs, added) {
		t.Fatalf("updated %q %v", updated.Name, updated.DoorStaffIDs)
	}
}
