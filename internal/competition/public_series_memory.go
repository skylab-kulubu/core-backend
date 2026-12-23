package competition

import (
	"context"

	"github.com/google/uuid"
)

func (s *MemoryStore) PublicSeries(_ context.Context, slug string) (Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sr := range s.series {
		if sr.Slug == slug && sr.Public && sr.ArchivedAt == nil {
			return cloneSeries(sr), nil
		}
	}
	return Series{}, ErrNotFound
}

// publicRounds names a Season by its id: the Events in memory do not know its
// name.
func (s *MemoryStore) publicRounds(ctx context.Context, seriesID uuid.UUID) ([]publicRound, error) {
	shown, err := s.publicCompetitions(ctx)
	if err != nil {
		return nil, err
	}
	rounds, err := s.Rounds(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	out := []publicRound{}
	for _, r := range rounds {
		c, ok := shown[r.CompetitionID]
		if !ok {
			continue
		}
		round := publicRound{Round: r, slug: c.Slug}
		if r.SeasonID != nil {
			round.season = &PublicSeason{ID: *r.SeasonID, Name: r.SeasonID.String()}
		}
		out = append(out, round)
	}
	return out, nil
}
