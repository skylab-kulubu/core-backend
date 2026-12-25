package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

func (s *MemoryStore) Advancements(_ context.Context, competitionID uuid.UUID) ([]Advancement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Advancement{}, s.advancements[competitionID]...), nil
}

// ChangeStages holds mu from the reading of the ledger to the write, as the
// database holds the Competition's row.
func (s *MemoryStore) ChangeStages(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change StagesChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	shown, err := s.get(competitionID, false)
	if err != nil {
		return err
	}
	entrants, err := s.named(ctx, s.entrants[competitionID])
	if err != nil {
		return err
	}
	l := stageLedger{entrants: entrants, entries: s.entries[competitionID], adjustments: s.adjustments[competitionID], awards: s.awards[competitionID]}
	w, err := change(shown, l, slices.Clone(s.advancements[competitionID]))
	if err != nil || w.Kind == "" {
		return err
	}
	now := time.Now().UTC()
	c := cloneCompetition(s.competitions[competitionID])
	if st := w.Add; st != nil {
		for _, other := range s.competitions {
			if _, err := other.stageAt(st.ID); err == nil {
				return ErrConflict
			}
		}
		added := *st
		added.CreatedAt, added.UpdatedAt = now, now
		c.Stages = append(c.Stages, added)
	}
	if w.Archive != nil {
		c.Stages = slices.DeleteFunc(c.Stages, func(st Stage) bool { return st.ID == *w.Archive })
		for i := range c.Stages {
			c.Stages[i].Position = i + 1
		}
	}
	if w.Composite != nil {
		if c.Composite = w.Composite; w.Composite.Kind == scoring.LastStage {
			c.Composite = nil
		}
		for i := range c.Stages {
			c.Stages[i].Weight = nil
			if weight, ok := w.Weights[c.Stages[i].ID]; ok {
				c.Stages[i].Weight = &weight
			}
		}
		c.UpdatedAt = now
	}
	list := slices.Clone(s.advancements[competitionID])
	if w.Revoke != nil {
		at := slices.IndexFunc(list, func(a Advancement) bool { return a.ID == w.Revoke.ID })
		list[at] = *w.Revoke
		list[at].RevokedAt = &now
	}
	if w.Advance != nil {
		made := *w.Advance
		made.RecordedAt = now
		list = append([]Advancement{made}, list...)
	}
	s.advancements[competitionID] = list
	for i := range c.Stages {
		st := &c.Stages[i]
		st.advanced = advancedTo(st.ID, list, time.Time{})
		st.into = slices.DeleteFunc(slices.Clone(list), func(a Advancement) bool { return a.ToStageID != st.ID })
	}
	s.competitions[competitionID] = c
	s.record(competitionID, w.Kind, by, w.Data)
	return nil
}
