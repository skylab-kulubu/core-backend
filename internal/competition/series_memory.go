package competition

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

func cloneSeries(sr Series) Series {
	sr.RankPoints = append([]scoring.Points{}, sr.RankPoints...)
	sr.ScorePresets = append([]scoring.Points{}, sr.ScorePresets...)
	sr.Periods = append([]SeriesPeriod{}, sr.Periods...)
	return sr
}

// seriesSlugTaken reports whether another Series has slug; the caller holds
// mu.
func (s *MemoryStore) seriesSlugTaken(id uuid.UUID, slug string) bool {
	for _, sr := range s.series {
		if sr.ID != id && sr.Slug == slug {
			return true
		}
	}
	return false
}

func (s *MemoryStore) CreateSeries(_ context.Context, sr Series, by audit.Actor) (Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seriesSlugTaken(uuid.Nil, sr.Slug) {
		return Series{}, ErrSeriesSlugTaken
	}
	now := time.Now().UTC()
	sr.ID, sr.CreatedBy, sr.CreatedAt, sr.UpdatedAt = uuid.New(), by.ID, now, now
	s.series[sr.ID] = cloneSeries(sr)
	s.record(sr.ID, audit.Created, by, audit.Data{})
	return cloneSeries(sr), nil
}

func (s *MemoryStore) GetSeries(_ context.Context, id uuid.UUID) (Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sr, ok := s.series[id]
	if !ok {
		return Series{}, ErrNotFound
	}
	return cloneSeries(sr), nil
}

func (s *MemoryStore) ListSeries(_ context.Context, ownerTeam string, visibility lifecycle.Visibility) ([]Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Series{}
	for _, sr := range s.series {
		if (ownerTeam == "" || sr.OwnerTeam == ownerTeam) && visibility.Matches(sr.ArchivedAt != nil) {
			out = append(out, cloneSeries(sr))
		}
	}
	slices.SortFunc(out, func(a, b Series) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID.String(), b.ID.String()))
	})
	return out, nil
}

// changeSeries runs change on a Series that is not archived and records the
// fields it names.
func (s *MemoryStore) changeSeries(id uuid.UUID, by audit.Actor, change func(Series) (Series, []string, error)) (Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.series[id]
	if !ok || old.ArchivedAt != nil {
		return Series{}, ErrNotFound
	}
	sr, fields, err := change(cloneSeries(old))
	if err != nil {
		return Series{}, err
	}
	if s.seriesSlugTaken(id, sr.Slug) {
		return Series{}, ErrSeriesSlugTaken
	}
	if len(fields) > 0 {
		sr.UpdatedAt = time.Now().UTC()
		s.record(id, audit.Updated, by, audit.Data{Fields: fields})
	}
	s.series[id] = cloneSeries(sr)
	return cloneSeries(sr), nil
}

func (s *MemoryStore) UpdateSeries(_ context.Context, id uuid.UUID, in SeriesInput, by audit.Actor) (Series, error) {
	return s.changeSeries(id, by, func(old Series) (Series, []string, error) {
		sr, fields, err := in.apply(old)
		if err != nil || !slices.Contains(fields, "aggregation") {
			return sr, fields, err
		}
		// No Event cancels its Competitions here: one that is does not come back.
		for _, c := range s.competitions {
			if c.seriesAggregation = sr.Aggregation; sameSeries(c.SeriesID, &id) && c.Status != StatusCancelled && c.breaksSeries() {
				return Series{}, nil, ErrSeriesAddsScores
			}
		}
		return sr, fields, nil
	})
}

func (s *MemoryStore) SetSeriesPeriods(_ context.Context, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time, by audit.Actor) (Series, error) {
	return s.changeSeries(id, by, func(sr Series) (Series, []string, error) {
		if basedOn != nil && !basedOn.Equal(sr.UpdatedAt) {
			return sr, nil, ErrSeriesChanged
		}
		if slices.Equal(sr.Periods, periods) {
			return sr, nil, nil
		}
		sr.Periods = periods
		return sr, []string{"periods"}, nil
	})
}

func (s *MemoryStore) ArchiveSeries(_ context.Context, id uuid.UUID, by audit.Actor) error {
	return s.setSeriesArchived(id, true, by)
}

func (s *MemoryStore) RestoreSeries(_ context.Context, id uuid.UUID, by audit.Actor) error {
	return s.setSeriesArchived(id, false, by)
}

func (s *MemoryStore) setSeriesArchived(id uuid.UUID, archived bool, by audit.Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sr, ok := s.series[id]
	if !ok {
		return ErrNotFound
	}
	if (sr.ArchivedAt != nil) == archived {
		return nil
	}
	now := time.Now().UTC()
	sr.UpdatedAt = now
	kind := audit.Restored
	if sr.ArchivedAt, sr.ArchivedBy = nil, nil; archived {
		sr.ArchivedAt, sr.ArchivedBy, kind = &now, by.ID, audit.Archived
	}
	s.series[id] = sr
	s.record(id, kind, by, audit.Data{})
	return nil
}

