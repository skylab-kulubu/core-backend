package competition

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Publish holds mu from the reading of the ledger to the new version, as the
// database holds the Competition's row.
func (s *MemoryStore) Publish(ctx context.Context, p Publication) (Result, error) {
	version, err := s.publish(ctx, p)
	if err != nil {
		return Result{}, err
	}
	return s.Result(ctx, p.CompetitionID, version)
}

func (s *MemoryStore) publish(ctx context.Context, p Publication) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.get(p.CompetitionID, true)
	if err != nil {
		return 0, err
	}
	if c.ArchivedAt != nil || !allowed(c.Status, publishStatuses) {
		return 0, ErrStatus
	}
	entrants, err := s.named(ctx, s.entrants[c.ID])
	if err != nil {
		return 0, err
	}
	l := stageLedger{entrants: entrants, entries: s.entries[c.ID], adjustments: s.adjustments[c.ID]}
	d, err := l.draft(c, s.hiddenNames(c.ID))
	if err != nil {
		return 0, err
	}
	if err := d.refuse(p, c.LatestResult); err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	version := nextVersion(c.LatestResult)
	s.results[c.ID] = append(s.results[c.ID], Result{
		ResultVersion: ResultVersion{
			ID: uuid.New(), CompetitionID: c.ID, Version: version, StageID: d.stage.ID, Strategy: d.stage.Strategy,
			PublishedAt: now, PublishedBy: p.By.ID, Basis: p.By.Basis, Reason: p.Reason, Entrants: len(d.rows),
		},
		Rows: d.rows,
	})
	if c.Status != StatusClosed {
		s.record(c.ID, audit.Status, p.By, audit.Data{From: string(c.Status), To: string(StatusClosed)})
		c.Status, c.UpdatedAt = StatusClosed, now
	}
	c.LatestResult = &LatestResult{Version: version, PublishedAt: now, standingsHash: d.standingsHash}
	s.competitions[c.ID] = c
	s.record(c.ID, audit.Published, p.By, audit.Data{Version: version, Reason: p.Reason})
	return version, nil
}

func (s *MemoryStore) Results(ctx context.Context, competitionID uuid.UUID) ([]ResultVersion, error) {
	s.mu.Lock()
	out := make([]ResultVersion, 0, len(s.results[competitionID]))
	for _, r := range s.results[competitionID] {
		out = append(out, r.ResultVersion)
	}
	s.mu.Unlock()
	slices.Reverse(out)
	for i := range out {
		if err := s.namePublisher(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *MemoryStore) Result(ctx context.Context, competitionID uuid.UUID, version int) (Result, error) {
	s.mu.Lock()
	list := s.results[competitionID]
	if version < 1 || version > len(list) {
		s.mu.Unlock()
		return Result{}, ErrNotFound
	}
	out := list[version-1]
	out.Rows = append([]ResultRow{}, out.Rows...)
	s.mu.Unlock()
	return out, s.namePublisher(ctx, &out.ResultVersion)
}

func (s *MemoryStore) namePublisher(ctx context.Context, v *ResultVersion) error {
	var u user.User
	if v.PublishedBy != nil {
		var err error
		if u, err = s.users.Get(ctx, *v.PublishedBy); err != nil && !errors.Is(err, user.ErrNotFound) {
			return err
		}
	}
	v.publisher(u.AccountState, u.FirstName, u.LastName)
	return nil
}

func (s *MemoryStore) HideName(_ context.Context, in NameHiding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	published, changed := false, false
	for _, r := range s.results[in.CompetitionID] {
		for i := range r.Rows {
			row := &r.Rows[i]
			if row.EntrantID != in.EntrantID {
				continue
			}
			published = true
			if row.NameState == NameShown {
				row.NameState, changed = NameHidden, true
				row.showName("")
			}
		}
	}
	if !published {
		return ErrNotFound
	}
	if changed {
		s.record(in.CompetitionID, audit.NameHidden, in.By, audit.Data{EntrantID: &in.EntrantID, Reason: in.Reason})
	}
	return nil
}

func (s *MemoryStore) HiddenNames(_ context.Context, competitionID uuid.UUID) ([]uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hiddenNames(competitionID), nil
}

// hiddenNames is HiddenNames for a caller that holds mu.
func (s *MemoryStore) hiddenNames(competitionID uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, r := range s.results[competitionID] {
		for _, row := range r.Rows {
			if row.NameState == NameHidden {
				out = append(out, row.EntrantID)
			}
		}
	}
	return out
}
