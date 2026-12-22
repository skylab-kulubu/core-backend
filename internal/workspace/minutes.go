package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The problem codes of a meeting's minutes (docs/team-workspace.md
// "Minutes").
const (
	// CodeMinutesNotPublished: the caller reads the meeting, and its
	// managers have published no minutes; whether a draft exists is not
	// said.
	CodeMinutesNotPublished = "minutes_not_published"
	CodeMinutesPublished    = "minutes_published"
	CodeMinutesEmpty        = "minutes_empty"
	// CodeMinutesChanged: the write or the publication names a version that
	// is no longer the last.
	CodeMinutesChanged   = "minutes_changed"
	CodeMeetingNotBegun  = "meeting_not_begun"
	CodeMeetingCancelled = "meeting_cancelled"
	CodeTooManyDecisions = "too_many_decisions"
	// CodeIdempotencyConflict: the caller already used the Idempotency-Key
	// for an action item with another body.
	CodeIdempotencyConflict = "idempotency_conflict"
)

// Limits of the minutes' fields.
const (
	MaxNotes     = 20000
	MaxDecisions = 50
	MaxDecision  = 500
	// MaxMinutesQuery bounds the search text, MaxMinutesFound its answer.
	MaxMinutesQuery = 100
	MaxMinutesFound = 200
	maxExcerpt      = 200
)

// MinutesState is what there is of a meeting's minutes.
type MinutesState string

const (
	MinutesNone      MinutesState = "none"
	MinutesDraft     MinutesState = "draft"
	MinutesPublished MinutesState = "published"
)

// Minutes are a meeting's minutes: Markdown notes and the decisions, one line
// each, both as their writers typed them: HTML in them is text, and a client
// never renders it.
type Minutes struct {
	MeetingID uuid.UUID    `json:"meetingId"`
	State     MinutesState `json:"state"`
	// Version is what a write and the publication name as the version they
	// read; 0 while there are none.
	Version     int        `json:"version"`
	Notes       string     `json:"notes"`
	Decisions   []string   `json:"decisions"`
	CreatedAt   *time.Time `json:"createdAt"`
	UpdatedAt   *time.Time `json:"updatedAt"`
	PublishedAt *time.Time `json:"publishedAt"`
	// CorrectedAt is when the text last changed after its publication; null
	// when it did not.
	CorrectedAt *time.Time `json:"correctedAt"`
	createdBy   *uuid.UUID
	correctedBy *uuid.UUID
	chair       *uuid.UUID
}

// PersonName names a person in an answer; Erased: their account is erased
// ("Silinmiş kullanıcı"); Removed: the record is past the time it names a
// person. With either the id and the names are gone.
type PersonName struct {
	UserID    *uuid.UUID `json:"userId"`
	FirstName string     `json:"firstName"`
	LastName  string     `json:"lastName"`
	Erased    bool       `json:"erased"`
	Removed   bool       `json:"removed"`
}

// ActionItem is a task made from the minutes.
type ActionItem struct {
	TaskID   uuid.UUID  `json:"taskId"`
	Title    string     `json:"title"`
	DueAt    time.Time  `json:"dueAt"`
	Assignee PersonName `json:"assignee"`
	// Archived: the task was archived after the minutes were published and
	// its person was told.
	Archived bool `json:"archived"`
}

// Participants are the meeting's attendance as the minutes show it.
type Participants struct {
	// Counts are the attendance's, by status.
	Counts map[string]int `json:"counts"`
	// People are who came (present or late), for the meeting's managers
	// and Privileged readers; null for anyone else, who never reads
	// another person's attendance.
	People []Participant `json:"people"`
}

// Participant is a person who came.
type Participant struct {
	PersonName
	Status AttendanceStatus `json:"status"`
}

// MinutesView is GET …/meetings/{meetingId}/minutes.
type MinutesView struct {
	Minutes
	// Author is who wrote them first; null while there are none.
	Author *PersonName `json:"author"`
	// CorrectedBy is who changed them last after the publication; null with
	// CorrectedAt.
	CorrectedBy *PersonName `json:"correctedBy"`
	// Chair is who chaired the meeting; null when not said.
	Chair        *PersonName     `json:"chair"`
	Participants Participants    `json:"participants"`
	ActionItems  []ActionItem    `json:"actionItems"`
	Can          map[string]bool `json:"can"`
}

