package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The attendance's windows (ADR 0096 karar 4).
const (
	// OpenBefore: the attendance opens 15 minutes before the start at the
	// earliest.
	OpenBefore = 15 * time.Minute
	// CloseAfter: the job closes an attendance left open two hours past
	// the meeting's end (or its opening, if later).
	CloseAfter = 2 * time.Hour
	// FailureWindow and MaxFailures: five wrong codes in ten minutes, then
	// 429 until the oldest of them is ten minutes old.
	FailureWindow = 10 * time.Minute
	MaxFailures   = 5
	// MaxNote is an absence notice's note.
	MaxNote = 200
)

// RateLimitError is the check-in refused for too many wrong codes.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string { return "workspace: " + CodeRateLimited }

// AmbiguousError: the code is valid at more than one open meeting of the
// caller's scopes (one in a million); the caller picks one.
type AmbiguousError struct {
	Options []CheckInMeeting
}

func (e *AmbiguousError) Error() string { return "workspace: " + CodeAmbiguous }

// withMine fills each view's Mine: the caller's row and notice, for the
// meetings whose scope they are in or where they have a row.
func (s *Service) withMine(ctx context.Context, c *caller, views []MeetingView) error {
	if !c.person || len(views) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(views))
	for _, v := range views {
		ids = append(ids, v.ID)
	}
	rows, notices, err := s.store.Mine(ctx, c.id, ids)
	if err != nil {
		return err
	}
	for i := range views {
		v := &views[i]
		row, has := rows[v.ID]
		if !has && !v.Can["self"] {
			continue
		}
		mine := &MyAttendance{Status: AttendancePending}
		if has {
			at := row.MarkedAt
			mine.Status, mine.Source, mine.MarkedAt = row.Status, row.Source, &at
		} else if v.Status == StatusClosed || v.Status == StatusCancelled {
			// Not expected at the close (they joined later), or cancelled.
			continue
		}
		if n, ok := notices[v.ID]; ok {
			n := n
			mine.Notice = &n
		}
		mine.AwaitingCode = v.Status == StatusOpen && !has
		v.Mine = mine
	}
	return nil
}

// OpenAttendance opens a scheduled meeting's attendance: from 15 minutes
// before its start, its managers only.
func (s *Service) OpenAttendance(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MeetingView, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MeetingView{}, err
	}
	if !a.Manage {
		return MeetingView{}, ErrForbidden
	}
	if m.ArchivedAt != nil || m.Status != StatusScheduled {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotScheduled, "only a scheduled meeting's attendance opens")
	}
	now := s.now().UTC()
	if now.Before(m.StartsAt.Add(-OpenBefore)) {
		return MeetingView{}, problem(http.StatusConflict, CodeAttendanceNotYet, "the attendance opens 15 minutes before the start")
	}
	secret, err := newCodeSecret()
	if err != nil {
		return MeetingView{}, err
	}
	if err := s.store.OpenMeeting(ctx, m.TeamGroupID, m.ID, secret, c.id, now); errors.Is(err, errConflict) {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotScheduled, "the meeting changed meanwhile")
	} else if err != nil {
		return MeetingView{}, err
	}
	return s.GetMeeting(ctx, p, groupID, id)
}

// CloseAttendance closes an open meeting's attendance (ADR 0096 karar 4):
// the people of its scope now, its Leaders as the meeting says, are the
// ones expected; each without a row is Absent, or Excused when they sent an
// absence notice and the Team counts notices. Who joins later is not
// expected; who left keeps their row.
func (s *Service) CloseAttendance(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (MeetingView, error) {
	c, team, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return MeetingView{}, err
	}
	if !a.Manage {
		return MeetingView{}, ErrForbidden
	}
	if m.Status != StatusOpen {
		return MeetingView{}, problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open")
	}
	by := c.id
	if err := s.close(ctx, team, m, &by); err != nil {
		return MeetingView{}, err
	}
	return s.GetMeeting(ctx, p, groupID, id)
}

// close closes m's attendance; by nil is the job's.
func (s *Service) close(ctx context.Context, team identity.WorkspaceGroup, m Meeting, by *uuid.UUID) error {
	expected, err := s.expected(ctx, team, m, true)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, 0, len(expected))
	for _, p := range expected {
		ids = append(ids, p.ID)
	}
	err = s.store.CloseMeeting(ctx, m.ID, ids, SettingsOf(team.Attributes).AbsenceNoticeExcused, by, s.now().UTC())
	if errors.Is(err, errConflict) {
		return problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open")
	}
	return err
}

