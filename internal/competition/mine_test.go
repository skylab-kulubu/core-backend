package competition_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// entered is a Competition of a new Event with owner's Ticket in it.
type entered struct {
	event       event.Event
	competition competition.Competition
	ticket      ticket.Ticket
}

func (f fixture) enter(t *testing.T, owner uuid.UUID, ev event.Event, name string, tk ticket.Ticket) entered {
	t.Helper()
	ctx := t.Context()
	ev.Name, ev.Location, ev.OwnerTeam = name, "YTÜ", "AGC"
	ev, err := f.events.Create(ctx, ev)
	if err != nil {
		t.Fatal(err)
	}
	tk.EventID, tk.OwnerID = ev.ID, &owner
	if tk.TicketType == "" {
		tk.TicketType = ticket.Registered
	}
	if tk, err = f.tickets.Create(ctx, tk); err != nil {
		t.Fatal(err)
	}
	return entered{ev, f.compete(t, ev.ID, name, tk.ID), tk}
}

// compete opens a Competition of the Event with the Ticket in it.
func (f fixture) compete(t *testing.T, eventID uuid.UUID, name string, ticketID uuid.UUID) competition.Competition {
	t.Helper()
	c, err := f.svc.Create(t.Context(), ykMember, eventID, competition.CreateInput{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddEntrants(t.Context(), ykMember, c.ID, []uuid.UUID{ticketID}); err != nil {
		t.Fatal(err)
	}
	if c, err = f.svc.Open(t.Context(), ykMember, c.ID); err != nil {
		t.Fatal(err)
	}
	return c
}

// runMine is the person's list in either store: what it shows, in which
// order, and what it leaves out.
func runMine(t *testing.T, f fixture) (authz.Principal, func() []competition.MyCompetition) {
	t.Helper()
	ctx := t.Context()
	me, _, err := f.users.Upsert(ctx, user.User{ID: uuid.New(), Email: "ada@example.test", FirstName: "Ada", LastName: "Lovelace"})
	if err != nil {
		t.Fatal(err)
	}
	p := authz.Principal{ID: me.ID.String()}
	mine := func() []competition.MyCompetition {
		t.Helper()
		list, err := f.svc.Mine(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if list := mine(); list == nil || len(list) != 0 {
		t.Fatalf("nothing entered: %#v, want an empty list", list)
	}

	older := time.Now().UTC().Truncate(time.Second).AddDate(0, 1, 0)
	newer := older.AddDate(0, 1, 0)
	undated := f.enter(t, me.ID, event.Event{}, "Tarihsiz", ticket.Ticket{})
	old := f.enter(t, me.ID, event.Event{StartDate: &older}, "Eski", ticket.Ticket{})
	recent := f.enter(t, me.ID, event.Event{StartDate: &newer}, "Yeni", ticket.Ticket{
		TicketType: ticket.Guest, GuestFirstName: "Ada", GuestLastName: "L", GuestEmail: "ada@example.test",
	})
	second := f.compete(t, recent.event.ID, "Yeni 2", recent.ticket.ID)

	// A score is written; it is nobody's to see but the organizers'.
	entrants, err := f.svc.Entrants(ctx, ykMember, old.competition.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, ykMember, old.competition.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(50.5)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Cancel(ctx, ykMember, undated.competition.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}

	// What is left out.
	draft, err := f.svc.Create(ctx, ykMember, old.event.ID, competition.CreateInput{Name: "Taslak"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddEntrants(ctx, ykMember, draft.ID, []uuid.UUID{old.ticket.ID}); err != nil {
		t.Fatal(err)
	}
	archived := f.compete(t, old.event.ID, "Arşiv", old.ticket.ID)
	if err := f.svc.Archive(ctx, ykMember, archived.ID); err != nil {
		t.Fatal(err)
	}
	f.enter(t, me.ID, event.Event{Status: event.StatusDraft}, "Taslak etkinlik", ticket.Ticket{})
	hidden := f.enter(t, me.ID, event.Event{}, "Arşivli etkinlik", ticket.Ticket{})
	if err := f.events.Archive(ctx, hidden.event.ID, nil); err != nil {
		t.Fatal(err)
	}
	other := f.registered(t, "Grace", "Hopper")
	f.compete(t, f.event.ID, "Başkasının", other.ID)

	list := mine()
	want := []struct {
		competition uuid.UUID
		event       event.Event
		status      competition.Status
	}{
		{second.ID, recent.event, competition.StatusOpen},
		{recent.competition.ID, recent.event, competition.StatusOpen},
		{old.competition.ID, old.event, competition.StatusOpen},
		{undated.competition.ID, undated.event, competition.StatusCancelled},
	}
	if len(list) != len(want) {
		t.Fatalf("listed %d, want %d: %+v", len(list), len(want), list)
	}
	for i, w := range want {
		got := list[i]
		if got.Competition.ID != w.competition || got.Competition.Status != w.status || got.Event.ID != w.event.ID || got.Event.Name != w.event.Name {
			t.Errorf("row %d: %+v, want competition %s of %s", i, got, w.competition, w.event.Name)
		}
		if (got.Event.StartDate == nil) != (w.event.StartDate == nil) ||
			(got.Event.StartDate != nil && !got.Event.StartDate.Equal(*w.event.StartDate)) {
			t.Errorf("row %d starts %v, want %v", i, got.Event.StartDate, w.event.StartDate)
		}
		if got.Entrant.ID == uuid.Nil || got.Entrant.Kind != competition.KindIndividual || got.Entrant.TeamName != nil || got.Result != nil {
			t.Errorf("row %d: entrant %+v result %+v", i, got.Entrant, got.Result)
		}
	}
	if list[2].Entrant.ID != entrants[0].ID {
		t.Errorf("entrant %s, want %s", list[2].Entrant.ID, entrants[0].ID)
	}
	return p, mine
}

func TestServiceMineListsThePersonsOwnCompetitions(t *testing.T) {
	t.Parallel()
	tickets := ticket.NewMemoryStore()
	p, mine := runMine(t, newFixtureWith(t, event.NewMemoryStore(), tickets, user.NewMemoryStore(), memoryStore))
	// A cancelled Ticket enters nothing.
	before := mine()
	held, err := tickets.ListByOwner(t.Context(), uuid.MustParse(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range held {
		if tk.EventID == before[0].Event.ID {
			if _, _, err := tickets.Cancel(t.Context(), tk.ID, ticket.CancelledByHolder, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	if list := mine(); len(list) != len(before)-2 || list[0].Competition.ID != before[2].Competition.ID {
		t.Errorf("after the Ticket's cancellation: %+v", list)
	}
}

func TestServiceMineIsAPersons(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	for name, p := range map[string]authz.Principal{
		"a service account":           {ID: uuid.NewString(), ServiceAccount: true},
		"a product's service account": {ID: uuid.NewString(), Product: authz.ProductForms},
		"nobody":                      {},
	} {
		if _, err := f.svc.Mine(t.Context(), p); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", name, err)
		}
	}
}

// The same list in PostgreSQL, and what only the database can hold: an
// Entrant that left, a cancelled Ticket still in one (the cancellation
// refuses it, the list does not count on that) and a Competition cancelled
// with its Event.
func TestPostgresMine(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	p, mine := runMine(t, f)
	before := mine()
	for _, status := range []string{"withdrawn", "disqualified"} {
		if _, err := pool.Exec(ctx, `UPDATE competition_entrants SET status = $2 WHERE id = $1`, before[0].Entrant.ID, status); err != nil {
			t.Fatal(err)
		}
		if list := mine(); len(list) != len(before)-1 || list[0].Competition.ID != before[1].Competition.ID {
			t.Errorf("%s entrant: %+v", status, list)
		}
	}

	// "Eski" has an open Competition and one that never left its draft.
	if _, err := f.events.Cancel(ctx, before[2].Event.ID, nil, "Salon yok", false); err != nil {
		t.Fatal(err)
	}
	var eski []competition.MyCompetition
	for _, m := range mine() {
		if m.Event.ID == before[2].Event.ID {
			eski = append(eski, m)
		}
	}
	if len(eski) != 1 || eski[0].Competition.ID != before[2].Competition.ID || eski[0].Competition.Status != competition.StatusCancelled {
		t.Errorf("after the Event's cancellation: %+v, want its opened Competition alone, cancelled", eski)
	}

	if _, err := pool.Exec(ctx, `UPDATE tickets SET status = 'cancelled', cancelled_at = now(), cancelled_by = 'operator' WHERE owner_id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if list := mine(); len(list) != 0 {
		t.Errorf("after the Tickets' cancellation: %+v, want none", list)
	}
}
