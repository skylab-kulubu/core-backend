package competition

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// The organizers' side of the submissions: who edits the Competition, its
// staff included, sees every Entrant's, but one who competes in it only their
// own (ErrCompetesHere).

const ErrSubmissionStatus InvalidReason = "submission_status_invalid"

var (
	// ErrSubmissionNotFound is a submission that is not the Stage's.
	ErrSubmissionNotFound = errors.New("competition: submission not found")
	// ErrSubmissionChanged is every SubmissionChanged.
	ErrSubmissionChanged = errors.New("competition: the submission changed since it was read")
)

// SubmissionChanged refuses a decision on a version that is not the Entrant's
// last any more, whose content is gone (a disqualified one may still be put
// back to pending then) or whose status is not the one it is based on, and a
// submission based on a version that is not the last. Version and Status are
// the last one's now, 0 and "" when there is none.
type SubmissionChanged struct {
	Version int
	Status  string
}

func (SubmissionChanged) Error() string { return ErrSubmissionChanged.Error() }

func (SubmissionChanged) Is(target error) bool { return target == ErrSubmissionChanged }

// SubmissionStatusInput is what an organizer decides on a submission. Reason,
// which the Entrant reads too, is required unless it is accepted or put back
// to pending. BasedOnStatus is the status they read, none for whatever it is.
type SubmissionStatusInput struct {
	Status        string `json:"status" enums:"pending,accepted,rejected,hidden,disqualified"`
	Reason        string `json:"reason"`
	BasedOnStatus string `json:"basedOnStatus,omitempty" enums:"pending,accepted,rejected,hidden,disqualified"`
}

func (in SubmissionStatusInput) checked() (SubmissionStatusInput, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	statuses := []string{SubmissionPending, SubmissionAccepted, SubmissionRejected, SubmissionHidden, SubmissionDisqualified}
	switch {
	case !slices.Contains(statuses, in.Status), in.BasedOnStatus != "" && !slices.Contains(statuses, in.BasedOnStatus):
		return in, ErrSubmissionStatus
	case in.Reason == "" && in.Status != SubmissionPending && in.Status != SubmissionAccepted:
		return in, ErrReasonRequired
	case utf8.RuneCountInString(in.Reason) > MaxReasonRunes:
		return in, ErrReasonTooLong
	}
	return in, nil
}

// SubmissionReview is the organizers' side of the SubmissionStore.
type SubmissionReview interface {
	// List are the last versions of the Stage's Entrants, the latest sent
	// first; with entrantID every version of that Entrant, the last one
	// first. An archived Stage's too. ErrCompetesHere when reader is one of the
	// Competition's Entrants.
	List(ctx context.Context, competitionID, stageID, reader uuid.UUID, entrantID *uuid.UUID) ([]StageSubmission, error)
	// Get is one of the Stage's, for a reader as List's.
	Get(ctx context.Context, competitionID, stageID, submissionID, reader uuid.UUID) (StageSubmission, error)
	// SetStatus decides on an Entrant's last version: ErrSubmissionNotFound,
	// ErrSubmissionChanged, ErrCompetesHere.
	SetStatus(ctx context.Context, competitionID, stageID, submissionID uuid.UUID, in SubmissionStatusInput, by audit.Actor) (StageSubmission, error)
	// RemoveContent empties one version, writing nothing for one already
	// emptied: ErrSubmissionNotFound, ErrCompetesHere.
	RemoveContent(ctx context.Context, competitionID, stageID, submissionID uuid.UUID, by audit.Actor) error
}

// organizer is the person and the Competition they edit.
func (s *Submissions) organizer(ctx context.Context, p authz.Principal, id uuid.UUID) (uuid.UUID, Competition, audit.Actor, error) {
	person, err := ownID(p)
	if err != nil {
		return uuid.Nil, Competition{}, audit.Actor{}, err
	}
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Update, false)
	return person, c, by, err
}

