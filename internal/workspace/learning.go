package workspace

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ModuleCompletion is how a module completes: by the person's own
// "Tamamladım", or once a task linked to it is accepted.
type ModuleCompletion string

const (
	CompletionManual ModuleCompletion = "manual"
	CompletionTask   ModuleCompletion = "task"
)

// ProgressSource is what completed a module for a person.
type ProgressSource string

const (
	ProgressManual ProgressSource = "manual"
	ProgressTask   ProgressSource = "task"
	ProgressImport ProgressSource = "import"
)

// The problem codes of courses and modules (docs/team-workspace.md
// "Learning").
const (
	CodeCourseArchived = "course_archived"
	CodeModuleArchived = "module_archived"
	// CodeModuleByTask: the module completes by its task, not by hand.
	CodeModuleByTask = "module_by_task"
	// CodeModuleInvalid: no module of the Team the caller reads, or an
	// archived one.
	CodeModuleInvalid  = "module_invalid"
	CodeTooManyCourses = "too_many_courses"
	CodeTooManyModules = "too_many_modules"
)

// Limits of the learning path.
const (
	MaxCourses       = 100
	MaxCourseModules = 100
	MaxSummary       = 5000
)

// tooMany is the refusal of one more than max.
func tooMany(code, detail string, max int) error {
	return &ProblemError{Status: http.StatusConflict, Code: code, Detail: detail, Fields: map[string]any{"max": max}}
}

// Course is a Team's course.
type Course struct {
	ID          uuid.UUID  `json:"id"`
	TeamGroupID uuid.UUID  `json:"teamId"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Scope       []string   `json:"scope"`
	CreatedBy   *uuid.UUID `json:"createdBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ArchivedAt  *time.Time `json:"archivedAt,omitempty"`
}

