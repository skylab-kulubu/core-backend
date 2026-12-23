package competition

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// seriesPerson is who an Entrant of a Series is, by their Ticket.
type seriesPerson struct {
	entrant uuid.UUID
	marked  bool
	owner   *uuid.UUID
	email   string
}

func (a *seriesPerson) of(t ticket.Ticket) {
	a.owner, a.email = t.OwnerID, strings.ToLower(strings.TrimSpace(t.GuestEmail))
}

func (a seriesPerson) known() bool { return a.owner != nil || a.email != "" }

func (a seriesPerson) same(b seriesPerson) bool {
	return a.owner != nil && b.owner != nil && *a.owner == *b.owner || a.email != "" && a.email == b.email
}

// seriesPeople are the Entrants of the Series' Competitions, a team as nobody;
// the caller holds mu.
func (s *MemoryStore) seriesPeople(ctx context.Context, seriesID uuid.UUID) ([]seriesPerson, error) {
	out := []seriesPerson{}
	for id, c := range s.competitions {
		if !sameSeries(c.SeriesID, &seriesID) {
			continue
		}
		for _, e := range s.entrants[id] {
			p := seriesPerson{entrant: e.ID, marked: e.NameHiddenInSeries}
			if e.Kind == KindIndividual && len(e.ticketIDs) > 0 {
				t, err := s.tickets.Get(ctx, e.ticketIDs[0])
				if err != nil {
					return nil, err
				}
				p.of(t)
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// hiddenInSeries are the Competition's Entrants whose name its Series hides;
// the caller holds mu.
func (s *MemoryStore) hiddenInSeries(ctx context.Context, competitionID uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, e := range s.entrants[competitionID] {
		if e.NameHiddenInSeries {
			out[e.ID] = true
		}
	}
	c := s.competitions[competitionID]
	if c.SeriesID == nil {
		return out, nil
	}
	people, err := s.seriesPeople(ctx, *c.SeriesID)
	if err != nil {
		return nil, err
	}
	for _, h := range people {
		for _, n := range people {
			if h.marked && h.same(n) {
				out[n.entrant] = true
			}
		}
	}
	return out, nil
}

// hiddenMembers are those of the Tickets, members of a team in the
// Competition, whose name its Series hides by the mark of an Entrant of
// theirs; the caller holds mu.
func (s *MemoryStore) hiddenMembers(ctx context.Context, competitionID uuid.UUID, tickets []uuid.UUID) (map[uuid.UUID]bool, error) {
	c := s.competitions[competitionID]
	if c.SeriesID == nil {
		return nil, nil
	}
	people, err := s.seriesPeople(ctx, *c.SeriesID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	for _, id := range tickets {
		t, err := s.tickets.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		var member seriesPerson
		member.of(t)
		out[id] = slices.ContainsFunc(people, func(p seriesPerson) bool { return p.marked && p.same(member) })
	}
	return out, nil
}

// hideMembers marks the members of the rows' teams whose name the
// Competition's Series hides; the caller holds mu.
func (s *MemoryStore) hideMembers(ctx context.Context, competitionID uuid.UUID, rows []ResultRow) error {
	var tickets []uuid.UUID
	for _, row := range rows {
		for _, m := range row.Members {
			tickets = append(tickets, m.TicketID)
		}
	}
	hidden, err := s.hiddenMembers(ctx, competitionID, tickets)
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].Members = slices.Clone(rows[i].Members)
		for j, m := range rows[i].Members {
			rows[i].Members[j].hiddenInSeries = hidden[m.TicketID]
		}
	}
	return nil
}

// keepSeriesNames marks the Competition's Entrants whose name its Series
// hides; the caller holds mu.
func (s *MemoryStore) keepSeriesNames(ctx context.Context, competitionID uuid.UUID) error {
	hidden, err := s.hiddenInSeries(ctx, competitionID)
	if err != nil {
		return err
	}
	for i, e := range s.entrants[competitionID] {
		s.entrants[competitionID][i].NameHiddenInSeries = hidden[e.ID]
	}
	return nil
}

func (s *MemoryStore) SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.series[in.SeriesID]; !ok {
		return ErrNotFound
	}
	people, err := s.seriesPeople(ctx, in.SeriesID)
	if err != nil {
		return err
	}
	person := []seriesPerson{}
	for _, p := range people {
		if p.entrant == in.EntrantID {
			person = append(person, p)
		}
	}
	if len(person) == 0 {
		return ErrNotFound
	}
	if in.Hidden && !person[0].known() {
		return ErrPersonUnknown
	}
	hidden := person[0].marked
	ids := map[uuid.UUID]bool{in.EntrantID: true}
	for i := 0; i < len(person); i++ {
		for _, p := range people {
			if i == 0 && p.marked && p.same(person[0]) {
				hidden = true
			}
			if !ids[p.entrant] && p.same(person[i]) {
				ids[p.entrant] = true
				person = append(person, p)
			}
		}
	}
	if hidden == in.Hidden {
		return nil
	}
	for _, list := range s.entrants {
		for i := range list {
			if ids[list[i].ID] {
				list[i].NameHiddenInSeries = in.Hidden
			}
		}
	}
	s.record(in.SeriesID, in.kind(), in.By, audit.Data{EntrantID: &in.EntrantID})
	return nil
}