// expected are the people of m's scope now (its Groups and every Group
// under them; the Leader groups when m counts its Leaders), each once. A
// scope Group that is gone, no Team any more, or under another Team now,
// is left out; a scope left with none expects nobody. fresh is the
// close's: it reads the members again, and a scope Group whose own path is
// still a Team's but that is not read as one of this Team's (a tree
// changing under the read) is ErrUnavailable, as what the close freezes is
// never decided on it.
func (s *Service) expected(ctx context.Context, team identity.WorkspaceGroup, m Meeting, fresh bool) ([]identity.Person, error) {
	groups := []identity.WorkspaceGroup{team}
	if len(m.Scope) > 0 {
		groups = nil
		for _, id := range m.Scope {
			g, err := s.dir.WorkspaceGroup(ctx, id)
			if errors.Is(err, identity.ErrNotFound) {
				if fresh {
					if err := s.gone(ctx, id); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err != nil {
				return nil, unavailable(err)
			}
			if g.TopTeamID == team.ID && team.Contains(g.Path) {
				groups = append(groups, g)
			}
		}
	}
	seen := map[uuid.UUID]bool{}
	var out []identity.Person
	for _, g := range groups {
		people, err := s.dir.WorkspaceScopeMembers(ctx, g, m.LeadersIncluded, fresh)
		if err != nil {
			return nil, unavailable(err)
		}
		for _, p := range people {
			if !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Code is the attendance code on the meeting's screen.
type Code struct {
	MeetingID   uuid.UUID `json:"meetingId"`
	Code        string    `json:"code"`
	SlotSeconds int       `json:"slotSeconds"`
	// ValidUntil is when the code leaves the screen; it is accepted one
	// slot longer.
	ValidUntil  time.Time `json:"validUntil"`
	SecondsLeft int       `json:"secondsLeft"`
}

// Code answers an open meeting's code of now: its managers only (a reader
// does not take the attendance).
func (s *Service) Code(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (Code, error) {
	_, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return Code{}, err
	}
	if !a.Manage {
		return Code{}, ErrForbidden
	}
	if m.Status != StatusOpen || len(m.codeSecret) == 0 {
		return Code{}, problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open")
	}
	now := s.now().UTC()
	slot := slotOf(now)
	until := time.Unix((slot+1)*int64(CodeSlot/time.Second), 0).UTC()
	return Code{
		MeetingID: m.ID, Code: codeAt(m.codeSecret, m.ID, slot), SlotSeconds: int(CodeSlot / time.Second),
		ValidUntil: until, SecondsLeft: int(until.Sub(now).Round(time.Second) / time.Second),
	}, nil
}

// CheckInInput is POST /v1/workspaces/check-in.
type CheckInInput struct {
	Code string `json:"code"`
	// Via is "code" (typed, the default) or "qr" (the screen's QR).
	Via string `json:"via"`
	// MeetingID picks one of an ambiguous answer's options.
	MeetingID *uuid.UUID `json:"meetingId"`
}

// CheckInMeeting names a meeting in a check-in's answer.
type CheckInMeeting struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	StartsAt time.Time `json:"startsAt"`
	EndsAt   time.Time `json:"endsAt"`
	Team     TeamRef   `json:"team"`
}

// CheckInResult is a check-in's answer.
type CheckInResult struct {
	Meeting  CheckInMeeting   `json:"meeting"`
	Status   AttendanceStatus `json:"status"`
	MarkedAt time.Time        `json:"markedAt"`
	// Already: the person had a row (their earlier check-in, a manager's
	// mark); it stays as it was.
	Already bool `json:"already"`
}

// CheckIn takes the caller's own attendance with a meeting's code (ADR 0096
// karar 4): the person's Teams now, their open meetings, the code, then
// the scope. Present, or Late past the start plus the meeting's late
// minutes. Five wrong codes in ten minutes stop the person for the rest of
// the ten minutes.
func (s *Service) CheckIn(ctx context.Context, p authz.Principal, in CheckInInput) (CheckInResult, error) {
	if !s.config.Enabled() {
		return CheckInResult{}, ErrNotFound
	}
	c := s.callerOf(p)
	if !c.person {
		return CheckInResult{}, ErrForbidden
	}
	source := SourceCode
	switch in.Via {
	case "", SourceCode:
	case SourceQR:
		source = SourceQR
	default:
		return CheckInResult{}, invalid("via")
	}
	now := s.now().UTC()
	// The attempt counts as a wrong code before its code is looked at, under
	// the person's lock: five sent at once never pass together. Unless it
	// turns out wrong, it is taken back.
	taken, oldest, err := s.store.ReserveAttempt(ctx, c.id, now, now.Add(-FailureWindow), MaxFailures)
	if err != nil {
		return CheckInResult{}, err
	}
	if !taken {
		wait := oldest.Add(FailureWindow).Sub(now)
		if wait < time.Second {
			wait = time.Second
		}
		return CheckInResult{}, &RateLimitError{RetryAfter: wait}
	}
	wrong := false
	defer func() {
		if wrong {
			return
		}
		if err := s.store.ReleaseAttempt(context.WithoutCancel(ctx), c.id, now); err != nil {
			s.logf("team workspace: check-in attempt not taken back: %v", err)
		}
	}()
	fail := func(code, detail string) (CheckInResult, error) {
		wrong = true
		return CheckInResult{}, problem(http.StatusUnprocessableEntity, code, detail)
	}
	code := strings.TrimSpace(in.Code)
	if !validCodeFormat(code) {
		return fail(CodeCodeInvalid, "the code is six digits")
	}
	teams, err := s.workTeams(ctx, c)
	if err != nil {
		return CheckInResult{}, err
	}
	groups := map[uuid.UUID]identity.WorkspaceGroup{}
	ids := make([]uuid.UUID, 0, len(teams))
	for _, t := range teams {
		team, err := s.team(ctx, t.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return CheckInResult{}, err
		}
		id := uuid.MustParse(team.ID)
		groups[id] = team
		ids = append(ids, id)
	}
	candidates, err := s.store.CheckInCandidates(ctx, ids, now.Add(-ExpiredLookback))
	if err != nil {
		return CheckInResult{}, err
	}
	var valid []Meeting
	expired, closed := false, false
	for _, m := range candidates {
		if in.MeetingID != nil && m.ID != *in.MeetingID {
			continue
		}
		switch match := matchCode(m.codeSecret, m.ID, code, now); {
		case match == codeNoMatch:
		case m.Status == StatusClosed:
			closed = true
		case match == codeValid:
			valid = append(valid, m)
		default:
			expired = true
		}
	}
	if len(valid) == 0 {
		switch {
		case closed:
			return CheckInResult{}, problem(http.StatusConflict, CodeMeetingClosed, "the meeting's attendance is closed")
		case expired:
			// A real code of an older slot (a slow network, a screenshot)
			// tells a guesser nothing: it is taken back, not counted.
			return CheckInResult{}, problem(http.StatusUnprocessableEntity, CodeCodeExpired, "the code is no longer valid; enter the one on the screen now")
		}
		return fail(CodeCodeInvalid, "no open meeting of your Teams has this code")
	}
	var mine []Meeting
	for _, m := range valid {
		a, err := s.recordAccess(ctx, c, groups[m.TeamGroupID], m.Scope)
		if err != nil {
			return CheckInResult{}, err
		}
		if a.InScope {
			mine = append(mine, m)
		}
	}
	switch {
	case len(mine) == 0:
		return CheckInResult{}, problem(http.StatusForbidden, CodeNotInScope, "you are not in this meeting's scope")
	case len(mine) > 1:
		options := make([]CheckInMeeting, 0, len(mine))
		for _, m := range mine {
			options = append(options, checkInMeetingOf(m, groups[m.TeamGroupID]))
		}
		return CheckInResult{}, &AmbiguousError{Options: options}
	}
	m := mine[0]
	status := AttendancePresent
	if now.After(m.StartsAt.Add(time.Duration(m.LateAfterMinutes) * time.Minute)) {
		status = AttendanceLate
	}
	row, made, err := s.store.CheckIn(ctx, m.ID, c.id, status, source, now)
	if errors.Is(err, errConflict) {
		return CheckInResult{}, problem(http.StatusConflict, CodeMeetingClosed, "the meeting's attendance is closed")
	}
	if errors.Is(err, errErased) {
		return CheckInResult{}, problem(http.StatusConflict, CodeAttendanceNotRecorded, "the account is being erased")
	}
	if err != nil {
		return CheckInResult{}, err
	}
	return CheckInResult{Meeting: checkInMeetingOf(m, groups[m.TeamGroupID]), Status: row.Status, MarkedAt: row.MarkedAt, Already: !made}, nil
}

func checkInMeetingOf(m Meeting, team identity.WorkspaceGroup) CheckInMeeting {
	return CheckInMeeting{ID: m.ID, Title: m.Title, StartsAt: m.StartsAt, EndsAt: m.EndsAt, Team: refOf(team)}
}

// AttendanceView is GET …/meetings/{id}/attendance.
type AttendanceView struct {
	MeetingID uuid.UUID      `json:"meetingId"`
	Status    Status         `json:"status"`
	Counts    map[string]int `json:"counts"`
	// Rows are everyone's, for the meeting's managers and Privileged
	// readers; nil for a member, who sees only the counts and their own
	// (ADR 0096 karar 11).
	Rows []AttendanceLine `json:"rows"`
	Mine *MyAttendance    `json:"mine"`
}

// AttendanceLine is one person's line in the list.
type AttendanceLine struct {
	UserID    *uuid.UUID `json:"userId"`
	FirstName string     `json:"firstName"`
	LastName  string     `json:"lastName"`
	// Erased: the person's account is erased. Removed: the row is kept as
	// a count past the time it names a person.
	Erased   bool             `json:"erased"`
	Removed  bool             `json:"removed"`
	Status   AttendanceStatus `json:"status"`
	Source   string           `json:"source,omitempty"`
	MarkedAt *time.Time       `json:"markedAt,omitempty"`
	Notice   *Notice          `json:"notice"`
}

// Attendance answers a meeting's attendance: while it is not closed the
// people expected now with their rows (pending without one); once closed,
// its rows.
func (s *Service) Attendance(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (AttendanceView, error) {
	c, team, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return AttendanceView{}, err
	}
	rows, err := s.store.Rows(ctx, m.ID)
	if err != nil {
		return AttendanceView{}, err
	}
	notices, err := s.store.Notices(ctx, m.ID)
	if err != nil {
		return AttendanceView{}, err
	}
	byUser := map[uuid.UUID]AttendanceRow{}
	// Never nil: a manager's list with nobody on it is [], not null.
	lines := []AttendanceLine{}
	for _, r := range rows {
		if r.UserID != nil {
			byUser[*r.UserID] = r
		}
	}
	// The people of the scope now: the lines still pending while the
	// attendance is not closed, and the names of those who never signed
	// in to core. Once closed the rows stand alone: a scope that cannot be
	// read then only leaves such names out.
	names := map[uuid.UUID]identity.Person{}
	open := m.Status == StatusScheduled || m.Status == StatusOpen
	expected, err := s.expected(ctx, team, m, false)
	if err != nil && open {
		return AttendanceView{}, err
	}
	// Nobody whose account is being erased is awaited: no row would be
	// written for them (the close, a check-in, a mark).
	var erasing map[uuid.UUID]bool
	if open {
		ids := make([]uuid.UUID, 0, len(expected))
		for _, person := range expected {
			if _, ok := byUser[person.ID]; !ok {
				ids = append(ids, person.ID)
			}
		}
		if erasing, err = s.store.Erasing(ctx, ids); err != nil {
			return AttendanceView{}, err
		}
	}
	for _, person := range expected {
		names[person.ID] = person
		if _, ok := byUser[person.ID]; !ok && open && !erasing[person.ID] {
			id := person.ID
			lines = append(lines, AttendanceLine{UserID: &id, Status: AttendancePending})
		}
	}
	for _, r := range rows {
		at := r.MarkedAt
		lines = append(lines, AttendanceLine{UserID: r.UserID, Status: r.Status, Source: r.Source, MarkedAt: &at, Erased: r.UserID == nil && !r.removed, Removed: r.removed})
	}
	out := AttendanceView{MeetingID: m.ID, Status: m.Status, Counts: map[string]int{
		string(AttendancePresent): 0, string(AttendanceLate): 0, string(AttendanceExcused): 0,
		string(AttendanceAbsent): 0, string(AttendancePending): 0, "notices": 0,
	}}
	// The notices of the people on the list only: one sent by a person
	// the scope no longer holds (narrowed since) is no one's here.
	for _, l := range lines {
		out.Counts[string(l.Status)]++
		if l.UserID != nil {
			if _, ok := notices[*l.UserID]; ok {
				out.Counts["notices"]++
			}
		}
	}
	if a.InScope || byUser[c.id].UserID != nil {
		views := []MeetingView{{Meeting: m, Can: map[string]bool{"self": a.InScope}}}
		if err := s.withMine(ctx, c, views); err != nil {
			return AttendanceView{}, err
		}
		out.Mine = views[0].Mine
	}
	if !a.Manage && !c.privRead {
		return out, nil
	}
	var ids []uuid.UUID
	for _, l := range lines {
		if l.UserID != nil {
			ids = append(ids, *l.UserID)
		}
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return AttendanceView{}, err
	}
	for i := range lines {
		l := &lines[i]
		if l.UserID == nil {
			continue
		}
		if person, ok := people[*l.UserID]; ok {
			l.FirstName, l.LastName, l.Erased = person.FirstName, person.LastName, person.Erased
		} else if person, ok := names[*l.UserID]; ok {
			l.FirstName, l.LastName = person.FirstName, person.LastName
		}
		if n, ok := notices[*l.UserID]; ok {
			n := n
			l.Notice = &n
		}
	}
	slices.SortStableFunc(lines, func(x, y AttendanceLine) int {
		if c := strings.Compare(strings.ToLower(x.FirstName+" "+x.LastName), strings.ToLower(y.FirstName+" "+y.LastName)); c != 0 {
			return c
		}
		return 0
	})
	out.Rows = lines
	return out, nil
}

// Mark writes a manager's status for a person (ADR 0096 karar 4): while
// the attendance is open, a person of the scope now or one with a row;
// once closed, a person with a row; never one whose account is being
// erased or is erased (409 not_expected). Every change keeps who, when,
// and the old and new status. A Privileged reader (DK) writes none.
func (s *Service) Mark(ctx context.Context, p authz.Principal, groupID string, id, userID uuid.UUID, status AttendanceStatus) (AttendanceRow, error) {
	c, team, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return AttendanceRow{}, err
	}
	if !a.Manage {
		return AttendanceRow{}, ErrForbidden
	}
	if !ValidStatus(status) {
		return AttendanceRow{}, invalid("status")
	}
	if m.Status != StatusOpen && m.Status != StatusClosed {
		return AttendanceRow{}, problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open or closed")
	}
	rows, err := s.store.Rows(ctx, m.ID)
	if err != nil {
		return AttendanceRow{}, err
	}
	known := slices.ContainsFunc(rows, func(r AttendanceRow) bool { return r.UserID != nil && *r.UserID == userID })
	if !known && m.Status == StatusOpen {
		expected, err := s.expected(ctx, team, m, false)
		if err != nil {
			return AttendanceRow{}, err
		}
		known = slices.ContainsFunc(expected, func(p identity.Person) bool { return p.ID == userID })
	}
	if !known {
		return AttendanceRow{}, problem(http.StatusConflict, CodeAttendanceNotRecorded, "the person is not expected at this meeting")
	}
	basis := "privileged"
	if a.Leader {
		basis = "leader"
	}
	row, err := s.store.Mark(ctx, m.ID, userID, status, c.id, basis, s.now().UTC())
	if errors.Is(err, errConflict) {
		return AttendanceRow{}, problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open or closed")
	}
	if errors.Is(err, errErased) {
		return AttendanceRow{}, problem(http.StatusConflict, CodeAttendanceNotRecorded, "the person's account is being erased")
	}
	return row, err
}

// Changes are a meeting's attendance changes, for its managers and
// Privileged readers.
func (s *Service) Changes(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) ([]Change, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return nil, err
	}
	if !a.Manage && !c.privRead {
		return nil, ErrForbidden
	}
	return s.store.Changes(ctx, m.ID)
}

// PutNotice writes the caller's own "Katılamayacağım" with a short note,
// before the attendance closes; only for a meeting whose scope they are in.
// The note should hold no health detail (the panel says so): the
// status is only Excused, and the note goes 30 days after the meeting.
func (s *Service) PutNotice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, note string) (Notice, error) {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return Notice{}, err
	}
	if !a.InScope {
		return Notice{}, ErrForbidden
	}
	note = cleanText(note, false)
	if utf8.RuneCountInString(note) > MaxNote {
		return Notice{}, invalid("note")
	}
	n, err := s.store.PutNotice(ctx, m.ID, c.id, note, s.now().UTC())
	if errors.Is(err, errConflict) {
		return Notice{}, problem(http.StatusConflict, CodeMeetingNotEditable, "the meeting's attendance is closed or the meeting cancelled")
	}
	return n, err
}

