package competition

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// A name hidden in a Series (docs/competitions.md "A hidden name"): a person
// objects once, and no public result of the Series shows their name, neither
// the ones there are nor the ones to come, on their own or in a team. The
// published rows keep the name, so it can be shown again and the organizers go
// on seeing it.
//
// The mark is on a Ticket in a Competition. It holds for every Ticket of the
// same person in the Series (personKey's rule), marked or not: that is read
// each time, so nothing about the person is stored for it. A publication and
// a change of Series mark the person's Ticket there too, and a Competition that
// leaves marks theirs in the ones that stay: the name stays hidden when the
// Ticket first marked has lost its person, or its Competition has left.

// SeriesNameChange hides the name of a person in a Series, or shows it again.
type SeriesNameChange struct {
	SeriesID  uuid.UUID
	EntrantID uuid.UUID
	// TicketID is the member's of a team; nil for the Entrant's own person.
	TicketID *uuid.UUID
	Hidden   bool
	By       audit.Actor
}

func (in SeriesNameChange) kind() audit.Kind {
	if in.Hidden {
		return audit.NameHidden
	}
	return audit.NameShown
}

func (in SeriesNameChange) data() audit.Data {
	return audit.Data{EntrantID: &in.EntrantID, TicketID: in.TicketID}
}

// person is whose name the change is of, by the Tickets in the Entrant's
// places; nil when there is nobody to show again: a team without a ticketId.
func (in SeriesNameChange) person(kind string, tickets []uuid.UUID, people []seriesPerson) (*seriesPerson, error) {
	at := 0
	switch {
	case in.TicketID != nil:
		if at = slices.Index(tickets, *in.TicketID); at < 0 {
			return nil, ErrNotFound
		}
	case kind != KindIndividual || len(tickets) == 0:
		if in.Hidden {
			return nil, ErrPersonUnknown
		}
		return nil, nil
	}
	of := slices.IndexFunc(people, func(p seriesPerson) bool { return p.ticket == tickets[at] })
	if of < 0 {
		return nil, ErrNotFound
	}
	if in.Hidden && !people[of].known() {
		return nil, ErrPersonUnknown
	}
	return &people[of], nil
}

// publicName is a name as anyone may see it.
func publicName(displayName, nameState string, hiddenInSeries bool) string {
	if hiddenInSeries && nameState == NameShown {
		return HiddenDisplayName
	}
	return displayName
}

// place is a Ticket in an Entrant: one who is in it now, or was in the team
// when a version was published.
type place struct{ entrant, ticket uuid.UUID }

// hiddenNames are the places whose name a Series hides.
type hiddenNames struct {
	// people are the individual Entrants with their Ticket, members the
	// places in teams.
	people  map[uuid.UUID]uuid.UUID
	members map[place]bool
}

func (h *hiddenNames) add(at place, member bool) {
	if h.members == nil {
		h.people, h.members = map[uuid.UUID]uuid.UUID{}, map[place]bool{}
	}
	if member {
		h.members[at] = true
	} else {
		h.people[at.entrant] = at.ticket
	}
}

// person reports whether the name of the individual Entrant itself is hidden;
// never a team's.
func (h hiddenNames) person(entrant uuid.UUID) bool {
	_, ok := h.people[entrant]
	return ok
}

func (h hiddenNames) has(at place) bool {
	ticket, ok := h.people[at.entrant]
	return ok && ticket == at.ticket || h.members[at]
}

// places are the Entrants and, at the same index, the Tickets.
func (h hiddenNames) places() (entrants, tickets []uuid.UUID) {
	for entrant, ticket := range h.people {
		entrants, tickets = append(entrants, entrant), append(tickets, ticket)
	}
	for at := range h.members {
		entrants, tickets = append(entrants, at.entrant), append(tickets, at.ticket)
	}
	return entrants, tickets
}

// markRows writes what is hidden on a result's rows, whose Members are the
// caller's to change.
func (h hiddenNames) markRows(rows []ResultRow) {
	for i := range rows {
		row := &rows[i]
		row.NameHiddenInSeries = h.person(row.EntrantID)
		for j := range row.Members {
			row.Members[j].NameHiddenInSeries = h.members[place{row.EntrantID, row.Members[j].TicketID}]
		}
	}
}

func (h hiddenNames) markEntrants(entrants []Entrant) {
	for i := range entrants {
		e := &entrants[i]
		e.NameHiddenInSeries = h.person(e.ID)
		for j := range e.Members {
			e.Members[j].NameHiddenInSeries = h.members[place{e.ID, e.Members[j].TicketID}]
		}
	}
}

// seriesPerson is who a Ticket of a Series is of.
type seriesPerson struct {
	ticket uuid.UUID
	owner  *uuid.UUID
	email  string
}

func newSeriesPerson(ticket uuid.UUID, owner *uuid.UUID, guestEmail string) seriesPerson {
	return seriesPerson{ticket: ticket, owner: owner, email: strings.ToLower(strings.TrimSpace(guestEmail))}
}

func (a seriesPerson) known() bool { return a.owner != nil || a.email != "" }

func (a seriesPerson) same(b seriesPerson) bool {
	return a.owner != nil && b.owner != nil && *a.owner == *b.owner || a.email != "" && a.email == b.email
}

// ticketsOf are the Tickets of one's person among people, one's own first. A
// guest's Ticket linked to an account joins the two, so they are found by each
// other's, not by one's alone.
func ticketsOf(one seriesPerson, people []seriesPerson) []uuid.UUID {
	found := []seriesPerson{one}
	seen := map[uuid.UUID]bool{one.ticket: true}
	for i := 0; i < len(found); i++ {
		for _, p := range people {
			if !seen[p.ticket] && p.same(found[i]) {
				seen[p.ticket] = true
				found = append(found, p)
			}
		}
	}
	out := make([]uuid.UUID, len(found))
	for i, p := range found {
		out[i] = p.ticket
	}
	return out
}

func (s *service) HideSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, ticketID *uuid.UUID) error {
	return s.setSeriesName(ctx, p, SeriesNameChange{SeriesID: seriesID, EntrantID: entrantID, TicketID: ticketID, Hidden: true})
}

func (s *service) ShowSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, ticketID *uuid.UUID) error {
	return s.setSeriesName(ctx, p, SeriesNameChange{SeriesID: seriesID, EntrantID: entrantID, TicketID: ticketID})
}

// setSeriesName is the organizers' own (Delete), as hiding a name in one
// result is: never a member's through the Team's setting. An objection does
// not wait for an archived Series to come back.
func (s *service) setSeriesName(ctx context.Context, p authz.Principal, in SeriesNameChange) error {
	sr, err := s.loadSeries(ctx, p, in.SeriesID, authz.Delete, true)
	if err != nil {
		return err
	}
	in.SeriesID, in.By = sr.ID, s.seriesActor(p, sr)
	return s.store.SetSeriesNameHidden(ctx, in)
}
