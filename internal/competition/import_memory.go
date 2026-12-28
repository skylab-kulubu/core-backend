package competition

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

func (s *MemoryStore) Imports(_ context.Context, competitionID uuid.UUID) ([]Import, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.importsOf(competitionID), nil
}

// importsOf are the Competition's imports with their live rows counted; the
// caller holds mu.
func (s *MemoryStore) importsOf(competitionID uuid.UUID) []Import {
	out := append([]Import{}, s.imports[competitionID]...)
	for i := range out {
		for _, row := range s.entries[competitionID] {
			if row.ImportID != nil && *row.ImportID == out[i].ID && row.RevokedAt == nil {
				out[i].Live++
			}
		}
	}
	return out
}

func (s *MemoryStore) AddImport(ctx context.Context, w ImportWrite) (Import, error) {
	id := w.Import.CompetitionID
	// Before the lock, which it takes itself: a test writes no two at once.
	entrants, err := s.Entrants(ctx, id)
	if err != nil {
		return Import{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.competitions[id]
	if !ok || c.ArchivedAt != nil {
		return Import{}, ErrNotFound
	}
	state := ImportState{Status: c.Status, Entrants: entrants, Ledger: slices.Clone(s.entries[id]), Imports: s.importsOf(id)}
	if prior, found, err := w.priorImport(state.Imports); err != nil || found {
		return prior, err
	}
	if err := s.takesWrite(id, scoreStatuses); err != nil {
		return Import{}, err
	}
	if state.Stage, _, err = s.stage(id, w.Import.StageID); err != nil {
		return Import{}, err
	}
	rows, results, err := w.Plan(state)
	if err != nil {
		return Import{}, err
	}
	out := w.Import
	out.RecordedAt, out.Rows, out.Written = time.Now().UTC(), results, len(rows)
	for _, row := range rows {
		row.ID, row.CompetitionID, row.Source, row.ImportID = uuid.New(), id, scoring.SourceImport(out.ID), &out.ID
		row.RecordedAt, row.RecordedBy, row.Basis = out.RecordedAt, out.RecordedBy, out.Basis
		s.entries[id] = append(s.entries[id], row)
	}
	s.imports[id] = append([]Import{out}, s.imports[id]...)
	s.record(id, audit.ResultsImported, w.By, audit.Data{ImportID: &out.ID, StageID: &out.StageID, Rows: out.Written})
	out.Live = out.Written
	return out, nil
}

func (s *MemoryStore) RevertImport(_ context.Context, competitionID, importID uuid.UUID, by audit.Actor, reason string) (Import, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.takesWrite(competitionID, scoreStatuses); err != nil {
		return Import{}, err
	}
	at := slices.IndexFunc(s.imports[competitionID], func(i Import) bool { return i.ID == importID })
	if at < 0 {
		return Import{}, ErrImportNotFound
	}
	made := &s.imports[competitionID][at]
	if made.RevertedAt != nil {
		return Import{}, ErrImportReverted
	}
	now, n := time.Now().UTC(), 0
	made.RevertedAt, made.RevertedBy, made.RevertReason, made.RevertedBasis = &now, by.ID, reason, by.Basis
	for i := range s.entries[competitionID] {
		row := &s.entries[competitionID][i]
		if row.ImportID != nil && *row.ImportID == importID && row.RevokedAt == nil {
			row.RevokedAt, row.RevokedBy, row.RevokeReason, row.RevokedBasis = &now, by.ID, reason, by.Basis
			n++
		}
	}
	s.record(competitionID, audit.ImportReverted, by, audit.Data{ImportID: &importID, StageID: &made.StageID, Rows: n, Reason: reason})
	return *made, nil
}
