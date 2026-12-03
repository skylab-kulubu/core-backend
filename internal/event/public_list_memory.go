package event

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// publicMatch reports whether e is in a public read of team and season, as
// publicSQL and publicFilters decide it.
func publicMatch(e Event, team string, season *uuid.UUID) bool {
	if e.ArchivedAt != nil || !publicStatus(e.Status) {
		return false
	}
	if team = strings.TrimSpace(team); team != "" && e.OwnerTeam != team && !slices.Contains(PublicCoOrganizerTeams(e), team) {
		return false
	}
	if season != nil && (e.SeasonID == nil || *e.SeasonID != *season) {
		return false
	}
	return true
}

func (s *MemoryStore) ListPast(_ context.Context, q PastQuery) ([]Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]Event, 0)
	for _, e := range s.byID {
		if !publicMatch(e, q.Team, q.SeasonID) || !e.EndedAt(now) {
			continue
		}
		if !q.Before.IsZero() && !pastBefore(q.Before.At, q.Before.ID, pastAt(e), e.ID) {
			continue
		}
		out = append(out, s.listed(e))
	}
	slices.SortFunc(out, func(a, b Event) int {
		if pastBefore(pastAt(a), a.ID, pastAt(b), b.ID) {
			return -1
		}
		return 1
	})
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (s *MemoryStore) ListCalendar(_ context.Context, q CalendarQuery, limit int) ([]Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	since := now.Add(-CalendarPastWindow)
	var coming, ended []Event
	for _, e := range s.byID {
		if !publicMatch(e, q.Team, q.SeasonID) || e.StartDate == nil || e.EndedAt(since) {
			continue
		}
		if e.EndedAt(now) {
			ended = append(ended, s.listed(e))
		} else {
			coming = append(coming, s.listed(e))
		}
	}
	// The cut as the database's: the Events not ended, the nearest first,
	// then the ended ones, the latest first.
	sortCalendar(coming)
	slices.SortFunc(ended, func(a, b Event) int {
		if c := b.StartDate.Compare(*a.StartDate); c != 0 {
			return c
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})
	out := append(coming, ended...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	sortCalendar(out)
	return out, nil
}
