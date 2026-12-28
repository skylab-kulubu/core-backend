package workspace

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// TaskStatus is a task's state: a draft its managers prepare, or published
// to the people of its scope (ADR 0096).
type TaskStatus string

const (
	TaskDraft     TaskStatus = "draft"
	TaskPublished TaskStatus = "published"
)

// SubmissionType is what a task takes: files, links, a short text, or
// only "Tamamladım".
type SubmissionType string

const (
	SubmitFile SubmissionType = "file"
	SubmitLink SubmissionType = "link"
	SubmitText SubmissionType = "text"
	SubmitNone SubmissionType = "none"
)

func validSubmissionType(t SubmissionType) bool {
	switch t {
	case SubmitFile, SubmitLink, SubmitText, SubmitNone:
		return true
	}
	return false
}

// AssignmentStatus is a person's assignment as stored. Late and Missing
// are not stored: State reads them from the due (the person's own, after
// an extension) and the time.
type AssignmentStatus string

const (
	AssignmentAssigned  AssignmentStatus = "assigned"
	AssignmentSubmitted AssignmentStatus = "submitted"
	AssignmentReturned  AssignmentStatus = "returned"
	AssignmentAccepted  AssignmentStatus = "accepted"
	AssignmentExcused   AssignmentStatus = "excused"
)

// The states an assignment shows (its chip): the stored status, with
// assigned past the due read as missing and a late submission as late.
const (
	StateAssigned  = "assigned"
	StateMissing   = "missing"
	StateSubmitted = "submitted"
	StateLate      = "late"
	StateReturned  = "returned"
	StateAccepted  = "accepted"
	StateExcused   = "excused"
)

// The review's decisions.
const (
	DecisionAccept = "accept"
	DecisionReturn = "return"
)

// The problem codes of tasks (docs/team-workspace.md "Tasks").
const (
	CodeTaskNotDraft       = "task_not_draft"
	CodeTaskDuePassed      = "task_due_passed"
	CodeTaskNotEditable    = "task_not_editable"
	CodeTaskArchived       = "task_archived"
	CodeTaskNotArchived    = "task_not_archived"
	CodeTaskNotOpen        = "task_not_open"
	CodeNotAssigned        = "not_assigned"
	CodeSubmissionClosed   = "submission_closed"
	CodeAssignmentExcused  = "assignment_excused"
	CodeAssignmentAccepted = "assignment_accepted"
	CodeNotSubmitted       = "not_submitted"
	// CodeSubmissionChanged: the review names a version that is no longer
	// the person's last.
	CodeSubmissionChanged = "submission_changed"
	CodeFileInvalid       = "file_invalid"
	CodePeopleInvalid     = "people_invalid"
)

// Limits of a task's fields.
const (
	MaxDescription     = 10000
	MaxTaskPeople      = 200
	MaxScoreCeiling    = 1000
	MaxSubmissionFiles = 10
	MaxSubmissionLinks = 5
	MaxLinkLength      = 500
	MaxSubmissionText  = 10000
	MaxComment         = 2000
	// WorkTaskLookback is how long past its due an open assignment stays
	// in "İşlerim".
	WorkTaskLookback = 30 * 24 * time.Hour
)

// Task is a Team's task.
type Task struct {
	ID          uuid.UUID  `json:"id"`
	TeamGroupID uuid.UUID  `json:"teamId"`
	SeasonID    *uuid.UUID `json:"seasonId"`
	// ModuleID is the course module the task belongs to; null for none.
	ModuleID        *uuid.UUID     `json:"moduleId"`
	Title           string         `json:"title"`
	Description     string         `json:"description"`
	DueAt           time.Time      `json:"dueAt"`
	CloseAt         *time.Time     `json:"closeAt"`
	SubmissionType  SubmissionType `json:"submissionType"`
	MaxScore        *int           `json:"maxScore"`
	LeadersIncluded bool           `json:"leadersIncluded"`
	Status          TaskStatus     `json:"status"`
	PublishedAt     *time.Time     `json:"publishedAt"`
	Scope           []string       `json:"scope"`
	People          []uuid.UUID    `json:"people"`
	CreatedBy       *uuid.UUID     `json:"createdBy"`
	CreatedAt       time.Time      `json:"createdAt"`
	UpdatedAt       time.Time      `json:"updatedAt"`
	ArchivedAt      *time.Time     `json:"archivedAt,omitempty"`
	// SourceMeeting is the meeting whose action item the task is; null for
	// any other task.
	SourceMeeting *TaskMeeting `json:"sourceMeeting"`
}

