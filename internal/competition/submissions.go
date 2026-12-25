package competition

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// What an Entrant hands in for a Stage: links and private files
// (docs/competition-submissions.md). Not the ledger, whose rows are Entries.

// SubmissionStore keeps the Stages' settings.
type SubmissionStore interface {
	// Settings are a Stage's, nil for none; ErrStageNotFound.
	Settings(ctx context.Context, competitionID, stageID uuid.UUID) (*SubmissionSettings, error)
	// SetSettings replaces the ones updated at basedOn, nil for none:
	// ErrStageChanged when there are others, ErrCompetesHere for an Entrant.
	SetSettings(ctx context.Context, competitionID, stageID uuid.UUID, in SubmissionSettings, basedOn *time.Time, by audit.Actor) (SubmissionSettings, error)
}

// SubmissionMedia is what submissions read of Media: the content types their
// purpose takes.
type SubmissionMedia struct {
	Types []string
}

// Submissions are what the Entrants hand in for the Stages.
type Submissions struct {
	competitions *service
	store        SubmissionStore
	media        SubmissionMedia
}

func NewSubmissions(competitions Store, events event.Store, az authz.Authorizer, store SubmissionStore, media SubmissionMedia) *Submissions {
	return &Submissions{competitions: &service{store: competitions, events: events, authz: az}, store: store, media: media}
}