// MinutesInput replaces the minutes; Version is the one the writer read (0
// for the first).
type MinutesInput struct {
	Version   *int      `json:"version"`
	Notes     *string   `json:"notes"`
	Decisions *[]string `json:"decisions"`
	// ChairID is who chaired the meeting; left out or null, nobody is named.
	ChairID *uuid.UUID `json:"chairId"`
}

// PublishInput names the version that is published: the one its publisher
// read.
type PublishInput struct {
	Version *int `json:"version"`
}

// check reads in: version, notes and decisions are needed, since the write
// replaces the text; empty decisions are left out.
func (in MinutesInput) check() (int, string, []string, error) {
	switch {
	case in.Version == nil:
		return 0, "", nil, fieldRequired("version")
	case in.Notes == nil:
		return 0, "", nil, fieldRequired("notes")
	case in.Decisions == nil:
		return 0, "", nil, fieldRequired("decisions")
	case *in.Version < 0:
		return 0, "", nil, fieldInvalid("version", "version is the one last read, 0 for the first write")
	}
	notes := cleanText(*in.Notes, true)
	if utf8.RuneCountInString(notes) > MaxNotes {
		return 0, "", nil, fieldTooLong("notes", MaxNotes)
	}
	decisions := []string{}
	for _, d := range *in.Decisions {
		if d = cleanText(d, false); d == "" {
			continue
		}
		if utf8.RuneCountInString(d) > MaxDecision {
			return 0, "", nil, fieldTooLong("decisions", MaxDecision)
		}
		decisions = append(decisions, d)
	}
	if len(decisions) > MaxDecisions {
		return 0, "", nil, &ProblemError{Status: http.StatusBadRequest, Code: CodeTooManyDecisions,
			Detail: "the minutes hold at most 50 decisions", Fields: map[string]any{"field": "decisions", "max": MaxDecisions}}
	}
	return *in.Version, notes, decisions, nil
}

// ActionItemInput is an action item: what, who and until when.
type ActionItemInput struct {
	Title       *string    `json:"title"`
	Description string     `json:"description"`
	UserID      *uuid.UUID `json:"userId"`
	DueAt       *time.Time `json:"dueAt"`
}