// Module is a step of a course.
type Module struct {
	ID       uuid.UUID `json:"id"`
	CourseID uuid.UUID `json:"courseId"`
	// Position is its place in the course, from 1.
	Position int    `json:"position"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	// StartsOn is the day it is planned for ("2026-10-05"); null for none.
	// It locks nothing.
	StartsOn   *string          `json:"startsOn"`
	Completion ModuleCompletion `json:"completion"`
	CreatedAt  time.Time        `json:"createdAt"`
	UpdatedAt  time.Time        `json:"updatedAt"`
	ArchivedAt *time.Time       `json:"archivedAt,omitempty"`
}

// started reports whether the module had begun by at: its day, or, without
// one, when it was written.
func (m Module) started(at time.Time) bool {
	if m.StartsOn != nil {
		return *m.StartsOn <= dayOf(at).Format(time.DateOnly)
	}
	return !m.CreatedAt.After(at)
}

// ModuleDone is a person's completion of a module.
type ModuleDone struct {
	CompletedAt time.Time      `json:"completedAt"`
	Source      ProgressSource `json:"source"`
	moduleID    uuid.UUID
	// userID is nil once the retention sweep took the person off.
	userID *uuid.UUID
}

// ModuleView is a module with the caller's own completion.
type ModuleView struct {
	Module
	// Mine is null while the caller has not completed it.
	Mine *ModuleDone `json:"mine"`
}

// CourseView is a course with its modules in order, the caller's own
// progress and what they may do. It never tells of another person.
type CourseView struct {
	Course
	Modules []ModuleView `json:"modules"`
	// Completed is how many of the modules the caller completed.
	Completed int             `json:"completed"`
	Can       map[string]bool `json:"can"`
}

// CourseInput is a course written: a nil field keeps the stored value.
type CourseInput struct {
	Title   *string   `json:"title"`
	Summary *string   `json:"summary"`
	Scope   *[]string `json:"scope"`
	// Archived archives a stored course or takes the archive back.
	Archived *bool `json:"archived"`
}

func (in CourseInput) applyTo(base Course) (Course, error) {
	title, summary, err := titleAndSummary(in.Title, in.Summary, base.Title, base.Summary)
	base.Title, base.Summary = title, summary
	return base, err
}

func titleAndSummary(title, summary *string, wasTitle, wasSummary string) (string, string, error) {
	if title != nil {
		wasTitle = cleanText(*title, false)
	}
	if summary != nil {
		wasSummary = cleanText(*summary, true)
	}
	switch {
	case wasTitle == "":
		return "", "", fieldRequired("title")
	case utf8.RuneCountInString(wasTitle) > MaxTitle:
		return "", "", fieldTooLong("title", MaxTitle)
	case utf8.RuneCountInString(wasSummary) > MaxSummary:
		return "", "", fieldTooLong("summary", MaxSummary)
	}
	return wasTitle, wasSummary, nil
}

// ModuleInput is a module written: a nil (or unset) field keeps the stored
// value; a new one is manual and goes last.
type ModuleInput struct {
	Title      *string           `json:"title"`
	Summary    *string           `json:"summary"`
	StartsOn   Nullable[string]  `json:"startsOn"`
	Completion *ModuleCompletion `json:"completion"`
	// Position moves it there, from 1; past the end is the end.
	Position *int  `json:"position"`
	Archived *bool `json:"archived"`
}

func (in ModuleInput) applyTo(base Module) (Module, error) {
	out := base
	var err error
	if out.Title, out.Summary, err = titleAndSummary(in.Title, in.Summary, base.Title, base.Summary); err != nil {
		return Module{}, err
	}
	if in.StartsOn.Set {
		out.StartsOn = nil
		if in.StartsOn.Value != nil {
			day := strings.TrimSpace(*in.StartsOn.Value)
			if d, ok := parseDay(day); !ok || d.Year() < 1 {
				return Module{}, fieldInvalid("startsOn", "startsOn is a day (2026-10-05) or null")
			}
			out.StartsOn = &day
		}
	}
	if in.Completion != nil {
		if *in.Completion != CompletionManual && *in.Completion != CompletionTask {
			return Module{}, fieldInvalid("completion", "completion is manual or task")
		}
		out.Completion = *in.Completion
	}
	if in.Position != nil {
		if *in.Position < 1 || *in.Position > math.MaxInt32 {
			return Module{}, fieldInvalid("position", "position is 1 or more, up to 2147483647")
		}
		out.Position = *in.Position
	}
	return out, nil
}

// LearningTally is how much of the modules is done: of the report's people,
// the modules each is expected to complete. Rate is null with none.
type LearningTally struct {
	Completed int      `json:"completed"`
	Total     int      `json:"total"`
	Rate      *float64 `json:"rate"`
}

func (t *LearningTally) add(done bool) {
	t.Total++
	if done {
		t.Completed++
	}
	rate := float64(t.Completed) / float64(t.Total)
	t.Rate = &rate
}

// CourseProgress is GET …/courses/{courseId}/progress: the member × module
// matrix.
type CourseProgress struct {
	CourseID uuid.UUID `json:"courseId"`
	Title    string    `json:"title"`
	// Scope is the Sub-team the matrix is of; null for the course's whole
	// scope.
	Scope   *TeamRef         `json:"scope"`
	Modules []ProgressModule `json:"modules"`
	People  []LearnerLine    `json:"people"`
}

// ProgressModule is a column of the matrix, with the expected people's
// counts. Others is how many more completed it: Leaders, people who left
// and rows that no longer name anyone.
type ProgressModule struct {
	ID         uuid.UUID        `json:"id"`
	Position   int              `json:"position"`
	Title      string           `json:"title"`
	StartsOn   *string          `json:"startsOn"`
	Completion ModuleCompletion `json:"completion"`
	LearningTally
	Others int `json:"others"`
}

// LearnerLine is a person's row of the matrix.
type LearnerLine struct {
	UserID    uuid.UUID `json:"userId"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
	// Expected: a member of the course's scope now. A Leader who completed
	// a module has a line without being expected to.
	Expected bool `json:"expected"`
	// Former: they are no longer in the scope.
	Former bool `json:"former"`
	LearningTally
	// Modules is what they completed, by module id.
	Modules map[uuid.UUID]ModuleDone `json:"modules"`
}

// ResourceKind is what a resource holds.
type ResourceKind string

const (
	ResourceLink ResourceKind = "link"
	ResourceFile ResourceKind = "file"
	ResourceNote ResourceKind = "note"
)

// The problem codes of resources (docs/team-workspace.md "Resources").
const (
	// CodeResourcesClosed: the Team's setting keeps the library to its
	// managers (memberResources).
	CodeResourcesClosed     = "resources_closed"
	CodeResourceArchived    = "resource_archived"
	CodeTooManyResources    = "too_many_resources"
	CodeTooManyOwnResources = "too_many_own_resources"
)

// Limits of the resource library.
const (
	MaxResources = 500
	// MaxOwnResources bounds what one member adds, so nobody fills the
	// library alone; its managers are not bound by it.
	MaxOwnResources  = 100
	MaxResourceNote  = 10000
	MaxResourceTags  = 10
	MaxResourceTag   = 30
	MaxResourceQuery = 100
	resourceExcerpt  = 300
)

