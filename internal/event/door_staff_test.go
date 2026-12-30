package event_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// A new door staff's account is opened before the Event is written; who was
// on the list already is not looked at again, and a caller who may not assign
// opens nobody's.
func TestService_NewDoorStaffAccountIsOpened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nobody, first, second := uuid.New(), uuid.New(), uuid.New()
	var opened []uuid.UUID
	var down bool
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{
		OpenAccount: func(_ context.Context, id uuid.UUID) error {
			if down {
				return ownerteam.ErrUnavailable
			}
			if id == nobody {
				return event.ErrNoAccount
			}
			opened = append(opened, id)
			return nil
		},
	})
	leader := authz.Principal{ID: "lead", Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU/LIDERLER"}}
	member := authz.Principal{ID: "m", Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU"}}
	in := func(name string, staff ...uuid.UUID) event.Event {
		return event.Event{Name: name, Location: "YTÜ", OwnerTeam: "GECEKODU", DoorStaffIDs: staff}
	}
	created, err := svc.Create(ctx, leader, in("Hack", first))
	if err != nil || !slices.Equal(opened, []uuid.UUID{first}) {
		t.Fatalf("create: %v, opened %v", err, opened)
	}
	opened = nil
	if _, err := svc.Update(ctx, leader, created.ID, in("Hack", first, second)); err != nil || !slices.Equal(opened, []uuid.UUID{second}) {
		t.Fatalf("update: %v, opened %v", err, opened)
	}
	opened = nil
	if _, err := svc.Update(ctx, member, created.ID, in("Hack 2", uuid.New())); err != nil || len(opened) != 0 {
		t.Fatalf("a member's update: %v, opened %v", err, opened)
	}
	var refused *event.DoorStaffError
	if _, err := svc.Update(ctx, leader, created.ID, in("Hack 3", first, nobody)); !errors.As(err, &refused) || refused.ID != nobody {
		t.Fatalf("nobody's account: %v", err)
	}
	down = true
	if _, err := svc.Update(ctx, leader, created.ID, in("Hack 3", first, uuid.New())); !errors.Is(err, ownerteam.ErrUnavailable) {
		t.Fatalf("the directory down: %v", err)
	}
	kept, err := svc.Get(ctx, &leader, created.ID)
	if err != nil || kept.Name != "Hack 2" || len(kept.DoorStaffIDs) != 2 {
		t.Fatalf("a refused update wrote: %+v %v", kept, err)
	}
}