// digest is the SHA-256 of what in asks for, read as the task keeps it: a
// request repeated with its Idempotency-Key must ask for the same.
func (in ActionItemInput) digest() (string, error) {
	in.Description = cleanText(in.Description, true)
	if in.Title != nil {
		title := cleanText(*in.Title, false)
		in.Title = &title
	}
	if in.DueAt != nil {
		due := in.DueAt.UTC().Truncate(time.Minute)
		in.DueAt = &due
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return "", fieldInvalid("dueAt", "dueAt is no date")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Minutes answers a meeting's minutes: published ones to everyone who reads
// the meeting; a draft, and that there are none yet, to its managers only
// (404 minutes_not_published to anyone else, a Privileged reader too).
func (s *Service) Minutes(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MinutesView, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MinutesView{}, err
	}
	mn, err := s.store.Minutes(ctx, m.ID)
	if errors.Is(err, ErrNotFound) {
		mn = Minutes{MeetingID: m.ID, State: MinutesNone, Decisions: []string{}}
	} else if err != nil {
		return MinutesView{}, err
	}
	if !a.Manage && mn.State != MinutesPublished {
		return MinutesView{}, problem(http.StatusNotFound, CodeMinutesNotPublished, "the meeting's minutes are not published")
	}
	out := MinutesView{Minutes: mn, Can: map[string]bool{"manage": a.Manage}}
	if out.ActionItems, err = s.actionItems(ctx, m); err != nil {
		return MinutesView{}, err
	}
	for _, who := range []struct {
		id    *uuid.UUID
		there bool
		to    **PersonName
	}{
		{mn.createdBy, mn.State != MinutesNone, &out.Author},
		{mn.correctedBy, mn.CorrectedAt != nil, &out.CorrectedBy},
		{mn.chair, mn.chair != nil, &out.Chair},
	} {
		if !who.there {
			continue
		}
		name, err := s.personName(ctx, who.id)
		if err != nil {
			return MinutesView{}, err
		}
		*who.to = &name
	}
	attendance, err := s.Attendance(ctx, p, groupID, id)
	if err != nil {
		return MinutesView{}, err
	}
	out.Participants.Counts = attendance.Counts
	if a.Manage || c.privRead {
		out.Participants.People = []Participant{}
		for _, l := range attendance.Rows {
			if l.Status == AttendancePresent || l.Status == AttendanceLate {
				out.Participants.People = append(out.Participants.People, Participant{
					PersonName: PersonName{UserID: l.UserID, FirstName: l.FirstName, LastName: l.LastName, Erased: l.Erased, Removed: l.Removed}, Status: l.Status,
				})
			}
		}
	}
	return out, nil
}

// personName is id's name in core; no id is an erased account's.
func (s *Service) personName(ctx context.Context, id *uuid.UUID) (PersonName, error) {
	if id == nil {
		return PersonName{Erased: true}, nil
	}
	people, err := s.store.People(ctx, []uuid.UUID{*id})
	if err != nil {
		return PersonName{}, err
	}
	person := people[*id]
	return PersonName{UserID: id, FirstName: person.FirstName, LastName: person.LastName, Erased: person.Erased}, nil
}

// actionItems are the tasks made from m's minutes, by due, each with whom it
// was given to; one archived before they were published, or before its person
// was told, is left out.
func (s *Service) actionItems(ctx context.Context, m Meeting) ([]ActionItem, error) {
	items, err := s.store.ActionItems(ctx, m.TeamGroupID, m.ID)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, item := range items {
		if item.Assignee.UserID != nil {
			ids = append(ids, *item.Assignee.UserID)
		}
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		who := &items[i].Assignee
		if who.UserID == nil {
			who.Erased = !who.Removed
			continue
		}
		person := people[*who.UserID]
		who.FirstName, who.LastName, who.Erased = person.FirstName, person.LastName, person.Erased
	}
	return items, nil
}

// manageMeeting is a meeting of groupID the caller manages.
func (s *Service) manageMeeting(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Meeting, error) {
	c, team, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Meeting{}, err
	}
	if !a.Manage {
		return nil, identity.WorkspaceGroup{}, Meeting{}, ErrForbidden
	}
	return c, team, m, nil
}

// minutesRefusal says why m takes no minutes: it was cancelled, or has not
// begun; nil when it does.
func minutesRefusal(status Status, startsAt time.Time, now time.Time) error {
	switch {
	case status == StatusCancelled:
		return problem(http.StatusConflict, CodeMeetingCancelled, "the meeting is cancelled")
	case status == StatusScheduled && startsAt.After(now):
		return problem(http.StatusConflict, CodeMeetingNotBegun, "the meeting has not begun")
	}
	return nil
}

// WriteMinutes replaces the text of the minutes of a meeting that has begun,
// published or not, for its managers: 409 minutes_changed when somebody
// wrote since the version in names.
func (s *Service) WriteMinutes(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in MinutesInput) (MinutesView, error) {
	c, team, m, err := s.manageMeeting(ctx, p, groupID, id)
	if err != nil {
		return MinutesView{}, err
	}
	version, notes, decisions, err := in.check()
	if err != nil {
		return MinutesView{}, err
	}
	notThere := &ProblemError{Status: http.StatusBadRequest, Code: CodePeopleInvalid, Detail: "the chair is not in the Team",
		Fields: map[string]any{"field": "chairId"}}
	if in.ChairID != nil {
		ok, err := s.mayChair(ctx, c, team, m, *in.ChairID)
		if err != nil {
			return MinutesView{}, err
		}
		if !ok {
			return MinutesView{}, notThere
		}
	}
	err = s.store.WriteMinutes(ctx, m.ID, version, notes, decisions, in.ChairID, c.id, s.now().UTC())
	if errors.Is(err, errErased) {
		return MinutesView{}, notThere
	}
	if err != nil {
		return MinutesView{}, err
	}
	return s.Minutes(ctx, p, groupID, id)
}