// Resource is a link, a private file or a note a Team shares.
type Resource struct {
	ID          uuid.UUID    `json:"id"`
	TeamGroupID uuid.UUID    `json:"teamId"`
	SeasonID    *uuid.UUID   `json:"seasonId"`
	Kind        ResourceKind `json:"kind"`
	Title       string       `json:"title"`
	// URL is a link's address, "" for the others.
	URL string `json:"url"`
	// Note is a note's text, on the resource alone; null in a list, which
	// has its beginning in Excerpt.
	Note    *string `json:"note"`
	Excerpt string  `json:"excerpt"`
	// File is a file resource's; null for the others and once FileRemoved.
	File *SubmissionFile `json:"file"`
	// FileRemoved: the retention sweep removed the file a year after the
	// resource's Season.
	FileRemoved bool       `json:"fileRemoved"`
	Tags        []string   `json:"tags"`
	ModuleID    *uuid.UUID `json:"moduleId"`
	Scope       []string   `json:"scope"`
	AddedBy     PersonName `json:"addedBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ArchivedAt  *time.Time `json:"archivedAt,omitempty"`
	note        string
	archivedBy  *uuid.UUID
}

// ResourceView is a resource with what the caller may do.
type ResourceView struct {
	Resource
	Can map[string]bool `json:"can"`
}

// ResourceInput is a resource written: a nil (or unset) field keeps the
// stored value. The kind and the file are a new resource's only.
type ResourceInput struct {
	Kind     *ResourceKind       `json:"kind"`
	Title    *string             `json:"title"`
	URL      *string             `json:"url"`
	Note     *string             `json:"note"`
	MediaID  *uuid.UUID          `json:"mediaId"`
	Tags     *[]string           `json:"tags"`
	ModuleID Nullable[uuid.UUID] `json:"moduleId"`
	Scope    *[]string           `json:"scope"`
	Archived *bool               `json:"archived"`
}

// applyTo writes in's texts over base and checks them for its kind.
func (in ResourceInput) applyTo(base Resource) (Resource, error) {
	out := base
	if in.Title != nil {
		out.Title = cleanText(*in.Title, false)
	}
	if in.URL != nil {
		out.URL = strings.TrimSpace(*in.URL)
	}
	if in.Note != nil {
		out.note = cleanText(*in.Note, true)
	}
	if in.Tags != nil {
		tags, err := cleanTags(*in.Tags)
		if err != nil {
			return Resource{}, err
		}
		out.Tags = tags
	}
	switch {
	case out.Title == "":
		return Resource{}, fieldRequired("title")
	case utf8.RuneCountInString(out.Title) > MaxTitle:
		return Resource{}, fieldTooLong("title", MaxTitle)
	case out.Kind != ResourceLink && out.URL != "":
		return Resource{}, fieldInvalid("url", "only a link has a url")
	case out.Kind != ResourceNote && out.note != "":
		return Resource{}, fieldInvalid("note", "only a note has a note")
	case out.Kind == ResourceLink && out.URL == "":
		return Resource{}, fieldRequired("url")
	case out.Kind == ResourceLink && !validLink(out.URL):
		return Resource{}, fieldInvalid("url", "a link is an http(s) address of at most 500 characters")
	case out.Kind == ResourceNote && out.note == "":
		return Resource{}, fieldRequired("note")
	case utf8.RuneCountInString(out.note) > MaxResourceNote:
		return Resource{}, fieldTooLong("note", MaxResourceNote)
	}
	return out, nil
}

// cleanTags reads the tags: each once, whatever its case, in the order
// given.
func cleanTags(in []string) ([]string, error) {
	out := []string{}
	for _, tag := range in {
		tag = strings.TrimPrefix(cleanText(tag, false), "#")
		switch {
		case tag == "":
			return nil, fieldInvalid("tags", "a tag is not empty")
		case utf8.RuneCountInString(tag) > MaxResourceTag:
			return nil, fieldTooLong("tags", MaxResourceTag)
		case slices.ContainsFunc(out, func(other string) bool { return strings.EqualFold(other, tag) }):
			continue
		}
		out = append(out, tag)
	}
	if len(out) > MaxResourceTags {
		return nil, fieldInvalid("tags", "a resource has at most 10 tags")
	}
	return out, nil
}
