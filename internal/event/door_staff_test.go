package event_test

import (
	"context"
	"encoding/json"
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
	stranger := authz.Principal{ID: "s", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	if _, err := svc.Update(ctx, stranger, created.ID, in("Hack 2", uuid.New())); !errors.Is(err, event.ErrForbidden) || len(opened) != 0 {
		t.Fatalf("another team's Leader: %v, opened %v", err, opened)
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

// The directory answers slowly, and someone else saves another field
// meanwhile: the update that adds the door staff keeps it.
func TestService_OpeningDoorStaffKeepsWhatIsSavedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leader := authz.Principal{ID: "lead", Groups: []string{"/UYELER/ORGANIZASYON/GECEKODU/LIDERLER"}}
	patch := func(body string) event.Patch {
		var p event.Patch
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var svc event.Service
	var id uuid.UUID
	svc = event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{
		OpenAccount: func(ctx context.Context, _ uuid.UUID) error {
			_, err := svc.Patch(ctx, leader, id, patch(`{"location":"Davutpaşa"}`))
			return err
		},
	})
	created, err := svc.Create(ctx, leader, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "GECEKODU"})
	if err != nil {
		t.Fatal(err)
	}
	id = created.ID
	staff := uuid.New()
	updated, err := svc.Patch(ctx, leader, id, patch(`{"doorStaffIds":["`+staff.String()+`"]}`))
	if err != nil || updated.Location != "Davutpaşa" || !slices.Equal(updated.DoorStaffIDs, []uuid.UUID{staff}) {
		t.Fatalf("location %q, staff %v, %v", updated.Location, updated.DoorStaffIDs, err)
	}
}
