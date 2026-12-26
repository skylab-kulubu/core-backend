package competition

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// The most a Stage's settings may take: how many files in one submission, and
// how big.
const (
	MaxSubmissionFiles   = 10
	MaxSubmissionFileMiB = 50
)

// ErrCompetesHere is an organizer deciding on the submissions of a Competition
// they are an Entrant of.
var ErrCompetesHere = errors.New("competition: the organizer competes here")

const (
	ErrSubmissionWindow   InvalidReason = "submission_window_invalid"
	ErrSubmissionTakes    InvalidReason = "submission_takes_nothing"
	ErrSubmissionFiles    InvalidReason = "submission_max_files_invalid"
	ErrSubmissionFileSize InvalidReason = "submission_max_file_size_invalid"
	ErrSubmissionTypes    InvalidReason = "submission_file_types_invalid"
)

// SubmissionSettings are what a Stage takes and until when. A Stage without
// them takes nothing.
type SubmissionSettings struct {
	// OpensAt is null when it takes them as soon as the Competition is open.
	OpensAt      *time.Time `json:"opensAt"`
	ClosesAt     time.Time  `json:"closesAt"`
	AcceptsLinks bool       `json:"acceptsLinks"`
	AcceptsFiles bool       `json:"acceptsFiles"`
	// MaxFiles, MaxFileMiB and FileTypes say something only with
	// AcceptsFiles.
	MaxFiles   int       `json:"maxFiles" example:"3"`
	MaxFileMiB int       `json:"maxFileMib" example:"50"`
	FileTypes  []string  `json:"fileTypes" example:"application/zip"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// SubmissionSettingsInput are a Stage's settings, all of them. BasedOn is the
// updatedAt of the ones they were made from, null for none: others by now is
// ErrStageChanged.
type SubmissionSettingsInput struct {
	OpensAt      *time.Time `json:"opensAt"`
	ClosesAt     time.Time  `json:"closesAt"`
	AcceptsLinks bool       `json:"acceptsLinks"`
	AcceptsFiles bool       `json:"acceptsFiles"`
	MaxFiles     int        `json:"maxFiles" example:"3"`
	MaxFileMiB   int        `json:"maxFileMib" example:"50"`
	FileTypes    []string   `json:"fileTypes" example:"application/zip"`
	BasedOn      *time.Time `json:"basedOn"`
}

// checked is in as it is kept; types are the content types a Stage may take.
func (in SubmissionSettingsInput) checked(types []string) (SubmissionSettings, error) {
	out := SubmissionSettings{ClosesAt: in.ClosesAt.UTC().Truncate(time.Microsecond), AcceptsLinks: in.AcceptsLinks, AcceptsFiles: in.AcceptsFiles,
		MaxFiles: 1, MaxFileMiB: 1, FileTypes: []string{}}
	if in.OpensAt != nil {
		opens := in.OpensAt.UTC().Truncate(time.Microsecond)
		out.OpensAt = &opens
	}
	switch {
	case in.ClosesAt.IsZero(), out.OpensAt != nil && !out.OpensAt.Before(out.ClosesAt):
		return SubmissionSettings{}, ErrSubmissionWindow
	case !in.AcceptsLinks && !in.AcceptsFiles:
		return SubmissionSettings{}, ErrSubmissionTakes
	case !in.AcceptsFiles:
		return out, nil
	case in.MaxFiles < 1 || in.MaxFiles > MaxSubmissionFiles:
		return SubmissionSettings{}, ErrSubmissionFiles
	case in.MaxFileMiB < 1 || in.MaxFileMiB > MaxSubmissionFileMiB:
		return SubmissionSettings{}, ErrSubmissionFileSize
	}
	out.MaxFiles, out.MaxFileMiB = in.MaxFiles, in.MaxFileMiB
	out.FileTypes = slices.Compact(slices.Sorted(slices.Values(in.FileTypes)))
	if len(out.FileTypes) == 0 || slices.ContainsFunc(out.FileTypes, func(t string) bool { return !slices.Contains(types, t) }) {
		return SubmissionSettings{}, ErrSubmissionTypes
	}
	return out, nil
}

// changes are what s changes of old, nil for none, for the Competition's
// history.
func (s SubmissionSettings) changes(old *SubmissionSettings, stageID uuid.UUID) audit.Data {
	data := audit.Data{StageID: &stageID}
	was := SubmissionSettings{}
	if old != nil {
		was = *old
	}
	note := func(field string, same bool, from, to any) {
		if old == nil {
			from = nil
		} else if same {
			return
		}
		data.Changed("submissions."+field, from, to)
	}
	note("opensAt", was.OpensAt == nil && s.OpensAt == nil || was.OpensAt != nil && s.OpensAt != nil && was.OpensAt.Equal(*s.OpensAt), was.OpensAt, s.OpensAt)
	note("closesAt", was.ClosesAt.Equal(s.ClosesAt), was.ClosesAt, s.ClosesAt)
	note("acceptsLinks", was.AcceptsLinks == s.AcceptsLinks, was.AcceptsLinks, s.AcceptsLinks)
	note("acceptsFiles", was.AcceptsFiles == s.AcceptsFiles, was.AcceptsFiles, s.AcceptsFiles)
	note("maxFiles", was.MaxFiles == s.MaxFiles, was.MaxFiles, s.MaxFiles)
	note("maxFileMib", was.MaxFileMiB == s.MaxFileMiB, was.MaxFileMiB, s.MaxFileMiB)
	note("fileTypes", slices.Equal(was.FileTypes, s.FileTypes), was.FileTypes, s.FileTypes)
	return data
}

// Settings are a Stage's for its organizers, nil for none.
func (s *Submissions) Settings(ctx context.Context, p authz.Principal, id, stageID uuid.UUID) (*SubmissionSettings, error) {
	c, err := s.competitions.load(ctx, p, id, authz.Read, false)
	if err != nil {
		return nil, err
	}
	return s.store.Settings(ctx, c.ID, stageID)
}

// SetSettings makes a Stage take submissions, or changes what it takes and
// until when. An organizer who competes here does not (ErrCompetesHere).
func (s *Submissions) SetSettings(ctx context.Context, p authz.Principal, id, stageID uuid.UUID, in SubmissionSettingsInput) (SubmissionSettings, error) {
	c, by, err := s.competitions.loadToChange(ctx, p, id, authz.Update, false)
	if err != nil {
		return SubmissionSettings{}, err
	}
	settings, err := in.checked(s.media.Types)
	if err != nil {
		return SubmissionSettings{}, err
	}
	return s.store.SetSettings(ctx, c.ID, stageID, settings, in.BasedOn, by)
}
