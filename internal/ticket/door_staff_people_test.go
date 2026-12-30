package ticket_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// GET /v1/events/{eventId}/door-staff: the door staff in the order of doorStaffIds with
// the name, the e-mail and the picture's key, to who may assign them (the Owner team's
// Leader, YK); an erased account by "Silinmiş kullanıcı" and no e-mail or picture, an
// account core has no row of by its id alone. A member is refused, an
// Event that does not exist is not found.
func TestService_ListDoorStaffNamesThemForWhoAssigns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events := event.NewMemoryStore()
	users := user.NewMemoryStore()
	svc := ticket.NewService(ticket.NewMemoryStore(), events, authz.NewAuthorizer(authz.DefaultPolicy()), users)
	named, erased, unknown := uuid.New(), uuid.New(), uuid.New()
	seedUser(t, users, named)
	if _, err := users.UpdateProfile(ctx, named, func(u *user.User) error {
		u.FirstName, u.LastName, u.ProfilePictureURL = "Ada", "Lovelace", "profiles/ada.webp"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := user.NewService(users).Ensure(ctx, erased, user.Profile{
		Email: "grace@example.com", FirstName: "Grace", LastName: "Hopper",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(ctx, erased, nil); err != nil {
		t.Fatal(err)
	}
	ev, err := events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", DoorStaffIDs: []uuid.UUID{unknown, named, erased}})
	if err != nil {
		t.Fatal(err)
	}

	for _, who := range []authz.Principal{
		{ID: "lead", Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}},
		yk,
	} {
		staff, err := svc.ListDoorStaff(ctx, who, ev.ID)
		if err != nil {
			t.Fatalf("%s: %v", who.ID, err)
		}
		if len(staff) != 3 || staff[0].ID != unknown || staff[0].Name != "" || staff[0].Email != "" || staff[0].Status != "" {
			t.Fatalf("%s: %+v", who.ID, staff)
		}
		if got := staff[1]; got.ID != named || got.Name != "Ada Lovelace" || got.Email != "ada@example.com" || got.Status != user.ReadStatusActive ||
			got.ProfilePictureURL != "profiles/ada.webp" {
			t.Errorf("%s: named %+v", who.ID, got)
		}
		if got := staff[2]; got.ID != erased || got.Name != user.DeletedDisplayName || got.Status == user.ReadStatusActive ||
			got.Email != "" || got.ProfilePictureURL != "" {
			t.Errorf("%s: erased %+v", who.ID, got)
		}
	}
	member := authz.Principal{ID: "member", Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	if _, err := svc.ListDoorStaff(ctx, member, ev.ID); !errors.Is(err, ticket.ErrForbidden) {
		t.Errorf("a member: %v", err)
	}
	if _, err := svc.ListDoorStaff(ctx, member, uuid.New()); !errors.Is(err, ticket.ErrNotFound) {
		t.Errorf("no Event: %v", err)
	}
}
