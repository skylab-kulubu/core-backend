package competition

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

// placesOf are the Competition's places, true for a team's member; the caller
// holds mu.
func (s *MemoryStore) placesOf(competitionID uuid.UUID) map[place]bool {
	out := map[place]bool{}
	for _, e := range s.entrants[competitionID] {
		for _, id := range e.ticketIDs {
			out[place{e.ID, id}] = e.Kind == KindTeam
		}
	}
	for _, r := range s.results[competitionID] {
		for _, row := range r.Rows {
			for _, m := range row.Members {
				out[place{row.EntrantID, m.TicketID}] = true
			}
		}
	}
	return out
}

func (s *MemoryStore) personOf(ctx context.Context, ticketID uuid.UUID) (seriesPerson, error) {
	t, err := s.tickets.Get(ctx, ticketID)
	return newSeriesPerson(ticketID, t.OwnerID, t.GuestEmail), err
}

// inSeries are the Series' Competitions; the caller holds mu.
func (s *MemoryStore) inSeries(seriesID uuid.UUID) []uuid.UUID {
	out := []uuid.UUID{}
	for id, c := range s.competitions {
		if sameSeries(c.SeriesID, &seriesID) {
			out = append(out, id)
		}
	}
	return out
}

// hiddenInSeries is PostgresStore's; the caller holds mu.
func (s *MemoryStore) hiddenInSeries(ctx context.Context, competitionID uuid.UUID) (hiddenNames, error) {
	marked := []seriesPerson{}
	if c := s.competitions[competitionID]; c.SeriesID != nil {
		for _, id := range s.inSeries(*c.SeriesID) {
			for _, ticketID := range s.hiddenInRounds[id] {
				p, err := s.personOf(ctx, ticketID)
				if err != nil {
					return hiddenNames{}, err
				}
				marked = append(marked, p)
			}
		}
	}
	var out hiddenNames
	for at, member := range s.placesOf(competitionID) {
		p, err := s.personOf(ctx, at.ticket)
		if err != nil {
			return hiddenNames{}, err
		}
		if slices.Contains(s.hiddenInRounds[competitionID], at.ticket) || slices.ContainsFunc(marked, p.same) {
			out.add(at, member)
		}
	}
	return out, nil
}

// markInRound marks the Ticket in the Competition, and reports whether it was
// not; the caller holds mu.
func (s *MemoryStore) markInRound(competitionID, ticketID uuid.UUID) bool {
	if slices.Contains(s.hiddenInRounds[competitionID], ticketID) {
		return false
	}
	s.hiddenInRounds[competitionID] = append(s.hiddenInRounds[competitionID], ticketID)
	return true
}

// keepSeriesNames is PostgresStore's; the caller holds mu.
func (s *MemoryStore) keepSeriesNames(ctx context.Context, competitions ...uuid.UUID) error {
	// All are read before any is marked: a new mark would hide more.
	hidden := map[uuid.UUID][]uuid.UUID{}
	for _, id := range competitions {
		names, err := s.hiddenInSeries(ctx, id)
		if err != nil {
			return err
		}
		_, hidden[id] = names.places()
	}
	for id, tickets := range hidden {
		for _, ticketID := range tickets {
			s.markInRound(id, ticketID)
		}
	}
	return nil
}

func (s *MemoryStore) SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.series[in.SeriesID]; !ok {
		return ErrNotFound
	}
	competitions := s.inSeries(in.SeriesID)
	var of uuid.UUID
	var kind string
	var tickets []uuid.UUID
	people, seen := []seriesPerson{}, map[uuid.UUID]bool{}
	for _, id := range competitions {
		for _, e := range s.entrants[id] {
			if e.ID == in.EntrantID {
				of, kind = id, e.Kind
			}
		}
		found := slices.Clone(s.hiddenInRounds[id])
		for at := range s.placesOf(id) {
			found = append(found, at.ticket)
			if at.entrant == in.EntrantID {
				tickets = append(tickets, at.ticket)
			}
		}
		for _, ticketID := range found {
			if seen[ticketID] {
				continue
			}
			seen[ticketID] = true
			p, err := s.personOf(ctx, ticketID)
			if err != nil {
				return err
			}
			people = append(people, p)
		}
	}
	if kind == "" {
		return ErrNotFound
	}
	one, err := in.person(kind, tickets, people)
	if err != nil || one == nil {
		return err
	}
	if !in.Hidden {
		hidden, err := s.hiddenInSeries(ctx, of)
		if err != nil || !hidden.has(place{in.EntrantID, one.ticket}) {
			return err
		}
	}
	theirs, marked := ticketsOf(*one, people), false
	for _, id := range competitions {
		if !in.Hidden {
			s.hiddenInRounds[id] = slices.DeleteFunc(s.hiddenInRounds[id], func(t uuid.UUID) bool { return slices.Contains(theirs, t) })
			continue
		}
		for at := range s.placesOf(id) {
			if slices.Contains(theirs, at.ticket) {
				marked = s.markInRound(id, at.ticket) || marked
			}
		}
	}
	if in.Hidden && !marked {
		return nil
	}
	s.record(in.SeriesID, in.kind(), in.By, in.data())
	return nil
}
