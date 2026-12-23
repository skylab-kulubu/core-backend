package competitor

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

// Competitions reads the Competitions that take the old record's place
// (competition.Store).
type Competitions interface {
	// ListByTicketOwner is the one reading of which Entrants a person is,
	// alone or in a team.
	ListByTicketOwner(ctx context.Context, owner uuid.UUID) ([]competition.MyCompetition, error)
	ListByEvent(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]competition.Competition, error)
}

// Option sets what NewService does without.
type Option func(*service)

// WithCompetitions adds a person's published Competition results to their own
// list (Mine).
func WithCompetitions(competitions Competitions) Option {
	return func(s *service) { s.competitions = competitions }
}

// withResults is a person's entries, old, with their Competitions' published
// results as entries of the same shape, the first entry first. An Event's
// Competitions replace its old entries: once it has one that left its draft
// the old ones are gone, a result published or not, so that nobody who was
// withdrawn or disqualified is shown by the old record. A cancelled one has
// no result to show and replaces nothing, be it a draft cancelled with its
// Event or one that was open.
func (s *service) withResults(ctx context.Context, userID uuid.UUID, old []Competitor) ([]Competitor, error) {
	if s.competitions == nil {
		return old, nil
	}
	entered, err := s.competitions.ListByTicketOwner(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]Competitor, 0, len(old)+len(entered))
	replaced := map[uuid.UUID]bool{}
	for _, m := range entered {
		if m.Competition.Status != competition.StatusCancelled {
			replaced[m.Event.ID] = true
		}
		if m.Result == nil {
			continue
		}
		out = append(out, Competitor{
			ID: m.Entrant.ID, UserID: userID, EventID: m.Event.ID,
			Score: new(float64(m.Result.Points) / scoring.Scale), IsWinner: m.Result.Rank == 1,
			CreatedAt: m.Entrant.EnteredAt, UpdatedAt: m.Result.PublishedAt,
		})
	}
	for _, c := range old {
		gone, known := replaced[c.EventID]
		if !known {
			list, err := s.competitions.ListByEvent(ctx, c.EventID, lifecycle.CurrentOnly)
			if err != nil {
				return nil, err
			}
			gone = slices.ContainsFunc(list, func(c competition.Competition) bool {
				return c.Status != competition.StatusDraft && c.Status != competition.StatusCancelled
			})
			replaced[c.EventID] = gone
		}
		if !gone {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b Competitor) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}
