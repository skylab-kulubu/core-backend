package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// stage is the Competition's Stage with its own list of Items, and its index;
// the caller holds mu.
func (s *MemoryStore) stage(competitionID, stageID uuid.UUID) (Stage, int, error) {
	stages := s.competitions[competitionID].Stages
	at := slices.IndexFunc(stages, func(st Stage) bool { return st.ID == stageID })
	if at < 0 {
		return Stage{}, 0, ErrStageNotFound
	}
	st := stages[at]
	st.items = append([]Item{}, st.items...)
	return st, at, nil
}

// takesScores is the database's check of the same name; the caller holds mu.
func (s *MemoryStore) takesScores(competitionID, stageID uuid.UUID) (Stage, error) {
	st, _, err := s.stage(competitionID, stageID)
	if err == nil && st.Strategy != scoring.SourceManual {
		err = ErrStageNotManual
	}
	return st, err
}

func (s *MemoryStore) Items(_ context.Context, competitionID, stageID uuid.UUID) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, _, err := s.stage(competitionID, stageID)
	return st.items, err
}

func (s *MemoryStore) ChangeStage(_ context.Context, competitionID, stageID uuid.UUID, by audit.Actor, change StageChange) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, scoreStatuses); err != nil {
		return err
	}
	st, at, err := s.stage(competitionID, stageID)
	if err != nil {
		return err
	}
	old, before := slices.Clone(st.items), st
	before.items = old
	c := cloneCompetition(s.competitions[competitionID])
	changed, err := change(cloneCompetition(c), &st, stageLedger{entries: slices.Clone(s.entries[competitionID])})
	if err != nil || len(changed) == 0 {
		return err
	}
	now := time.Now().UTC()
	st.UpdatedAt = now
	for i := range st.items {
		item := &st.items[i]
		item.Position = i + 1
		was := itemIndex(old, item.ID)
		if was < 0 {
			item.CreatedAt = now
		}
		if was < 0 || !item.sameRow(old[was]) {
			item.UpdatedAt = now
		}
	}
	if keepsPast(before, st, s.entries[competitionID]) {
		s.past[competitionID] = append(s.past[competitionID], pastStage{stage: before, until: now})
	}
	c.Stages[at] = st
	s.competitions[competitionID] = c
	for _, data := range changed {
		s.record(competitionID, audit.Updated, by, data)
	}
	return nil
}

func (s *MemoryStore) AddVerdict(_ context.Context, w VerdictWrite) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.competitions[w.CompetitionID]
	if !ok || c.ArchivedAt != nil {
		return Entry{}, ErrNotFound
	}
	rows := s.entries[w.CompetitionID]
	if w.RequestHash != "" {
		var written []Entry
		for _, row := range rows {
			if row.RequestHash == w.RequestHash && row.RecordedBy != nil && *row.RecordedBy == *w.Actor {
				written = append(written, row)
			}
		}
		if prior, found, err := w.prior(written); err != nil || found {
			return prior, err
		}
	}
	if err := s.takesWrite(w.CompetitionID, scoreStatuses); err != nil {
		return Entry{}, err
	}
	if !slices.ContainsFunc(s.entrants[w.CompetitionID], func(e memoryEntrant) bool {
		return e.ID == w.EntrantID && e.Status == EntrantActive
	}) {
		return Entry{}, ErrUnknownEntrant
	}
	st, _, err := s.stage(w.CompetitionID, w.StageID)
	if err != nil {
		return Entry{}, err
	}
	if err := w.check(c.Status, st); err != nil {
		return Entry{}, err
	}
	if w.RestoresID != nil && isBack(rows, *w.RestoresID) {
		return Entry{}, ErrConflict
	}
	entry := Entry{
		ID: uuid.New(), CompetitionID: w.CompetitionID, StageID: w.StageID, EntrantID: w.EntrantID,
		Source: scoring.SourceManual, ItemID: &w.ItemID, Verdict: w.Verdict, Subtasks: w.Subtasks, OccurredAt: w.OccurredAt, RecordedAt: time.Now().UTC(),
		RecordedBy: w.Actor, Basis: w.Basis, RestoresID: w.RestoresID, RestoreReason: w.Reason, RequestHash: w.RequestHash,
	}
	s.entries[w.CompetitionID] = append(rows, entry)
	return entry, nil
}