// List are the Stage's submissions for its organizers: every Entrant's last
// one, or with entrantID every one of that Entrant's. What is archived is
// listed too, or nobody could find what RemoveContent is to empty; to whoever
// is no organizer an archived Competition is still not there.
func (s *Submissions) List(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, entrantID *uuid.UUID) ([]StageSubmission, error) {
	person, err := ownID(p)
	if err != nil {
		return nil, err
	}
	c, _, err := s.competitions.loadArchived(ctx, p, id, authz.Update)
	if errors.Is(err, ErrForbidden) {
		person, c, _, err = s.organizer(ctx, p, id)
	}
	if err != nil {
		return nil, err
	}
	return s.store.List(ctx, c.ID, stageID, person, entrantID)
}

// SetStatus is an organizer's decision on an Entrant's last submission.
func (s *Submissions) SetStatus(ctx context.Context, p authz.Principal, id, stageID, submissionID uuid.UUID, in SubmissionStatusInput) (StageSubmission, error) {
	_, c, by, err := s.organizer(ctx, p, id)
	if err != nil {
		return StageSubmission{}, err
	}
	if in, err = in.checked(); err != nil {
		return StageSubmission{}, err
	}
	return s.store.SetStatus(ctx, c.ID, stageID, submissionID, in, by)
}

// RemoveContent takes the links, files and reason out of one version, the last
// or an earlier one: for whoever asks an organizer to have theirs taken out. As
// HideName it waits for nothing, a cancelled or archived Competition, Stage or
// Event included, and is the organizers' own (Delete), for it cannot be undone.
func (s *Submissions) RemoveContent(ctx context.Context, p authz.Principal, id, stageID, submissionID uuid.UUID) error {
	if _, err := ownID(p); err != nil {
		return err
	}
	c, by, err := s.competitions.loadArchived(ctx, p, id, authz.Delete)
	if err != nil {
		return err
	}
	return s.store.RemoveContent(ctx, c.ID, stageID, submissionID, by)
}

// historyFor is history as p may read it. One who competes in the Competition
// gets nothing of what was handed in, which List refuses them too, nor of what
// judges did about an Entrant. It goes by how a kind starts, so that one added
// later is kept from them as well; who was made a judge and taken off they read
// in the list of judges too.
func (s *service) historyFor(ctx context.Context, p authz.Principal, id uuid.UUID, history []HistoryEvent) ([]HistoryEvent, error) {
	closed := func(e HistoryEvent) bool {
		return strings.HasPrefix(string(e.Kind), "submission_") ||
			strings.HasPrefix(string(e.Kind), "judge_") && e.Kind != audit.JudgeAssigned && e.Kind != audit.JudgeRevoked
	}
	if !slices.ContainsFunc(history, closed) {
		return history, nil
	}
	competes, err := s.competes(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if competes {
		return slices.DeleteFunc(history, closed), nil
	}
	return history, nil
}

// competes reports whether p is in an active Entrant of the Competition.
func (s *service) competes(ctx context.Context, p authz.Principal, id uuid.UUID) (bool, error) {
	entrants, err := s.store.Entrants(ctx, id)
	return slices.ContainsFunc(entrants, func(e Entrant) bool { return e.Status == EntrantActive && inEntrant(p, e) }), err
}

// organizersFileLink is FileLink for whoever is not in the Stage: ErrNotFound
// for anyone but an organizer.
func (s *Submissions) organizersFileLink(ctx context.Context, p authz.Principal, id, stageID, submissionID, mediaID uuid.UUID) (media.ReadLink, error) {
	person, c, _, err := s.organizer(ctx, p, id)
	if errors.Is(err, ErrForbidden) {
		return media.ReadLink{}, ErrNotFound
	}
	if err != nil {
		return media.ReadLink{}, err
	}
	sub, err := s.store.Get(ctx, c.ID, stageID, submissionID, person)
	if errors.Is(err, ErrSubmissionNotFound) || errors.Is(err, ErrStageNotFound) {
		return media.ReadLink{}, ErrNotFound
	}
	if err != nil {
		return media.ReadLink{}, err
	}
	return s.link(ctx, p, []StageSubmission{sub}, submissionID, mediaID)
}
