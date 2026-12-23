package competitor_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// resultsFixture is a mineFixture whose service reads the Competitions too.
type resultsFixture struct {
	mineFixture
	competitions competition.Service
	tickets      ticket.Store
	yk           authz.Principal
}

func (f mineFixture) withCompetitions(competitions competition.Store, tickets ticket.Store, organizer uuid.UUID) resultsFixture {
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	f.svc = competitor.NewService(f.store, f.events, az, competitor.WithCompetitions(competitions))
	return resultsFixture{mineFixture: f, competitions: competition.NewService(competitions, f.events, az), tickets: tickets,
		yk: authz.Principal{ID: organizer.String(), Groups: []string{"/UYELER/YK"}}}
}

// place is one Entrant of a Competition: a person's, a guest's without one.
type place struct {
	owner  *uuid.UUID
	points float64
}

// enter opens and starts a Competition of ev with places scored.
func (f resultsFixture) enter(t *testing.T, ev event.Event, places ...place) (competition.Competition, []competition.Entrant) {
	t.Helper()
	ctx := t.Context()
	time.Sleep(2 * time.Millisecond)
	c, err := f.competitions.Create(ctx, f.yk, ev.ID, competition.CreateInput{Name: "Yarışma"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []uuid.UUID{}
	for _, p := range places {
		tk := ticket.Ticket{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: p.owner}
		if p.owner == nil {
			tk = ticket.Ticket{EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Grace", GuestLastName: "Hopper", GuestEmail: uuid.NewString() + "@example.test"}
		} else if held, err := f.tickets.ListByOwner(ctx, *p.owner); err != nil {
			t.Fatal(err)
		} else {
			for _, h := range held {
				if h.EventID == ev.ID {
					tk = h
				}
			}
		}
		if tk.ID == uuid.Nil {
			if tk, err = f.tickets.Create(ctx, tk); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, tk.ID)
	}
	entrants, err := f.competitions.AddEntrants(ctx, f.yk, c.ID, ids)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range places {
		if _, err := f.competitions.SetScore(ctx, f.yk, c.ID, competition.ScoreInput{EntrantID: entrants[i].ID, Points: scoring.Points(p.points * scoring.Scale)}); err != nil {
			t.Fatal(err)
		}
	}
	return c, entrants
}

func (f resultsFixture) open(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := f.competitions.Open(t.Context(), f.yk, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.competitions.Start(t.Context(), f.yk, id); err != nil {
		t.Fatal(err)
	}
}

func (f resultsFixture) publish(t *testing.T, id uuid.UUID, reason string) time.Time {
	t.Helper()
	preview, err := f.competitions.PreviewResult(t.Context(), f.yk, id)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.competitions.PublishResult(t.Context(), f.yk, id, competition.PublishInput{BasedOn: preview.BasedOn, Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	return result.PublishedAt
}

func TestServiceMineShowsPublishedResults(t *testing.T) {
	t.Parallel()
	f := memoryMine(t)
	tickets, users := ticket.NewMemoryStore(), user.NewMemoryStore()
	if _, _, err := users.Upsert(t.Context(), user.User{ID: f.me, Email: "me@example.test", FirstName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	runMineResults(t, f.withCompetitions(competition.NewMemoryStore(f.events, tickets, users), tickets, uuid.New()))
}

func TestPostgresMineShowsPublishedResults(t *testing.T) {
	f, pool := postgresMine(t)
	organizer := uuid.New()
	if _, _, err := user.NewPostgresStore(pool).Upsert(t.Context(), user.User{ID: organizer, Email: "yk@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	r := f.withCompetitions(competition.NewPostgresStore(pool), ticket.NewPostgresStore(pool), organizer)
	runMineResults(t, r)

	// A team's result is an entry of each of its members.
	ctx, ev := t.Context(), f.event(t, "Takımlı")
	c, entrants := r.enter(t, ev, place{nil, 30})
	r.open(t, c.ID)
	published := r.publish(t, c.ID, "")
	tk, err := r.tickets.Create(ctx, ticket.Ticket{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: &f.me})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE competition_entrants SET kind = 'team', team_name = 'Kedi' WHERE id = $1`, entrants[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO competition_entrant_members (entrant_id, competition_id, ticket_id) VALUES ($1, $2, $3)`, entrants[0].ID, c.ID, tk.ID); err != nil {
		t.Fatal(err)
	}
	r.wantMine(t, "a team's member", f.row(t, entrants[0].ID, ev, "30", true, entrants[0].CreatedAt, published))
}

// Published results are entries of the old shape; an Event's Competitions
// replace its old entries. Nothing is left of it at the end.
func runMineResults(t *testing.T, f resultsFixture) {
	t.Helper()
	ctx := t.Context()
	ownEvent, movedEvent, draftEvent := f.event(t, "Eski"), f.event(t, "Taşınan"), f.event(t, "Taslak yarışmalı")
	old, moved := f.old(t, ownEvent, new(12.5), true), f.old(t, movedEvent, new(99.0), true)
	beside := f.old(t, draftEvent, nil, false)
	oldRow := f.row(t, old.ID, ownEvent, "12.5", true, old.CreatedAt, old.UpdatedAt)
	besideRow := f.row(t, beside.ID, draftEvent, "", false, beside.CreatedAt, beside.UpdatedAt)
	movedRow := f.row(t, moved.ID, movedEvent, "99", true, moved.CreatedAt, moved.UpdatedAt)

	// A draft takes nothing's place; an opened one does, and shows nothing
	// itself until its result is published.
	f.enter(t, draftEvent, place{&f.me, 1})
	c, entrants := f.enter(t, movedEvent, place{&f.me, 50.5}, place{nil, 50.5}, place{nil, 7})
	f.wantMine(t, "drafts", oldRow, movedRow, besideRow)
	f.open(t, c.ID)
	f.wantMine(t, "an open competition", oldRow, besideRow)

	published := f.publish(t, c.ID, "")
	row := func(score string, winner bool) string {
		return f.row(t, entrants[0].ID, movedEvent, score, winner, entrants[0].CreatedAt, published)
	}
	f.wantMine(t, "a shared first place", oldRow, besideRow, row("50.5", true))

	entries, err := f.competitions.Entries(ctx, f.yk, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.EntrantID == entrants[0].ID {
			if _, err := f.competitions.SetScore(ctx, f.yk, c.ID, competition.ScoreInput{EntrantID: e.EntrantID, ReplacesID: &e.ID, Points: 40 * scoring.Scale, Reason: "Yanlış"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.wantMine(t, "a correction not published", oldRow, besideRow, row("50.5", true))
	published = f.publish(t, c.ID, "Puan düzeltildi")
	f.wantMine(t, "the second version", oldRow, besideRow, row("40", false))

	second, more := f.enter(t, movedEvent, place{&f.me, 3})
	f.open(t, second.ID)
	secondAt := f.publish(t, second.ID, "")
	f.wantMine(t, "two competitions of one event", oldRow, besideRow, row("40", false),
		f.row(t, more[0].ID, movedEvent, "3", true, more[0].CreatedAt, secondAt))
	if _, err := f.competitions.Cancel(ctx, f.yk, second.ID, "Geçersiz"); err != nil {
		t.Fatal(err)
	}
	f.wantMine(t, "one cancelled", oldRow, besideRow, row("40", false))

	// Who was taken out is not in the list, by the old record neither.
	for _, out := range []func() (competition.Entrant, error){
		func() (competition.Entrant, error) {
			return f.competitions.Withdraw(ctx, f.yk, c.ID, entrants[0].ID, "Hastalandı")
		},
		func() (competition.Entrant, error) {
			return f.competitions.Disqualify(ctx, f.yk, c.ID, entrants[0].ID, "Kural")
		},
	} {
		if _, err := out(); err != nil {
			t.Fatal(err)
		}
		f.wantMine(t, "taken out", oldRow, besideRow)
	}

	for _, ev := range []event.Event{ownEvent, movedEvent, draftEvent} {
		if err := f.events.Archive(ctx, ev.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
	f.wantMine(t, "the events archived")
}
