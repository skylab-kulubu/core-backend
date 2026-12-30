package ticket_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The door finds a name typed with or without the Turkish letters, a
// member's and a guest's; an e-mail only as it is written.
func TestDoorSearchFoldsTurkishNames(t *testing.T) {
	t.Parallel()
	events, users := event.NewMemoryStore(), user.NewMemoryStore()
	checkDoorSearchFolds(t, ticket.NewMemoryStore(), events, users)
}

func TestPostgresDoorSearchFoldsTurkishNames(t *testing.T) {
	e := newResendEnv(t)
	checkDoorSearchFolds(t, e.store, e.events, e.users)
}

func checkDoorSearchFolds(t *testing.T, tickets ticket.Store, events event.Store, users user.Store) {
	t.Helper()
	ctx := context.Background()
	staff := uuid.New()
	member := uuid.New()
	for _, u := range []user.User{
		{ID: staff, Email: "kapi@example.test", FirstName: "Kapı", LastName: "Görevlisi"},
		{ID: member, Email: "ay@example.test", FirstName: "Ayşe", LastName: "Yılmaz"},
	} {
		if _, _, err := users.Upsert(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := events.Create(ctx, event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", DoorStaffIDs: []uuid.UUID{staff}})
	if err != nil {
		t.Fatal(err)
	}
	day := seedDay(t, events, ev.ID, "Gün 1")
	sess := seedSession(t, events, day.ID, "Açılış")
	for _, tk := range []ticket.Ticket{
		{TicketType: ticket.Registered, OwnerID: &member},
		{TicketType: ticket.Guest, GuestFirstName: "İrem", GuestLastName: "IŞIK", GuestEmail: "ir@example.test"},
		{TicketType: ticket.Guest, GuestFirstName: "Can", GuestLastName: "Acar", GuestEmail: "isilti@example.test"},
		{TicketType: ticket.Guest, GuestFirstName: "Işıl", GuestLastName: "Er", GuestEmail: "er1@example.test"},
		{TicketType: ticket.Guest, GuestFirstName: "Isil", GuestLastName: "Er", GuestEmail: "er2@example.test"},
	} {
		tk.EventID = ev.ID
		if _, err := tickets.Create(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	svc := ticket.NewService(tickets, events, authz.NewAuthorizer(authz.DefaultPolicy()), users)
	door := authz.Principal{ID: staff.String()}

	for query, want := range map[string][]string{
		"ayse yilmaz": {"ay@example.test"},
		"AYŞE YILMAZ": {"ay@example.test"},
		"yılm":        {"ay@example.test"},
		"irem isik":   {"ir@example.test"},
		"ışık":        {"ir@example.test"},
		"ışıl":        {"er1@example.test", "er2@example.test"},
		// An e-mail is matched as it is written, in any case.
		"ISILTI@":      {"isilti@example.test"},
		"ışıltı":       {},
		"\u0307\u0307": {},
	} {
		found, err := svc.SearchDoorAttendees(ctx, door, ev.ID, query)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(found))
		for _, one := range found {
			got = append(got, one.Email)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%q found %v, want %v", query, got, want)
		}
	}

	for query, want := range map[string]string{
		"ayse yilmaz":      "Ayşe Yılmaz",
		"İrem Işık":        "İrem IŞIK",
		"ER1@example.test": "Işıl Er",
	} {
		in, err := svc.ResolveAndCheckIn(ctx, door, sess.ID, ticket.DoorCheckInTarget{Query: query})
		if err != nil || in.PersonName != want {
			t.Errorf("check-in %q: %q %v, want %q", query, in.PersonName, err, want)
		}
	}
	// Two people the folded name fits: the door asks, it picks nobody.
	if _, err := svc.ResolveAndCheckIn(ctx, door, sess.ID, ticket.DoorCheckInTarget{Query: "isil er"}); !errors.Is(err, ticket.ErrAmbiguous) {
		t.Errorf("two people of one folded name: %v", err)
	}
	if _, err := svc.ResolveAndCheckIn(ctx, door, sess.ID, ticket.DoorCheckInTarget{Query: "ışıltı@example.test"}); !errors.Is(err, ticket.ErrNotFound) {
		t.Errorf("an e-mail typed with other letters: %v", err)
	}
}