// TaskMeeting names the meeting a task came from, to link to it.
type TaskMeeting struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	StartsAt time.Time `json:"startsAt"`
}

// open reports whether people work on the task: published and not
// archived.
func (t Task) open() bool { return t.Status == TaskPublished && t.ArchivedAt == nil }

// Nullable is a field a PATCH sets, clears (null) or leaves out.
type Nullable[T any] struct {
	Set   bool
	Value *T
}

func (n *Nullable[T]) UnmarshalJSON(raw []byte) error {
	n.Set = true
	if string(raw) == "null" {
		n.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// TaskInput is a task written: a nil (or unset) field keeps the stored
// value; a new task needs a title, a due and a submission type.
type TaskInput struct {
	Title           *string             `json:"title"`
	Description     *string             `json:"description"`
	DueAt           *time.Time          `json:"dueAt"`
	CloseAt         Nullable[time.Time] `json:"closeAt"`
	SubmissionType  *SubmissionType     `json:"submissionType"`
	MaxScore        Nullable[int]       `json:"maxScore"`
	LeadersIncluded *bool               `json:"leadersIncluded"`
	Scope           *[]string           `json:"scope"`
	People          *[]uuid.UUID        `json:"people"`
	// ModuleID links the task to a course module of the Team (null
	// unlinks), on a published task too.
	ModuleID Nullable[uuid.UUID] `json:"moduleId"`
}

// draftOnly reports whether in changes what only a draft changes: its
// type, score, Leaders, scope and people.
func (in TaskInput) draftOnly() bool {
	return in.SubmissionType != nil || in.MaxScore.Set || in.LeadersIncluded != nil || in.Scope != nil || in.People != nil
}

// applyTo writes in over base and checks every field but the scope and the
// people.
func (in TaskInput) applyTo(base Task) (Task, error) {
	out := base
	if in.Title != nil {
		out.Title = cleanText(*in.Title, false)
	}
	if in.Description != nil {
		out.Description = cleanText(*in.Description, true)
	}
	if in.DueAt != nil {
		out.DueAt = in.DueAt.UTC().Truncate(time.Minute)
	}
	if in.CloseAt.Set {
		out.CloseAt = nil
		if in.CloseAt.Value != nil {
			at := in.CloseAt.Value.UTC().Truncate(time.Minute)
			out.CloseAt = &at
		}
	}
	if in.SubmissionType != nil {
		out.SubmissionType = *in.SubmissionType
	}
	if in.MaxScore.Set {
		out.MaxScore = in.MaxScore.Value
	}
	if in.LeadersIncluded != nil {
		out.LeadersIncluded = *in.LeadersIncluded
	}
	switch {
	case !validTitle(out.Title):
		return Task{}, invalid("title")
	case utf8.RuneCountInString(out.Description) > MaxDescription:
		return Task{}, invalid("description")
	case out.DueAt.IsZero():
		return Task{}, invalid("dueAt")
	case out.CloseAt != nil && out.CloseAt.Before(out.DueAt):
		return Task{}, invalid("closeAt")
	case !validSubmissionType(out.SubmissionType):
		return Task{}, invalid("submissionType")
	case out.MaxScore != nil && (*out.MaxScore < 1 || *out.MaxScore > MaxScoreCeiling):
		return Task{}, invalid("maxScore")
	}
	return out, nil
}

// Assignment is a person's assignment of a task.
type Assignment struct {
	ID     uuid.UUID        `json:"id"`
	TaskID uuid.UUID        `json:"taskId"`
	UserID *uuid.UUID       `json:"userId"`
	Status AssignmentStatus `json:"status"`
	// State is what the panel shows: Status, with assigned past the due
	// read as missing and a late submission as late.
	State string `json:"state"`
	// DueAt is the person's due: their extension, else the task's.
	DueAt time.Time `json:"dueAt"`
	// ExtendedDueAt is their extension while it is after the task's due
	// (it is then DueAt); null without one, and null once the task's due
	// is moved to it or past it (the extension no longer counts).
	ExtendedDueAt *time.Time `json:"extendedDueAt"`
	// CloseAt is when they can no longer submit: the task's close, moved
	// to their extension when it is later; null when the task has none.
	CloseAt     *time.Time `json:"closeAt"`
	OutOfScope  bool       `json:"outOfScope"`
	SubmittedAt *time.Time `json:"submittedAt"`
	// Late: the last submission came past the person's due then.
	Late       bool       `json:"late"`
	Versions   int        `json:"versions"`
	Score      *int       `json:"score"`
	ReviewedBy *uuid.UUID `json:"reviewedBy"`
	ReviewedAt *time.Time `json:"reviewedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	// CanSubmit is on the caller's own assignment only: whether they may
	// send a version now; SubmitRefusal then names why not, as the
	// submission would answer (task_not_open, assignment_excused,
	// assignment_accepted, submission_closed, not_in_scope).
	CanSubmit     *bool  `json:"canSubmit,omitempty"`
	SubmitRefusal string `json:"submitRefusal,omitempty"`
	// extendedTo is the stored extension.
	extendedTo *time.Time
	// removed: the retention sweep took the person off.
	removed bool
}

// dueOf is the person's due: the later of the task's and their own
// extension (a task moved later leaves nobody behind).
func dueOf(t Task, extension *time.Time) time.Time {
	if extension != nil && extension.After(t.DueAt) {
		return *extension
	}
	return t.DueAt
}

// closeOf is when the person can no longer submit: the task's close, or
// their due when that is later; nil without a close.
func closeOf(t Task, extension *time.Time) *time.Time {
	if t.CloseAt == nil {
		return nil
	}
	end := *t.CloseAt
	if due := dueOf(t, extension); due.After(end) {
		end = due
	}
	return &end
}

// stateOf is the assignment's state at now.
func stateOf(status AssignmentStatus, late bool, due, now time.Time) string {
	switch status {
	case AssignmentExcused:
		return StateExcused
	case AssignmentAccepted:
		return StateAccepted
	case AssignmentReturned:
		return StateReturned
	case AssignmentSubmitted:
		if late {
			return StateLate
		}
		return StateSubmitted
	}
	if now.After(due) {
		return StateMissing
	}
	return StateAssigned
}

// fill computes what the assignment shows of task t at now.
func (a *Assignment) fill(t Task, now time.Time) {
	a.ExtendedDueAt = nil
	if a.extendedTo != nil && a.extendedTo.After(t.DueAt) {
		a.ExtendedDueAt = a.extendedTo
	}
	a.DueAt = dueOf(t, a.extendedTo)
	a.CloseAt = closeOf(t, a.extendedTo)
	a.State = stateOf(a.Status, a.Late, a.DueAt, now)
}

// Submission is one version a person sent.
type Submission struct {
	ID          uuid.UUID        `json:"id"`
	Version     int              `json:"version"`
	Kind        SubmissionType   `json:"kind"`
	Files       []SubmissionFile `json:"files"`
	Links       []string         `json:"links"`
	Text        string           `json:"text"`
	Late        bool             `json:"late"`
	SubmittedAt time.Time        `json:"submittedAt"`
	// ContentRemoved: the retention sweep removed its files, links and
	// text a year after the task's Season; the version stays.
	ContentRemoved bool `json:"contentRemoved"`
}

// SubmissionFile is a file of a submission, as its Media says.
type SubmissionFile struct {
	MediaID uuid.UUID `json:"mediaId"`
	Name    string    `json:"name"`
	Type    string    `json:"type"`
	Size    int64     `json:"size"`
	// Scan is pending while the malware scan runs, clean once it found
	// nothing, rejected when it found something (the file is gone). A read
	// link is given only for clean.
	Scan string `json:"scan"`
}

// The scan states of a submission's file.
const (
	ScanPending  = "pending"
	ScanClean    = "clean"
	ScanRejected = "rejected"
)

// SubmissionInput is what a person sends: its kind is the task's.
type SubmissionInput struct {
	Files []uuid.UUID `json:"files"`
	Links []string    `json:"links"`
	// Text is the submission of a text task, a note beside the others.
	Text string `json:"text"`
}

// check reads in for a task of kind t: a file task takes 1–10 files, a
// link task 1–5 http(s) links, a text task its text; any may carry a note
// in Text, none takes another kind's content.
func (in SubmissionInput) check(t SubmissionType) (SubmissionInput, error) {
	out := SubmissionInput{Text: cleanText(in.Text, true), Files: []uuid.UUID{}, Links: []string{}}
	if utf8.RuneCountInString(out.Text) > MaxSubmissionText {
		return SubmissionInput{}, invalid("text")
	}
	for _, id := range in.Files {
		if id == uuid.Nil {
			return SubmissionInput{}, invalid("files")
		}
		if !containsID(out.Files, id) {
			out.Files = append(out.Files, id)
		}
	}
	for _, link := range in.Links {
		link = strings.TrimSpace(link)
		if !validLink(link) {
			return SubmissionInput{}, invalid("links")
		}
		out.Links = append(out.Links, link)
	}
	switch {
	case t == SubmitFile && (len(out.Files) == 0 || len(out.Files) > MaxSubmissionFiles),
		(t == SubmitLink || t == SubmitText || t == SubmitNone) && len(out.Files) > 0:
		return SubmissionInput{}, invalid("files")
	case t == SubmitLink && (len(out.Links) == 0 || len(out.Links) > MaxSubmissionLinks),
		(t == SubmitFile || t == SubmitText || t == SubmitNone) && len(out.Links) > 0:
		return SubmissionInput{}, invalid("links")
	case t == SubmitText && out.Text == "":
		return SubmissionInput{}, invalid("text")
	}
	return out, nil
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, other := range ids {
		if other == id {
			return true
		}
	}
	return false
}

// validLink: an http(s) address with a host, at most 500 characters.
func validLink(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > MaxLinkLength {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

// Comment is an entry of the conversation under an assignment; a review
// is one with its decision (and score).
type Comment struct {
	ID        uuid.UUID  `json:"id"`
	AuthorID  *uuid.UUID `json:"authorId"`
	FirstName string     `json:"firstName"`
	LastName  string     `json:"lastName"`
	// Erased: the author's account is erased ("Silinmiş kullanıcı").
	Erased    bool      `json:"erased"`
	Body      string    `json:"body"`
	Decision  *string   `json:"decision"`
	Score     *int      `json:"score"`
	CreatedAt time.Time `json:"createdAt"`
}

// ReviewInput is a review of the person's last version (Version, the one
// the reviewer opened): accept or return, a comment, a score when the task
// has a maximum, and with a return the person's own new due (DueAt: an
// extension in the same step, as after the close).
type ReviewInput struct {
	Version  int        `json:"version"`
	Decision string     `json:"decision"`
	Comment  string     `json:"comment"`
	Score    *int       `json:"score"`
	DueAt    *time.Time `json:"dueAt"`
}

// AssignmentInput changes one person's assignment: their own due (null
// clears it) and whether they are excused.
type AssignmentInput struct {
	DueAt   Nullable[time.Time] `json:"dueAt"`
	Excused *bool               `json:"excused"`
}

// ExtensionInput is the extension the people who have not submitted get
// at once.
type ExtensionInput struct {
	DueAt *time.Time `json:"dueAt"`
}
