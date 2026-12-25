package competition

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

// What an Entrant hands in for a Stage: links and private files
// (docs/competition-submissions.md). Not the ledger, whose rows are Entries.

// How many links one submission may hold, and how many versions an Entrant
// may send for a Stage.
const (
	MaxSubmissionLinks     = 5
	MaxSubmissionLinkRunes = 500
	MaxSubmissionVersions  = 20
)

// What became of a submission, by an organizer.
const (
	SubmissionPending      = "pending"
	SubmissionAccepted     = "accepted"
	SubmissionRejected     = "rejected"
	SubmissionHidden       = "hidden"
	SubmissionDisqualified = "disqualified"
)

// SubmittedByEntrant is a version one of the Entrant's own people sent,
// SubmittedByOrganizer one an organizer sent for them.
const (
	SubmittedByEntrant   = "entrant"
	SubmittedByOrganizer = "organizer"
)

const (
	ErrSubmissionEmpty InvalidReason = "submission_empty"
	ErrTooManyLinks    InvalidReason = "submission_too_many_links"
	ErrLinkInvalid     InvalidReason = "submission_link_invalid"
	ErrLinksNotTaken   InvalidReason = "submission_links_not_taken"
)

// SubmitRefusal is why an Entrant may not hand in now, as the API's code.
type SubmitRefusal string

func (r SubmitRefusal) Error() string { return "competition: submission refused: " + string(r) }

const (
	RefusedStatus       SubmitRefusal = "competition_status"
	RefusedNotTaken     SubmitRefusal = "submissions_not_taken"
	RefusedNotOpen      SubmitRefusal = "submission_not_open"
	RefusedClosed       SubmitRefusal = "submission_closed"
	RefusedDisqualified SubmitRefusal = "submission_disqualified"
	RefusedLimit        SubmitRefusal = "submission_limit"
)

// submitStatuses are those in which an Entrant hands in.
var submitStatuses = []Status{StatusOpen, StatusRunning}

// refusal is why an Entrant whose last version is last, nil for none, may not
// hand in at now; "" when it may.
func (s *SubmissionSettings) refusal(status Status, last *StageSubmission, now time.Time) SubmitRefusal {
	switch {
	case !allowed(status, submitStatuses):
		return RefusedStatus
	case s == nil:
		return RefusedNotTaken
	case s.OpensAt != nil && now.Before(*s.OpensAt):
		return RefusedNotOpen
	case !now.Before(s.ClosesAt):
		return RefusedClosed
	case last != nil && last.Status == SubmissionDisqualified:
		return RefusedDisqualified
	case last != nil && last.Version >= MaxSubmissionVersions:
		return RefusedLimit
	}
	return ""
}

// take refuses what the Stage does not take of w.
func (s *SubmissionSettings) take(w SubmissionWrite) error {
	if len(w.Links) > 0 && !s.AcceptsLinks {
		return ErrLinksNotTaken
	}
	return nil
}

// StageSubmission is one version of what an Entrant handed in for a Stage;
// the last one counts.
type StageSubmission struct {
	ID        uuid.UUID `json:"id"`
	EntrantID uuid.UUID `json:"entrantId"`
	Version   int       `json:"version" example:"1"`
	Links     []string  `json:"links"`
	// SubmittedAs is entrant, or organizer when one sent it for them; Late
	// that it came after the close, as only an organizer's may.
	SubmittedAs string    `json:"submittedAs" enums:"entrant,organizer"`
	SubmittedAt time.Time `json:"submittedAt"`
	Late        bool      `json:"late"`
	Status      string    `json:"status" enums:"pending,accepted,rejected,hidden,disqualified"`
	// StatusReason and StatusAt are the last decision's; absent before one.
	StatusReason string     `json:"statusReason,omitempty"`
	StatusAt     *time.Time `json:"statusAt,omitempty"`
	// ContentRemoved is a version whose content is gone, with the
	// account that sent them or with time.
	ContentRemoved bool `json:"contentRemoved"`

	submittedBy *uuid.UUID
}