// SeriesHistory shares the Competitions' map: an id is one's or the other's.
func (s *MemoryStore) SeriesHistory(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error) {
	return s.History(ctx, id)
}

// attach puts the Competition into the Series and records it; the caller
// holds mu.
func (s *MemoryStore) attach(id, seriesID uuid.UUID, by audit.Actor) error {
	sr, ok := s.series[seriesID]
	if !ok || sr.ArchivedAt != nil {
		return ErrSeriesNotFound
	}
	c := s.competitions[id]
	c.SeriesID = &sr.ID
	s.competitions[id] = c
	s.record(id, audit.SeriesAttached, by, audit.Data{SeriesID: &sr.ID})
	return nil
}

func (s *MemoryStore) SetSeries(ctx context.Context, competitionID uuid.UUID, from, seriesID *uuid.UUID, by audit.Actor) (Competition, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.get(competitionID, false)
	if err != nil {
		return Competition{}, err
	}
	if c.Status == StatusCancelled {
		return Competition{}, ErrStatus
	}
	if sameSeries(c.SeriesID, seriesID) {
		return c, nil
	}
	if !sameSeries(c.SeriesID, from) {
		return Competition{}, errSeriesMoved
	}
	if seriesID != nil {
		sr, ok := s.series[*seriesID]
		if !ok || sr.ArchivedAt != nil {
			return Competition{}, ErrSeriesNotFound
		}
		to := c
		if to.seriesAggregation = sr.Aggregation; to.breaksSeries() {
			return Competition{}, ErrSeriesAddsScores
		}
	}
	if old := c.SeriesID; old != nil {
		if err := s.keepSeriesNames(ctx, s.inSeries(*old)...); err != nil {
			return Competition{}, err
		}
		c.SeriesID = nil
		s.competitions[competitionID] = c
		s.record(competitionID, audit.SeriesDetached, by, audit.Data{SeriesID: old})
	}
	if seriesID != nil {
		if err := s.attach(competitionID, *seriesID, by); err != nil {
			return Competition{}, err
		}
		if err := s.keepSeriesNames(ctx, competitionID); err != nil {
			return Competition{}, err
		}
	}
	return s.get(competitionID, false)
}

func (s *MemoryStore) Rounds(ctx context.Context, seriesID uuid.UUID) ([]Round, error) {
	s.mu.Lock()
	var list []Competition
	for _, c := range s.competitions {
		if sameSeries(c.SeriesID, &seriesID) && c.LatestResult != nil && c.ArchivedAt == nil && c.Status != StatusCancelled {
			list = append(list, c)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(list, func(a, b Competition) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := []Round{}
	for _, c := range list {
		ev, err := s.events.Get(ctx, c.EventID)
		if errors.Is(err, event.ErrNotFound) || err == nil && ev.Status != event.StatusPublished {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, Round{CompetitionID: c.ID, EventID: ev.ID, Name: c.Name, StartsAt: ev.StartDate, SeasonID: ev.SeasonID,
			Version: c.LatestResult.Version, PublishedAt: c.LatestResult.PublishedAt, PublicResults: c.PublicResults})
	}
	slices.SortStableFunc(out, func(a, b Round) int {
		switch {
		case a.StartsAt == nil && b.StartsAt == nil:
			return 0
		case a.StartsAt == nil:
			return 1
		case b.StartsAt == nil:
			return -1
		}
		return a.StartsAt.Compare(*b.StartsAt)
	})
	return out, nil
}

func (s *MemoryStore) roundRows(ctx context.Context, rounds []Round) ([][]roundRow, error) {
	out := make([][]roundRow, len(rounds))
	for i, r := range rounds {
		result, err := s.Result(ctx, r.CompetitionID, r.Version)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		entrants := slices.Clone(s.entrants[r.CompetitionID])
		s.mu.Unlock()
		for _, row := range result.Rows {
			var kind, person string
			at := slices.IndexFunc(entrants, func(e memoryEntrant) bool { return e.ID == row.EntrantID })
			if at >= 0 && len(entrants[at].ticketIDs) > 0 {
				t, err := s.tickets.Get(ctx, entrants[at].ticketIDs[0])
				if err != nil {
					return nil, err
				}
				kind = entrants[at].Kind
				person = personKey(kind, row, t.OwnerID, t.GuestEmail)
			}
			out[i] = append(out[i], newRoundRow(row, kind, person))
		}
	}
	return out, nil
}
