package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

func (s *MemoryStore) Awards(_ context.Context, competitionID uuid.UUID) ([]Award, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listAwards(competitionID), nil
}

// listAwards is Awards with mu held. The list and its recipients are the
// caller's own.
func (s *MemoryStore) listAwards(competitionID uuid.UUID) []Award {
	out := append([]Award{}, s.awards[competitionID]...)
	for i := range out {
		a := &out[i]
		a.Recipients = append([]uuid.UUID{}, a.Recipients...)
		a.Published = slices.ContainsFunc(s.results[competitionID], func(r Result) bool {
			return slices.ContainsFunc(r.Rows, func(row ResultRow) bool {
				return slices.ContainsFunc(row.Awards, func(got RowAward) bool { return got.ID == a.ID })
			})
		})
	}
	return out
}

func (s *MemoryStore) ChangeAwards(_ context.Context, competitionID uuid.UUID, by audit.Actor, change AwardChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, scoreStatuses); err != nil {
		return err
	}
	entrants := map[uuid.UUID]string{}
	for _, e := range s.entrants[competitionID] {
		entrants[e.ID] = e.Status
	}
	old := map[uuid.UUID]Award{}
	for _, a := range s.awards[competitionID] {
		old[a.ID] = a
	}
	awards, kind, data, err := change(s.listAwards(competitionID), entrants)
	if err != nil || kind == "" {
		return err
	}
	now := time.Now().UTC()
	for i := range awards {
		a := &awards[i]
		a.Position = i + 1
		was, ok := old[a.ID]
		if !ok {
			a.CreatedAt = now
		}
		if !ok || !a.sameRow(was) {
			a.UpdatedAt = now
		}
	}
	s.awards[competitionID] = awards
	s.record(competitionID, kind, by, data)
	return nil
}
