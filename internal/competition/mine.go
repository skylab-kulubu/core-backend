package competition

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// MyCompetition is a Competition one of the caller's Tickets is an active
// Entrant of (GET /v1/competitions/me, docs/mobile-competitions.md). It
// carries no score but a published result's: the table before it, for who may
// see one, is Public.MyLeaderboard's.
type MyCompetition struct {
	Competition MyCompetitionInfo  `json:"competition"`
	Event       MyCompetitionEvent `json:"event"`
	Entrant     MyEntrant          `json:"entrant"`
	// Result is the Entrant's place in the last published result: null until
	// one is published, for an Entrant that is not in it, and once the
	// Competition is cancelled.
	Result *MyResult `json:"result"`
}

// MyCompetitionInfo names the Competition; never a draft. A cancelled one
// does not say why.
type MyCompetitionInfo struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name" example:"AGC 7. Hafta"`
	Status Status    `json:"status" swaggertype:"string" enums:"open,running,closed,cancelled"`
}

// MyCompetitionEvent names the Competition's Event.
type MyCompetitionEvent struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name" example:"AGC Buluşması"`
	StartDate *time.Time `json:"startDate"`
	EndDate   *time.Time `json:"endDate"`
}

// MyEntrant is the Entrant the caller is in; TeamName is null for an
// individual one.
type MyEntrant struct {
	ID       uuid.UUID `json:"id"`
	Kind     string    `json:"kind" enums:"individual,team"`
	TeamName *string   `json:"teamName"`
	// EnteredAt is when the Entrant was made; the old own list
	// (GET /v1/competitors/me) answers it, this one does not.
	EnteredAt time.Time `json:"-"`
}

// MyResult is the Entrant's place in the last published result.
type MyResult struct {
	Rank int `json:"rank" example:"3"`
	// Score is a decimal with at most three places, as text.
	Score string `json:"score" example:"50.5"`
	// Points are Score as a number; the old own list
	// (GET /v1/competitors/me) answers it.
	Points      scoring.Points `json:"-"`
	Entrants    int            `json:"entrants" example:"24"`
	Version     int            `json:"version" example:"1"`
	PublishedAt time.Time      `json:"publishedAt"`
}

// Mine is the caller's own list. Only a person has one: their Tickets say
// which Competitions they are in, so no organizer's right is asked.
func (s *service) Mine(ctx context.Context, p authz.Principal) ([]MyCompetition, error) {
	id, err := ownID(p)
	if err != nil {
		return nil, err
	}
	return s.store.ListByTicketOwner(ctx, id)
}

// ownID is the person p is, ErrForbidden for a service.
func ownID(p authz.Principal) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || id == uuid.Nil || p.ServiceAccount || p.Product != "" {
		return uuid.Nil, ErrForbidden
	}
	return id, nil
}
