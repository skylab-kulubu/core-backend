package competition

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func (s *MemoryStore) Past(_ context.Context, competitionID uuid.UUID) (Past, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pastOf(competitionID), nil
}

// pastOf is Past; the caller holds mu.
func (s *MemoryStore) pastOf(competitionID uuid.UUID) Past {
	out := Past{settings: slices.Clone(s.past[competitionID])}
	for _, e := range s.history[competitionID] {
		if e.Kind == audit.EntrantStatus {
			out.statuses = append(out.statuses, pastStatus{entrant: *e.Data.EntrantID, status: e.Data.From, until: e.At})
		}
	}
	return out
}

func (s *MemoryStore) visibleTable(ctx context.Context, slug string, now time.Time) (visibleTable, error) {
	s.mu.Lock()
	var c Competition
	for _, one := range s.competitions {
		if one.Slug == slug && one.ArchivedAt == nil {
			c = s.withSeries(one)
		}
	}
	s.mu.Unlock()
	if c.ID == uuid.Nil {
		return visibleTable{}, ErrNotFound
	}
	ev, err := s.events.Get(ctx, c.EventID)
	if errors.Is(err, event.ErrNotFound) || err == nil && !shownEvent(ev) {
		return visibleTable{}, ErrNotFound
	}
	if err != nil {
		return visibleTable{}, err
	}
	return newVisibleTable(c, PublicEvent{Name: ev.Name, StartsAt: ev.StartDate}, ev.OwnerTeam, now, func() ([]ResultRow, error) {
		result, err := s.Result(ctx, c.ID, c.LatestResult.Version)
		return result.Rows, err
	}, func() (stageLedger, Past, error) {
		entrants, err := s.Entrants(ctx, c.ID)
		if err != nil {
			return stageLedger{}, Past{}, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return stageLedger{
			entrants: entrants, entries: slices.Clone(s.entries[c.ID]), adjustments: slices.Clone(s.adjustments[c.ID]),
		}, s.pastOf(c.ID), nil
	})
}

func (s *MemoryStore) entrantSlug(ctx context.Context, competitionID, owner uuid.UUID) (string, error) {
	s.mu.Lock()
	slug := s.competitions[competitionID].Slug
	var tickets []uuid.UUID
	for _, e := range s.entrants[competitionID] {
		if e.Status == EntrantActive {
			tickets = append(tickets, e.ticketIDs...)
		}
	}
	s.mu.Unlock()
	for _, id := range tickets {
		t, err := s.tickets.Get(ctx, id)
		if err != nil && !errors.Is(err, ticket.ErrNotFound) {
			return "", err
		}
		if err == nil && t.Active() && t.OwnerID != nil && *t.OwnerID == owner {
			return slug, nil
		}
	}
	return "", ErrNotFound
}