// same is whether w is what sub already is: sent again by whoever sent it,
// their answer lost.
func (sub StageSubmission) same(w SubmissionWrite) bool {
	return sub.SubmittedAs == SubmittedByEntrant && sub.submittedBy != nil && *sub.submittedBy == w.Person && slices.Equal(sub.Links, w.Links)
}

// MySubmissions is a Stage as an Entrant's person sees it.
type MySubmissions struct {
	EntrantID uuid.UUID `json:"entrantId"`
	// Settings are null when the Stage takes nothing.
	Settings  *SubmissionSettings `json:"settings"`
	CanSubmit bool                `json:"canSubmit"`
	// SubmitRefusal is why not, the code a submission would be refused with.
	SubmitRefusal SubmitRefusal `json:"submitRefusal,omitempty" enums:"competition_status,submissions_not_taken,submission_not_open,submission_closed,submission_disqualified,submission_limit"`
	VersionsLeft  int           `json:"versionsLeft" example:"20"`
	// Submissions are the Entrant's versions, the last one first.
	Submissions []StageSubmission `json:"submissions"`
}

// SubmissionInput is what an Entrant hands in.
type SubmissionInput struct {
	Links []string `json:"links"`
}

// SubmissionWrite is a checked SubmissionInput the store writes for the
// person's Entrant.
type SubmissionWrite struct {
	CompetitionID uuid.UUID
	StageID       uuid.UUID
	Person        uuid.UUID
	Links         []string
}

func (in SubmissionInput) checkedLinks() ([]string, error) {
	links := []string{}
	for _, link := range in.Links {
		link = strings.TrimSpace(link)
		if !validLink(link) {
			return nil, ErrLinkInvalid
		}
		links = append(links, link)
	}
	switch {
	case len(links) == 0:
		return nil, ErrSubmissionEmpty
	case len(links) > MaxSubmissionLinks:
		return nil, ErrTooManyLinks
	}
	return links, nil
}

// validLink is an https address with a host. Core never opens it: it is text
// the organizers follow themselves.
func validLink(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > MaxSubmissionLinkRunes ||
		strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

// SubmissionStore keeps the Stages' settings and what was handed in. Its
// reads and writes for a person answer ErrNotFound for whoever is not in the
// Stage as an active Entrant with their own active Ticket, as for a Stage that
// does not exist.
type SubmissionStore interface {
	// Settings are a Stage's, nil for none; ErrStageNotFound.
	Settings(ctx context.Context, competitionID, stageID uuid.UUID) (*SubmissionSettings, error)
	// SetSettings replaces the ones updated at basedOn, nil for none:
	// ErrStageChanged when there are others, ErrCompetesHere for an Entrant.
	SetSettings(ctx context.Context, competitionID, stageID uuid.UUID, in SubmissionSettings, basedOn *time.Time, by audit.Actor) (SubmissionSettings, error)
	Mine(ctx context.Context, competitionID, stageID, person uuid.UUID) (MySubmissions, error)
	// Submit writes the Entrant's next version, or answers with the last one
	// and false when w is it again. It reads whether the Stage still takes it
	// (SubmitRefusal) under the lock it writes with, by the database's clock.
	Submit(ctx context.Context, w SubmissionWrite) (StageSubmission, bool, error)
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

// Mine is the Stage for one of its Entrants: what it takes, and what they, or
// their team, handed in.
func (s *Submissions) Mine(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (MySubmissions, error) {
	person, err := ownID(p)
	if err != nil {
		return MySubmissions{}, err
	}
	return s.store.Mine(ctx, id, stageID, person)
}

// Submit hands in for the caller's Entrant; false when it is the version they
// just sent, again.
func (s *Submissions) Submit(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in SubmissionInput) (StageSubmission, bool, error) {
	person, err := ownID(p)
	if err != nil {
		return StageSubmission{}, false, err
	}
	links, err := in.checkedLinks()
	if err != nil {
		return StageSubmission{}, false, err
	}
	return s.store.Submit(ctx, SubmissionWrite{CompetitionID: id, StageID: stageID, Person: person, Links: links})
}