// mayChair reports whether id can be named as m's chair: a person of the
// Team now, its Leaders too, the caller (who may chair a Team's meeting from
// outside it), or who is named already.
func (s *Service) mayChair(ctx context.Context, c *caller, team identity.WorkspaceGroup, m Meeting, id uuid.UUID) (bool, error) {
	if id == c.id {
		return true, nil
	}
	stored, err := s.store.Minutes(ctx, m.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return false, err
	}
	if stored.chair != nil && *stored.chair == id {
		return true, nil
	}
	people, err := s.expected(ctx, team, Meeting{LeadersIncluded: true}, false)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(people, func(p identity.Person) bool { return p.ID == id }), nil
}

// PublishMinutes lets the meeting's scope read the version of the minutes in
// names: 409 minutes_changed when it is no longer the last, so nobody
// publishes a text they have not read. It raises the version, so a write
// begun on the draft is refused after it.
func (s *Service) PublishMinutes(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in PublishInput) (MinutesView, error) {
	c, _, m, err := s.manageMeeting(ctx, p, groupID, id)
	if err != nil {
		return MinutesView{}, err
	}
	if in.Version == nil {
		return MinutesView{}, fieldRequired("version")
	}
	if *in.Version < 0 {
		return MinutesView{}, fieldInvalid("version", "version is the one last read")
	}
	if err := s.store.PublishMinutes(ctx, m.ID, *in.Version, c.id, s.now().UTC()); err != nil {
		return MinutesView{}, err
	}
	return s.Minutes(ctx, p, groupID, id)
}

// CreateActionItem makes an action item of the minutes a task and publishes
// it in one step: for one person of the meeting's scope, "Tamamladım" as its
// submission, linked to the meeting. A request repeated with the same
// requestKey (the caller's, for this meeting) answers the task the first one
// made, whatever happened to it since; 409 idempotency_conflict when its body
// asks for something else.
func (s *Service) CreateActionItem(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ActionItemInput, requestKey string) (TaskView, error) {
	c, team, m, err := s.manageMeeting(ctx, p, groupID, id)
	if err != nil {
		return TaskView{}, err
	}
	hash, err := ticket.RequestHash(requestKey)
	if err != nil {
		return TaskView{}, problem(http.StatusBadRequest, ticket.CodeRequestKeyTooLong, "the Idempotency-Key is longer than 128 characters")
	}
	body, err := in.digest()
	if err != nil {
		return TaskView{}, err
	}
	replay := func() (TaskView, bool, error) {
		made, asked, err := s.store.ActionItemOf(ctx, m.ID, c.id, hash)
		if errors.Is(err, ErrNotFound) {
			return TaskView{}, false, nil
		}
		if err != nil {
			return TaskView{}, false, err
		}
		if asked != body {
			return TaskView{}, false, problem(http.StatusConflict, CodeIdempotencyConflict, "the Idempotency-Key was used for another action item")
		}
		t, err := s.GetTask(ctx, p, groupID, made)
		return t, true, err
	}
	if hash != "" {
		if t, done, err := replay(); done || err != nil {
			return t, err
		}
	}
	switch {
	case in.Title == nil || cleanText(*in.Title, false) == "":
		return TaskView{}, fieldRequired("title")
	case in.UserID == nil || *in.UserID == uuid.Nil:
		return TaskView{}, fieldRequired("userId")
	case in.DueAt == nil || in.DueAt.IsZero():
		return TaskView{}, fieldRequired("dueAt")
	}
	now := s.now().UTC()
	t := Task{
		ID: uuid.New(), TeamGroupID: m.TeamGroupID, Title: cleanText(*in.Title, false), Description: cleanText(in.Description, true),
		DueAt: in.DueAt.UTC().Truncate(time.Minute), SubmissionType: SubmitNone, Status: TaskPublished, PublishedAt: &now,
		Scope: m.Scope, People: []uuid.UUID{*in.UserID}, CreatedBy: &c.id, CreatedAt: now, SourceMeeting: &TaskMeeting{ID: m.ID},
	}
	switch {
	case utf8.RuneCountInString(t.Title) > MaxTitle:
		return TaskView{}, fieldTooLong("title", MaxTitle)
	case utf8.RuneCountInString(t.Description) > MaxDescription:
		return TaskView{}, fieldTooLong("description", MaxDescription)
	case !t.DueAt.After(now):
		return TaskView{}, problem(http.StatusConflict, CodeTaskDuePassed, "the action item's due has passed")
	}
	expected, err := s.taskExpected(ctx, team, t, true)
	if err != nil {
		return TaskView{}, err
	}
	notInScope := problem(http.StatusBadRequest, CodePeopleInvalid, "the person is not in the meeting's scope")
	if !containsID(expected, *in.UserID) {
		return TaskView{}, notInScope
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return TaskView{}, err
	}
	t.SeasonID = seasonFor(seasons, t.DueAt)
	switch err := s.store.CreateActionItem(ctx, m.ID, t, *in.UserID, c.id, hash, body, now); {
	case errors.Is(err, errErased):
		return TaskView{}, notInScope
	case errors.Is(err, errConflict):
		// The same request, sent at once, came first.
		t, done, err := replay()
		if err == nil && !done {
			err = ErrNotFound
		}
		return t, err
	case err != nil:
		return TaskView{}, err
	}
	return s.GetTask(ctx, p, groupID, t.ID)
}

