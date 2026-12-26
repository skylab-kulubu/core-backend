package competition

import (
	"context"
	"errors"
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
	"github.com/skylab-kulubu/core-backend/internal/media"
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

// A file's malware scan: it opens only once it is clean.
const (
	ScanPending  = "pending"
	ScanClean    = "clean"
	ScanRejected = "rejected"
)

const (
	ErrSubmissionEmpty  InvalidReason = "submission_empty"
	ErrTooManyLinks     InvalidReason = "submission_too_many_links"
	ErrLinkInvalid      InvalidReason = "submission_link_invalid"
	ErrLinksNotTaken    InvalidReason = "submission_links_not_taken"
	ErrTooManyFiles     InvalidReason = "submission_too_many_files"
	ErrDuplicateFile    InvalidReason = "submission_duplicate_file"
	ErrFilesNotTaken    InvalidReason = "submission_files_not_taken"
	ErrFileTypeNotTaken InvalidReason = "submission_file_type_not_taken"
	ErrFileTooBig       InvalidReason = "submission_file_too_big"
)

// ErrFileInvalid is the one answer for every file the caller may not hand in,
// so that it tells nothing of another's.
var ErrFileInvalid = errors.New("competition: a file is neither the Entrant's here nor the caller's to hand in")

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

// submitStatuses are those in which an Entrant hands in, lateSubmitStatuses
// those in which an organizer does for them.
var (
	submitStatuses     = []Status{StatusOpen, StatusRunning}
	lateSubmitStatuses = []Status{StatusOpen, StatusRunning, StatusClosed}
)

// as is submittedAs of a version made of w.
func (w SubmissionWrite) as() string {
	if w.Entrant != nil {
		return SubmittedByOrganizer
	}
	return SubmittedByEntrant
}

// refusal is why a version after last, nil for none, may not be sent at now by
// whoever as says; "" when it may. The window and the most versions are the
// Entrant's own people's.
func (s *SubmissionSettings) refusal(as string, status Status, last *StageSubmission, now time.Time) SubmitRefusal {
	own, in := as == SubmittedByEntrant, lateSubmitStatuses
	if own {
		in = submitStatuses
	}
	switch {
	case !allowed(status, in):
		return RefusedStatus
	case s == nil:
		return RefusedNotTaken
	case own && s.OpensAt != nil && now.Before(*s.OpensAt):
		return RefusedNotOpen
	case own && !now.Before(s.ClosesAt):
		return RefusedClosed
	case last != nil && last.Status == SubmissionDisqualified:
		return RefusedDisqualified
	case own && last != nil && last.Version >= MaxSubmissionVersions:
		return RefusedLimit
	}
	return ""
}

// take refuses what the Stage does not take of w.
func (s *SubmissionSettings) take(w SubmissionWrite) error {
	switch {
	case len(w.Links) > 0 && !s.AcceptsLinks:
		return ErrLinksNotTaken
	case len(w.Files) > 0 && !s.AcceptsFiles:
		return ErrFilesNotTaken
	case len(w.Files) > s.MaxFiles && s.AcceptsFiles:
		return ErrTooManyFiles
	}
	for _, f := range w.Files {
		if !slices.Contains(s.FileTypes, f.Type) {
			return ErrFileTypeNotTaken
		}
		if f.Size > int64(s.MaxFileMiB)<<20 {
			return ErrFileTooBig
		}
	}
	return nil
}

// StageSubmission is one version of what an Entrant handed in for a Stage;
// the last one counts.
type StageSubmission struct {
	ID        uuid.UUID        `json:"id"`
	EntrantID uuid.UUID        `json:"entrantId"`
	Version   int              `json:"version" example:"1"`
	Links     []string         `json:"links"`
	Files     []SubmissionFile `json:"files"`
	// SubmittedAs is entrant, or organizer when one sent it for them; Late
	// that it came after the close, as only an organizer's may.
	SubmittedAs string    `json:"submittedAs" enums:"entrant,organizer"`
	SubmittedAt time.Time `json:"submittedAt"`
	Late        bool      `json:"late"`
	Status      string    `json:"status" enums:"pending,accepted,rejected,hidden,disqualified"`
	// StatusReason and StatusAt are the last decision's; absent before one.
	StatusReason string     `json:"statusReason,omitempty"`
	StatusAt     *time.Time `json:"statusAt,omitempty"`
	// ContentRemoved is a version whose links and files are gone, with the
	// account that sent them or with time.
	ContentRemoved bool `json:"contentRemoved"`

	submittedBy *uuid.UUID
}

// SubmissionFile is a file of a StageSubmission.
type SubmissionFile struct {
	MediaID uuid.UUID `json:"mediaId"`
	Name    string    `json:"name" example:"oyun.zip"`
	Type    string    `json:"type" example:"application/zip"`
	Size    int64     `json:"size"`
	Scan    string    `json:"scan" enums:"pending,clean,rejected"`
}

// same is whether w is what sub already is: sent again by whoever sent it,
// their answer lost.
func (sub StageSubmission) same(w SubmissionWrite) bool {
	return sub.SubmittedAs == w.as() && sub.submittedBy != nil && *sub.submittedBy == w.Person && slices.Equal(sub.Links, w.Links) &&
		slices.EqualFunc(sub.Files, w.Files, func(a, b SubmissionFile) bool { return a.MediaID == b.MediaID })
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

// SubmissionInput is what an Entrant hands in. EntrantID is an organizer's
// alone, who sends it for that Entrant. BasedOnVersion is the last version its
// sender read, 0 for none: SubmissionChanged when there is another by now.
type SubmissionInput struct {
	EntrantID      *uuid.UUID  `json:"entrantId,omitempty"`
	BasedOnVersion *int        `json:"basedOnVersion,omitempty" example:"1"`
	Links          []string    `json:"links"`
	Files          []uuid.UUID `json:"files"`
}

// SubmissionWrite is a checked SubmissionInput the store writes for Entrant,
// nil for the person's own. By is the organizer who sends it for Entrant.
type SubmissionWrite struct {
	CompetitionID  uuid.UUID
	StageID        uuid.UUID
	Entrant        *uuid.UUID
	By             audit.Actor
	Person         uuid.UUID
	BasedOnVersion *int
	Links          []string
	Files          []SubmissionFile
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
	seen := map[uuid.UUID]bool{}
	for _, id := range in.Files {
		seen[id] = true
	}
	switch {
	case len(links) == 0 && len(in.Files) == 0:
		return nil, ErrSubmissionEmpty
	case len(links) > MaxSubmissionLinks:
		return nil, ErrTooManyLinks
	case len(in.Files) > MaxSubmissionFiles:
		return nil, ErrTooManyFiles
	case len(seen) != len(in.Files):
		return nil, ErrDuplicateFile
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
	SubmissionReview

	// Settings are a Stage's, nil for none; ErrStageNotFound.
	Settings(ctx context.Context, competitionID, stageID uuid.UUID) (*SubmissionSettings, error)
	// SetSettings replaces the ones updated at basedOn, nil for none:
	// ErrStageChanged when there are others, ErrCompetesHere for an Entrant.
	SetSettings(ctx context.Context, competitionID, stageID uuid.UUID, in SubmissionSettings, basedOn *time.Time, by audit.Actor) (SubmissionSettings, error)
	Mine(ctx context.Context, competitionID, stageID, person uuid.UUID) (MySubmissions, error)
	// Submit writes the Entrant's next version, or answers with the last one
	// and false when w is it again, whatever w is based on. With w.Entrant an
	// organizer sends it for them: after the close too, then late. It reads
	// whether the Stage still takes it (SubmitRefusal) under the lock it
	// writes with, by the database's clock.
	Submit(ctx context.Context, w SubmissionWrite) (StageSubmission, bool, error)
}

// SubmissionMedia is what submissions read of Media: core's Media, the check
// before a link, the read links to them, and the content types their purpose
// takes.
type SubmissionMedia struct {
	Store  media.Store
	Linker media.Linker
	Links  CoreReadLinks
	Types  []string
}

// CoreReadLinks gives a read link to a core Media once core itself decided
// the person may open it (media.Service.IssueCoreReadLink).
type CoreReadLinks interface {
	IssueCoreReadLink(ctx context.Context, id uuid.UUID, purpose string, onBehalfOf uuid.UUID) (media.ReadLink, error)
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

// Submit hands in for the caller's Entrant, or as an organizer for in.EntrantID;
// false when it is the version they just sent, again.
func (s *Submissions) Submit(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in SubmissionInput) (StageSubmission, bool, error) {
	person, err := ownID(p)
	if err != nil {
		return StageSubmission{}, false, err
	}
	var by audit.Actor
	if in.EntrantID != nil {
		if _, _, by, err = s.organizer(ctx, p, id); err != nil {
			return StageSubmission{}, false, err
		}
	}
	links, err := in.checkedLinks()
	if err != nil {
		return StageSubmission{}, false, err
	}
	w := SubmissionWrite{CompetitionID: id, StageID: stageID, Entrant: in.EntrantID, By: by, Person: person, BasedOnVersion: in.BasedOnVersion, Links: links, Files: []SubmissionFile{}}
	for _, fileID := range in.Files {
		file, err := s.uploadedFile(ctx, fileID)
		if err != nil {
			return StageSubmission{}, false, err
		}
		w.Files = append(w.Files, file)
	}
	return s.store.Submit(ctx, w)
}

// uploadedFile is a file uploaded for a submission and that may be linked;
// every other one is ErrFileInvalid. Whether it is the caller's to hand in the
// store reads as it writes.
func (s *Submissions) uploadedFile(ctx context.Context, id uuid.UUID) (SubmissionFile, error) {
	m, err := s.media.Store.Get(ctx, id)
	if errors.Is(err, media.ErrNotFound) {
		return SubmissionFile{}, ErrFileInvalid
	}
	if err != nil {
		return SubmissionFile{}, err
	}
	if m.Purpose != media.PurposeCompetitionSubmission {
		return SubmissionFile{}, ErrFileInvalid
	}
	var refused *media.LinkRefusal
	if err := s.media.Linker.CheckLink(ctx, id, media.RoleCompetitionSubmission); errors.As(err, &refused) {
		return SubmissionFile{}, ErrFileInvalid
	} else if err != nil {
		return SubmissionFile{}, err
	}
	return SubmissionFile{MediaID: id, Type: m.Type, Size: m.Size}, nil
}

// FileLink is a read link to a file of the caller's own Entrant's submission,
// or, for an organizer who does not compete here, of any Entrant's. Media gives
// it only for a file its malware scan found clean, and records it.
func (s *Submissions) FileLink(ctx context.Context, p authz.Principal, id, stageID, submissionID, mediaID uuid.UUID) (media.ReadLink, error) {
	mine, err := s.Mine(ctx, p, id, stageID)
	if errors.Is(err, ErrNotFound) {
		return s.organizersFileLink(ctx, p, id, stageID, submissionID, mediaID)
	}
	if err != nil {
		return media.ReadLink{}, err
	}
	return s.link(ctx, p, mine.Submissions, submissionID, mediaID)
}

// link is a read link to a file of one of the submissions the caller may see.
func (s *Submissions) link(ctx context.Context, p authz.Principal, seen []StageSubmission, submissionID, mediaID uuid.UUID) (media.ReadLink, error) {
	person, err := ownID(p)
	if err != nil {
		return media.ReadLink{}, err
	}
	if !slices.ContainsFunc(seen, func(sub StageSubmission) bool {
		return sub.ID == submissionID && slices.ContainsFunc(sub.Files, func(f SubmissionFile) bool { return f.MediaID == mediaID })
	}) {
		return media.ReadLink{}, ErrNotFound
	}
	link, err := s.media.Links.IssueCoreReadLink(ctx, mediaID, media.PurposeCompetitionSubmission, person)
	if errors.Is(err, media.ErrNotFound) {
		return media.ReadLink{}, ErrNotFound
	}
	return link, err
}
