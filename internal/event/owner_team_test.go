package event_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// ownerTeams is organizerTeams with what the panel's old list offered as
// an Owner team: a Group under YK and a Leader group.
var ownerTeams = func() fakeTeams {
	teams := fakeTeams{"BASKAN": "/UYELER/YK/BASKAN", "LIDERLER": "/UYELER/ORGANIZASYON/BIZBIZE/LIDERLER"}
	for code, path := range organizerTeams {
		teams[code] = path
	}
	return teams
}()

func ownerTeamSetup(t *testing.T) (*event.MemoryStore, event.Service) {
	t.Helper()
	store := event.NewMemoryStore()
	return store, event.NewServiceWithOptions(store, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: ownerTeams})
}

func wantOwnerTeamRefused(t *testing.T, what string, err error, reason string) {
	t.Helper()
	var refused *event.OwnerTeamError
	if !errors.As(err, &refused) || refused.Reason != reason || !errors.Is(err, event.ErrInvalid) {
		t.Fatalf("%s: %v, want OwnerTeamError %s", what, err, reason)
	}
}

// A new Event's Owner team is a Team's code, stored as its Group is named,
// or none or a Privileged root's name (the club's own Event). A Group under
// a Privileged root, a Leader group, an area, an unknown code and a path
// are refused, as a Co-organizer team is.
func TestCreateChecksTheOwnerTeam(t *testing.T) {
	t.Parallel()
	_, svc := ownerTeamSetup(t)
	ctx := context.Background()
	create := func(owner string) (event.Event, error) {
		return svc.Create(ctx, ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: owner, Status: event.StatusDraft})
	}
	for owner, stored := range map[string]string{"webLAB": "WEBLAB", " GECEKODU ": "GECEKODU", "": "", "yk": "YK", "ADMIN": "ADMIN"} {
		e, err := create(owner)
		if err != nil || e.OwnerTeam != stored {
			t.Fatalf("%q: %q %v, want %q", owner, e.OwnerTeam, err, stored)
		}
	}
	for owner, reason := range map[string]string{
		"BASKAN":               event.OrganizersPrivilegedTeam,
		"LIDERLER":             event.OrganizersUnknownTeam,
		"ARGE":                 event.OrganizersUnknownTeam,
		"NOPE":                 event.OrganizersUnknownTeam,
		"/UYELER/SANAT/ARTLAB": event.OrganizersInvalidCode,
	} {
		_, err := create(owner)
		wantOwnerTeamRefused(t, owner, err, reason)
	}
	// A Leader is refused the Group, not told it may not create there.
	_, err := svc.Create(ctx, ownerLeader, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "BASKAN", Status: event.StatusDraft})
	wantOwnerTeamRefused(t, "a Leader's BASKAN", err, event.OrganizersPrivilegedTeam)
}

// An Event whose stored Owner team the rule refuses now (BASKAN, from the
// old list) stays readable and editable while its Owner team stays; a
// change of Owner team is checked as a new Event's, and so is a copy into
// another team.
func TestUpdateAndCopyCheckOnlyANewOwnerTeam(t *testing.T) {
	t.Parallel()
	store, svc := ownerTeamSetup(t)
	ctx := context.Background()
	old, err := store.Create(ctx, event.Event{ID: uuid.New(), Name: "Seçim", Location: "YTÜ", OwnerTeam: "BASKAN", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Get(ctx, &ykMember, old.ID); err != nil || got.OwnerTeam != "BASKAN" {
		t.Fatalf("read: %q %v", got.OwnerTeam, err)
	}
	old.Name = "Seçim günü"
	updated, err := svc.Update(ctx, ykMember, old.ID, old)
	if err != nil || updated.OwnerTeam != "BASKAN" || updated.Name != "Seçim günü" {
		t.Fatalf("update keeping the Owner team: %+v %v", updated, err)
	}
	updated.OwnerTeam = "LIDERLER"
	_, err = svc.Update(ctx, ykMember, old.ID, updated)
	wantOwnerTeamRefused(t, "a move to LIDERLER", err, event.OrganizersUnknownTeam)
	updated.OwnerTeam = "weblab"
	if moved, err := svc.Update(ctx, ykMember, old.ID, updated); err != nil || moved.OwnerTeam != "WEBLAB" {
		t.Fatalf("a move to WEBLAB: %q %v", moved.OwnerTeam, err)
	}

	start := time.Date(2027, 1, 10, 10, 0, 0, 0, time.UTC)
	_, _, err = svc.Copy(ctx, ykMember, old.ID, event.CopyInput{ID: uuid.New(), Name: "Kopya", StartDate: &start, OwnerTeam: "BASKAN"})
	wantOwnerTeamRefused(t, "a copy into BASKAN", err, event.OrganizersPrivilegedTeam)
	copied, _, err := svc.Copy(ctx, ykMember, old.ID, event.CopyInput{ID: uuid.New(), Name: "Kopya", StartDate: &start, OwnerTeam: "artlab"})
	if err != nil || copied.Event.OwnerTeam != "ARTLAB" {
		t.Fatalf("a copy into ARTLAB: %+v %v", copied, err)
	}
}

// Without the Group tree (no Keycloak behind the service) the Owner team
// is stored as given, as before the check.
func TestOwnerTeamWithoutATree(t *testing.T) {
	t.Parallel()
	svc := event.NewService(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()))
	e, err := svc.Create(context.Background(), ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusDraft})
	if err != nil || e.OwnerTeam != "WEBLAB" {
		t.Fatalf("%q %v", e.OwnerTeam, err)
	}
}
