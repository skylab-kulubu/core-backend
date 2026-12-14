package event_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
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

// unreadTeams is a Group tree that could not be read.
type unreadTeams struct{}

func (unreadTeams) TeamPath(string) (string, bool) { return "", false }
func (unreadTeams) SubTeams(string) []string       { return nil }
func (unreadTeams) Readable() bool                 { return false }

// A Group tree that cannot be read is not "no such team": a new Owner team
// and a Co-organizer team are ErrTeamsUnavailable (503), the club's names
// still pass, and an Event whose Owner team stays is still saved.
func TestOwnerAndCoOrganizerTeamsWithAnUnreadableTree(t *testing.T) {
	t.Parallel()
	store := event.NewMemoryStore()
	svc := event.NewServiceWithOptions(store, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: unreadTeams{}, CoOrganizersWrite: true})
	ctx := context.Background()
	_, err := svc.Create(ctx, ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusDraft})
	if !errors.Is(err, event.ErrTeamsUnavailable) || !errors.Is(err, ownerteam.ErrUnavailable) {
		t.Fatalf("create: %v", err)
	}
	club, err := svc.Create(ctx, ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "YK", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	club.Name = "Hack 2"
	if _, err := svc.Update(ctx, ykMember, club.ID, club); err != nil {
		t.Fatalf("update keeping YK: %v", err)
	}
	_, err = svc.SetOrganizers(ctx, ykMember, club.ID, event.OrganizersInput{Teams: []event.OrganizerTeamInput{{Code: "WEBLAB"}}})
	if !errors.Is(err, event.ErrTeamsUnavailable) {
		t.Fatalf("co-organizers: %v", err)
	}
}

// flakyTeams is a tree whose read failed and whose next read passes: its
// TeamPath came from the failed read, Readable from the next, and LookUp
// gives the one read's answer (identity.TeamTree between FailureTTL's end
// and a new read).
type flakyTeams struct{ unreadTeams }

func (flakyTeams) Readable() bool { return true }
func (flakyTeams) LookUp(string) (string, bool, bool) {
	return "", false, false
}

// A Co-organizer team is checked from one read of the tree, as the Owner
// team is: a read that failed is 503, not "no such team", even when the
// tree reads again before the check could ask whether it was readable.
func TestCoOrganizerTeamFromOneRead(t *testing.T) {
	t.Parallel()
	svc := event.NewServiceWithOptions(event.NewMemoryStore(), authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{Teams: flakyTeams{}, CoOrganizersWrite: true})
	ctx := context.Background()
	club, err := svc.Create(ctx, ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "YK", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.SetOrganizers(ctx, ykMember, club.ID, event.OrganizersInput{Teams: []event.OrganizerTeamInput{{Code: "WEBLAB"}}})
	if !errors.Is(err, event.ErrTeamsUnavailable) {
		t.Fatalf("co-organizers: %v, want ErrTeamsUnavailable", err)
	}
	_, err = svc.Create(ctx, ykMember, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", Status: event.StatusDraft})
	if !errors.Is(err, event.ErrTeamsUnavailable) {
		t.Fatalf("owner team: %v, want ErrTeamsUnavailable", err)
	}
}

// A copy is a new Event: into its source's own Owner team too it follows
// the rule, so a source of a Group the rule refuses now is copied into a
// Team, not into that Group.
func TestCopyIntoTheSourcesTeamChecksIt(t *testing.T) {
	t.Parallel()
	store, svc := ownerTeamSetup(t)
	ctx := context.Background()
	old, err := store.Create(ctx, event.Event{ID: uuid.New(), Name: "Seçim", Location: "YTÜ", OwnerTeam: "BASKAN", Status: event.StatusPublished})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2027, 1, 10, 10, 0, 0, 0, time.UTC)
	_, _, err = svc.Copy(ctx, ykMember, old.ID, event.CopyInput{ID: uuid.New(), Name: "Kopya", StartDate: &start})
	wantOwnerTeamRefused(t, "a copy into its own BASKAN", err, event.OrganizersPrivilegedTeam)
	webEvent := createEvent(t, svc, "WEBLAB", event.StatusPublished)
	if copied, _, err := svc.Copy(ctx, ykMember, webEvent.ID, event.CopyInput{ID: uuid.New(), Name: "Kopya", StartDate: &start}); err != nil || copied.Event.OwnerTeam != "WEBLAB" {
		t.Fatalf("a copy into its own WEBLAB: %+v %v", copied, err)
	}
}