// DeleteNotice takes the caller's notice back before the attendance closes.
func (s *Service) DeleteNotice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) error {
	c, _, m, a, err := s.meeting(ctx, p, groupID, id)
	if err != nil {
		return err
	}
	if !a.InScope {
		return ErrForbidden
	}
	// A closed or cancelled meeting's notices stay as they were: 409, as
	// PutNotice answers, not the 404 of a notice that is not there.
	if m.Status != StatusScheduled && m.Status != StatusOpen {
		return problem(http.StatusConflict, CodeMeetingNotEditable, "the meeting's attendance is closed or the meeting cancelled")
	}
	return s.store.DeleteNotice(ctx, m.ID, c.id)
}

// closeDue closes the attendances left open two hours past their end,
// those whose workspace is no longer open too (closeOutside). A meeting
// whose Team cannot be read is left for the next run.
func (s *Service) closeDue(ctx context.Context) int {
	due, err := s.store.DueToClose(ctx, s.now().UTC())
	if err != nil {
		s.logf("team workspace: attendance close job: %v", err)
		return 0
	}
	closed := 0
	for _, m := range due {
		team, err := s.team(ctx, m.TeamGroupID.String())
		switch {
		case err == nil:
			err = s.close(ctx, team, m, nil)
		case errors.Is(err, ErrNotFound):
			err = s.closeOutside(ctx, m)
		default:
			continue
		}
		if err != nil {
			var refused *ProblemError
			if !errors.As(err, &refused) {
				s.logf("team workspace: attendance of meeting %s: %v", m.ID, err)
			}
			continue
		}
		closed++
	}
	return closed
}

