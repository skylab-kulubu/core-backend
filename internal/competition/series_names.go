package competition

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// A name hidden in a Series (docs/competitions.md "A hidden name"): a person
// objects once, and no public result of the Series shows their name, neither
// the ones there are nor the ones to come. The published rows keep the name, so
// it can be shown again and the organizers go on seeing it.
//
// The mark is the Entrant's. It holds for every Entrant of the same person in
// the Series, by their Ticket (personKey's rule), marked or not: that is read
// each time, so nothing about the person is stored for it. A publication and
// a change of Series mark the person's Entrant there too: the name stays
// hidden when the Ticket first marked has lost its person, or the Competition
// has left the Series.

// SeriesNameChange hides the name of an Entrant's person in a Series, or shows
// it again.
type SeriesNameChange struct {
	SeriesID  uuid.UUID
	EntrantID uuid.UUID
	Hidden    bool
	By        audit.Actor
}

func (in SeriesNameChange) kind() audit.Kind {
	if in.Hidden {
		return audit.NameHidden
	}
	return audit.NameShown
}

// publicName is a name as anyone may see it.
func publicName(displayName, nameState string, hiddenInSeries bool) string {
	if hiddenInSeries && nameState == NameShown {
		return HiddenDisplayName
	}
	return displayName
}

func (s *service) HideSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID) error {
	return s.setSeriesName(ctx, p, seriesID, entrantID, true)
}

func (s *service) ShowSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID) error {
	return s.setSeriesName(ctx, p, seriesID, entrantID, false)
}

// setSeriesName is the organizers' own (Delete), as hiding a name in one
// result is: never a member's through the Team's setting. An objection does
// not wait for an archived Series to come back.
func (s *service) setSeriesName(ctx context.Context, p authz.Principal, seriesID, entrantID uuid.UUID, hidden bool) error {
	sr, err := s.loadSeries(ctx, p, seriesID, authz.Delete, true)
	if err != nil {
		return err
	}
	return s.store.SetSeriesNameHidden(ctx, SeriesNameChange{SeriesID: sr.ID, EntrantID: entrantID, Hidden: hidden, By: s.seriesActor(p, sr)})
}