// MinutesQuery narrows the search (GET …/minutes).
type MinutesQuery struct {
	// Text is looked for in the meetings' titles, agendas, notes and
	// decisions, the Turkish letters and the case aside; empty finds all.
	Text     string
	SeasonID *uuid.UUID
}

// FoundMinutes is a meeting whose minutes the search found.
type FoundMinutes struct {
	MeetingID   uuid.UUID    `json:"meetingId"`
	Title       string       `json:"title"`
	StartsAt    time.Time    `json:"startsAt"`
	SeasonID    *uuid.UUID   `json:"seasonId"`
	Scope       []string     `json:"scope"`
	State       MinutesState `json:"state"`
	PublishedAt *time.Time   `json:"publishedAt"`
	// Excerpt is the first line that holds the text; empty when only the
	// title does, or without a text.
	Excerpt string `json:"excerpt"`
	lines   []string
}

// SearchMinutes finds the minutes of groupID's meetings the caller reads,
// the latest meeting first, at most MaxMinutesFound: a draft for its managers
// only.
func (s *Service) SearchMinutes(ctx context.Context, p authz.Principal, groupID string, q MinutesQuery) ([]FoundMinutes, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	text := strings.TrimSpace(q.Text)
	all, err := s.store.SearchMinutes(ctx, uuid.MustParse(team.ID), text, q.SeasonID)
	if err != nil {
		return nil, err
	}
	out := []FoundMinutes{}
	decided := map[string]Access{}
	for _, f := range all {
		key := strings.Join(f.Scope, ",")
		a, ok := decided[key]
		if !ok {
			if a, err = s.recordAccess(ctx, c, team, f.Scope); err != nil {
				return nil, err
			}
			decided[key] = a
		}
		if !a.Manage && (!a.Read || f.State != MinutesPublished) {
			continue
		}
		f.Excerpt = excerpt(f.lines, text)
		if out = append(out, f); len(out) == MaxMinutesFound {
			break
		}
	}
	return out, nil
}

// excerpt is the first line that holds text, cut to 200 characters.
func excerpt(lines []string, text string) string {
	if text == "" {
		return ""
	}
	want := user.FoldName(text)
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(user.FoldName(l), want) })
	if i < 0 {
		return ""
	}
	line := []rune(strings.TrimSpace(lines[i]))
	if len(line) > maxExcerpt {
		return string(line[:maxExcerpt-1]) + "…"
	}
	return string(line)
}