// closeOutside closes a due meeting whose workspace is no longer open, on
// what Keycloak answers for certain. A Team still a top Team (it left the
// pilot) closes as any other: the people of its scope now are expected.
// One whose Group Keycloak no longer knows (deleted), whose own path is no
// Team's (moved out of the members' tree, renamed a Leader group's name),
// or that is under another top Team now (moved), closes with the rows it
// has: nobody else is expected, as nobody can be read. Anything else
// (Keycloak failing, a tree changing under the read) leaves the meeting
// open for the next run, a day at most (closeStale).
func (s *Service) closeOutside(ctx context.Context, m Meeting) error {
	id := m.TeamGroupID.String()
	g, err := s.dir.WorkspaceGroup(ctx, id)
	switch {
	case err == nil && g.TopTeam():
		return s.close(ctx, g, m, nil)
	case errors.Is(err, identity.ErrNotFound):
		if err := s.gone(ctx, id); err != nil {
			return err
		}
	case err != nil:
		return unavailable(err)
	}
	err = s.store.CloseMeeting(ctx, m.ID, nil, false, nil, s.now().UTC())
	if errors.Is(err, errConflict) {
		return problem(http.StatusConflict, CodeMeetingNotOpen, "the attendance is not open")
	}
	return err
}

// gone answers nil when the Group id is certainly no Team of this
// workspace: a Group the workspace's read did not find is read again by id
// alone, and Keycloak no longer knows it or its own path is no Team's.
// One whose path is still a Team's (a tree changing under the read) or
// that cannot be read is ErrUnavailable.
func (s *Service) gone(ctx context.Context, id string) error {
	gone, err := s.dir.WorkspaceGroupGone(ctx, id)
	if err != nil {
		return unavailable(err)
	}
	if !gone {
		return unavailable(fmt.Errorf("group %s is still a Team in Keycloak but its ancestors disagree", id))
	}
	return nil
}

// StaleAfter is the safety net past a meeting's end (or its late opening):
// an attendance still open then closes with the rows it has.
const StaleAfter = 24 * time.Hour

// closeStale closes every attendance still open a day past its end (or its
// opening, if later): one whose Team or scope Keycloak never answered for
// certain since, so the regular close left it. It closes with the rows it
// has, nobody else expected, and each is logged. Not bound by the regular
// close's batch, so such meetings never hold its places for long.
func (s *Service) closeStale(ctx context.Context) int {
	now := s.now().UTC()
	ids, err := s.store.CloseStale(ctx, now.Add(-StaleAfter), now)
	if err != nil {
		s.logf("team workspace: stale attendance close: %v", err)
		return 0
	}
	for _, id := range ids {
		s.logf("team workspace: meeting %s closed a day past its end with the rows it has: its Team or scope could not be read for certain", id)
	}
	return len(ids)
}
