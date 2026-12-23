package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// The report's windows and limits (docs/team-workspace.md "Report").
const (
	// ReportWindowLength is the "last four weeks": an active member's, the
	// recent rate's and the missing tasks'.
	ReportWindowLength = 28 * 24 * time.Hour
	// AbsentRun and MissingTasks are when a member needs attention.
	AbsentRun    = 3
	MissingTasks = 2
	// reportLimit bounds the meetings and the tasks one report reads: a
	// Season of a Team has a few hundred.
	reportLimit = 5000
)

// ReportQuery is a report's period and scope: a Season, the starts of the
// meetings (dues of the tasks) from From up to To, or both; none is the
// Season of now. Scope is a Sub-team's id, "" (or the Team's) the whole
// Team.
type ReportQuery struct {
	SeasonID *uuid.UUID
	From, To *time.Time
	Scope    string
}

// ReportPeriod is what a report covers. AsOf is now, or the period's end
// once it is over: the last four weeks are counted back from it.
type ReportPeriod struct {
	SeasonID *uuid.UUID `json:"seasonId"`
	From     *time.Time `json:"from"`
	To       *time.Time `json:"to"`
	AsOf     time.Time  `json:"asOf"`
	// NoSeason: nothing was asked for and no Season holds today, so no
	// meeting and no task is counted, rather than every year's.
	NoSeason bool `json:"noSeason"`
}

// AttendanceTally counts attendance rows. Rate is (Present + Late) /
// (Present + Late + Absent), null with nothing to divide by.
type AttendanceTally struct {
	Present int      `json:"present"`
	Late    int      `json:"late"`
	Excused int      `json:"excused"`
	Absent  int      `json:"absent"`
	Rate    *float64 `json:"rate"`
}

func (t *AttendanceTally) add(st AttendanceStatus) { t.addN(st, 1) }

// addN counts n rows of st.
func (t *AttendanceTally) addN(st AttendanceStatus, n int) {
	switch st {
	case AttendancePresent:
		t.Present += n
	case AttendanceLate:
		t.Late += n
	case AttendanceExcused:
		t.Excused += n
	case AttendanceAbsent:
		t.Absent += n
	}
	t.Rate = rateOf(t.Present, t.Late, t.Absent)
}

// AttendanceTrend is a tally with the last four weeks beside the four
// before them; Change is their rates' difference, null when either has
// none.
type AttendanceTrend struct {
	AttendanceTally
	Recent   AttendanceTally `json:"recent"`
	Previous AttendanceTally `json:"previous"`
	Change   *float64        `json:"change"`
}

func (t *AttendanceTrend) addAt(st AttendanceStatus, at, asOf time.Time) { t.addNAt(st, 1, at, asOf) }

// addNAt counts n rows of st of a meeting that started at at.
func (t *AttendanceTrend) addNAt(st AttendanceStatus, n int, at, asOf time.Time) {
	t.addN(st, n)
	recent, previous := asOf.Add(-ReportWindowLength), asOf.Add(-2*ReportWindowLength)
	switch {
	case !at.Before(asOf):
	case !at.Before(recent):
		t.Recent.addN(st, n)
	case !at.Before(previous):
		t.Previous.addN(st, n)
	}
	t.Change = nil
	if t.Recent.Rate != nil && t.Previous.Rate != nil {
		change := *t.Recent.Rate - *t.Previous.Rate
		t.Change = &change
	}
}

// TaskTally counts assignments. OnTime and Late are the ones submitted, by
// the last version; Missing none by the person's due; Pending none yet.
// Rate is OnTime / (OnTime + Late + Missing), null with nothing to divide
// by. OutOfScope are the ones of people no longer in the task's scope,
// counted nowhere else.
type TaskTally struct {
	OnTime     int      `json:"onTime"`
	Late       int      `json:"late"`
	Missing    int      `json:"missing"`
	Pending    int      `json:"pending"`
	Excused    int      `json:"excused"`
	OutOfScope int      `json:"outOfScope"`
	Rate       *float64 `json:"rate"`
}

// add counts a filled assignment (Assignment.fill).
func (t *TaskTally) add(a Assignment) { t.addN(a, 1) }

// addN counts n assignments like a.
func (t *TaskTally) addN(a Assignment, n int) {
	switch {
	case a.OutOfScope:
		t.OutOfScope += n
	case a.State == StateExcused:
		t.Excused += n
	case a.State == StateMissing:
		t.Missing += n
	case a.State == StateAssigned:
		t.Pending += n
	case a.Late:
		t.Late += n
	default:
		t.OnTime += n
	}
	t.rate()
}

func (t *TaskTally) rate() {
	t.Rate = nil
	if total := t.OnTime + t.Late + t.Missing; total > 0 {
		rate := float64(t.OnTime) / float64(total)
		t.Rate = &rate
	}
}

// Report is GET /v1/workspaces/{groupId}/report.
type Report struct {
	Team TeamRef `json:"team"`
	// Scope is the Sub-team the report is of; null for the whole Team.
	Scope      *TeamRef         `json:"scope"`
	Period     ReportPeriod     `json:"period"`
	Members    ReportMembers    `json:"members"`
	Attendance ReportAttendance `json:"attendance"`
	Tasks      ReportTasks      `json:"tasks"`
	Learning   ReportLearning   `json:"learning"`
	// Meetings are the closed meetings counted, by start: the matrix's
	// columns.
	Meetings []ReportMeeting `json:"meetings"`
	// People are the members now, then the former ones, each by name: the
	// matrix's rows.
	People []ReportPerson `json:"people"`
	// Alerts are the whole Team's, as of now whatever the period (alerts.go);
	// null in a Sub-team's report.
	Alerts []Alert `json:"alerts"`
	// ClubAverage is what the whole Team is compared with over a whole
	// Season; null in a Sub-team's report, with From or To and when it
	// could not be read.
	ClubAverage *ClubAverage `json:"clubAverage"`
}

// ReportMembers are the scope's people now. Active are those who came to a
// meeting of the Team, submitted a task of it or completed a module of its
// courses by hand since ActiveSince.
type ReportMembers struct {
	Total       int       `json:"total"`
	Active      int       `json:"active"`
	ActiveSince time.Time `json:"activeSince"`
}

// ReportAttendance is the attendance over the period, week by week.
type ReportAttendance struct {
	AttendanceTrend
	Weeks []ReportWeek `json:"weeks"`
}

// ReportWeek is a week's attendance: Week is its Monday in Istanbul
// ("2026-11-30"). A week without a meeting between two that have one is
// there too, its rate null.
type ReportWeek struct {
	Week     string `json:"week"`
	Meetings int    `json:"meetings"`
	AttendanceTally
}

// ReportMeeting is a closed meeting with its counts.
type ReportMeeting struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	StartsAt time.Time `json:"startsAt"`
	Scope    []string  `json:"scope"`
	AttendanceTally
}

// ReportTasks are the published tasks, archived ones too. Open is how many
// still wait for submissions (not archived, the due ahead).
type ReportTasks struct {
	TaskTally
	Open  int          `json:"open"`
	Items []ReportTask `json:"items"`
}

// ReportTask is a task with its counts.
type ReportTask struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	DueAt    time.Time `json:"dueAt"`
	Scope    []string  `json:"scope"`
	Archived bool      `json:"archived"`
	TaskTally
}

// ReportLearning is how the scope's people now stand in the Team's courses:
// of the modules begun by the period's AsOf, those each person of a course's
// scope (its Leader groups aside) completed by then. The Season and From
// narrow nothing here: a course is not a Season's.
type ReportLearning struct {
	LearningTally
	Modules []ReportModule `json:"modules"`
}

// ReportModule is a module with its counts.
type ReportModule struct {
	ID       uuid.UUID `json:"id"`
	CourseID uuid.UUID `json:"courseId"`
	Course   string    `json:"course"`
	Title    string    `json:"title"`
	StartsOn *string   `json:"startsOn"`
	LearningTally
}

// ReportPerson is a person's line. Former: they have a row or an
// assignment but are no longer in the report's scope.
type ReportPerson struct {
	UserID    uuid.UUID `json:"userId"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
	Former    bool      `json:"former"`
	// Active: they are one of ReportMembers.Active.
	Active     bool            `json:"active"`
	Attendance AttendanceTrend `json:"attendance"`
	// Meetings is their status by meeting id; a meeting they were not
	// expected at is absent from it.
	Meetings map[uuid.UUID]AttendanceStatus `json:"meetings"`
	Tasks    TaskTally                      `json:"tasks"`
	// Learning is of the modules they are expected to complete; empty for a
	// former member.
	Learning LearningTally `json:"learning"`
	// Attention is why the person needs their Leader's attention, for the
	// scope's managers and Privileged readers only; empty for none and for
	// a former member.
	Attention []Attention `json:"attention"`
}

// The reasons a member needs attention.
const (
	// AttentionAbsent: absent at their last AbsentRun meetings or more.
	AttentionAbsent = "absent_in_a_row"
	// AttentionMissing: MissingTasks or more missing among the tasks due
	// in the last four weeks.
	AttentionMissing = "missing_tasks"
)

// Attention is one reason with its count (meetings, tasks).
type Attention struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Progress is GET /v1/workspaces/{groupId}/members/{userId}/progress: one
// person's card. It has no Attention: the person reads it too.
type Progress struct {
	Team   TeamRef        `json:"team"`
	Period ReportPeriod   `json:"period"`
	Person ProgressPerson `json:"person"`
	// Attendance and Meetings are of the closed meetings they have a row
	// of, by start; Tasks and Assignments of the published tasks, by due.
	Attendance  AttendanceTrend      `json:"attendance"`
	Meetings    []ProgressMeeting    `json:"meetings"`
	Tasks       TaskTally            `json:"tasks"`
	Assignments []ProgressAssignment `json:"assignments"`
	Learning    ProgressLearning     `json:"learning"`
}

// ProgressLearning is the person's modules: those begun of the courses they
// are expected to complete, and any other they completed.
type ProgressLearning struct {
	LearningTally
	Modules []ProgressLearned `json:"modules"`
}

// ProgressLearned is a module with the person's completion; null for none.
// Expected ones alone are in the tally.
type ProgressLearned struct {
	ID       uuid.UUID   `json:"id"`
	CourseID uuid.UUID   `json:"courseId"`
	Course   string      `json:"course"`
	Title    string      `json:"title"`
	StartsOn *string     `json:"startsOn"`
	Expected bool        `json:"expected"`
	Done     *ModuleDone `json:"done"`
}

// ProgressPerson is who the card is of.
type ProgressPerson struct {
	UserID    uuid.UUID `json:"userId"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
	Former    bool      `json:"former"`
	Active    bool      `json:"active"`
}

// ProgressMeeting is a meeting with the person's status.
type ProgressMeeting struct {
	ID       uuid.UUID        `json:"id"`
	Title    string           `json:"title"`
	StartsAt time.Time        `json:"startsAt"`
	Status   AttendanceStatus `json:"status"`
}

// ProgressAssignment is a task with the person's assignment.
type ProgressAssignment struct {
	TaskID   uuid.UUID `json:"taskId"`
	Title    string    `json:"title"`
	MaxScore *int      `json:"maxScore"`
	// DueAt is the person's due; State, Late and Score are as in the
	// task's table.
	DueAt       time.Time  `json:"dueAt"`
	State       string     `json:"state"`
	Late        bool       `json:"late"`
	SubmittedAt *time.Time `json:"submittedAt"`
	Score       *int       `json:"score"`
	OutOfScope  bool       `json:"outOfScope"`
}

// reportData is what a report counts.
type reportData struct {
	team   identity.WorkspaceGroup
	scope  *identity.WorkspaceGroup
	period ReportPeriod
	now    time.Time
	// members are the scope's people now.
	members  map[uuid.UUID]identity.Person
	active   map[uuid.UUID]bool
	names    map[uuid.UUID]Person
	meetings []Meeting
	// rows are the meetings' rows that count, by meeting; no person on an
	// anonymous one.
	rows  map[uuid.UUID][]AttendanceRow
	tasks []Task
	// assignments are the tasks', filled at now, as the rows.
	assignments map[uuid.UUID][]Assignment
	learning    []learnedModule
}

// learnedModule is a module begun by the report's AsOf with who is expected
// to complete it and who did by then.
type learnedModule struct {
	Module
	course   Course
	expected map[uuid.UUID]bool
	done     map[uuid.UUID]ModuleDone
}

// learned reads the modules of the Team's courses begun by asOf, in order;
// with person, their completions alone.
func (s *Service) learned(ctx context.Context, team identity.WorkspaceGroup, asOf time.Time, person *uuid.UUID) ([]learnedModule, error) {
	courses, err := s.store.ListCourses(ctx, uuid.MustParse(team.ID), false)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(courses))
	for _, course := range courses {
		ids = append(ids, course.ID)
	}
	modules, err := s.store.Modules(ctx, ids, false)
	if err != nil {
		return nil, err
	}
	byCourse := map[uuid.UUID][]Module{}
	ids = ids[:0]
	for _, m := range modules {
		if m.started(asOf) {
			byCourse[m.CourseID] = append(byCourse[m.CourseID], m)
			ids = append(ids, m.ID)
		}
	}
	done, err := s.store.ModulesDone(ctx, ids, person)
	if err != nil {
		return nil, err
	}
	out := []learnedModule{}
	for _, course := range courses {
		if len(byCourse[course.ID]) == 0 {
			continue
		}
		expected, err := s.learners(ctx, team, course.Scope)
		if err != nil {
			return nil, err
		}
		for _, m := range byCourse[course.ID] {
			one := learnedModule{Module: m, course: course, expected: expected, done: map[uuid.UUID]ModuleDone{}}
			for _, d := range done[m.ID] {
				if d.userID != nil && !d.CompletedAt.After(asOf) {
					one.done[*d.userID] = d
				}
			}
			out = append(out, one)
		}
	}
	return out, nil
}

// Report answers a report of groupID's Team, or of a Sub-team of it: for
// who manages that scope (a Sub-team's Leader only theirs) and Privileged
// readers; a member is 403.
func (s *Service) Report(ctx context.Context, p authz.Principal, groupID string, q ReportQuery) (Report, error) {
	_, team, scope, err := s.reportScope(ctx, p, groupID, q.Scope)
	if err != nil {
		return Report{}, err
	}
	d, err := s.reportData(ctx, team, scope, q)
	if err != nil {
		return Report{}, err
	}
	out := d.report()
	if scope == nil {
		facts, err := s.teamFacts(ctx, []identity.WorkspaceGroup{team}, nil)
		if err != nil {
			return Report{}, err
		}
		out.Alerts = facts[team.ID].alerts(s.now().UTC())
		if out.ClubAverage, err = s.clubAverage(ctx, d.period); err != nil {
			// The Team's own numbers do not wait for the other Teams'; only a
			// request that is over ends here. The error may name a Group, so
			// the line says where it came from alone.
			if ctx.Err() != nil {
				return Report{}, err
			}
			source := "database"
			if errors.Is(err, ErrUnavailable) {
				source = "directory"
			}
			s.logf("team workspace: report without the club's average: %s not read", source)
			out.ClubAverage = nil
		}
	}
	return out, nil
}

// reportScope is the caller, the Team and the Sub-team of a report the
// caller may read; a nil scope is the whole Team.
func (s *Service) reportScope(ctx context.Context, p authz.Principal, groupID, scopeID string) (*caller, identity.WorkspaceGroup, *identity.WorkspaceGroup, error) {
	none := identity.WorkspaceGroup{}
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, none, nil, err
	}
	var groups []identity.WorkspaceGroup
	if scopeID != "" {
		if groups, err = s.scopeOf(ctx, team, []string{scopeID}); err != nil {
			return nil, none, nil, err
		}
	}
	a, err := c.access(ctx, team, groups)
	if err != nil {
		return nil, none, nil, err
	}
	if !a.Manage && !c.privRead {
		return nil, none, nil, ErrForbidden
	}
	if len(groups) == 0 {
		return c, team, nil, nil
	}
	return c, team, &groups[0], nil
}

// reportPeriod reads q's period. A Season asked for by its id is read
// archived too: its records are still there.
func (s *Service) reportPeriod(ctx context.Context, q ReportQuery) (ReportPeriod, error) {
	now := s.now().UTC()
	out := ReportPeriod{SeasonID: q.SeasonID, From: q.From, To: q.To, AsOf: now}
	if q.SeasonID == nil && q.From == nil && q.To == nil {
		seasons, err := s.seasons.List(ctx, false)
		if err != nil {
			return ReportPeriod{}, err
		}
		out.SeasonID = seasonFor(seasons, now)
		out.NoSeason = out.SeasonID == nil
	}
	ends := []*time.Time{q.To}
	if out.SeasonID != nil {
		item, err := s.seasons.GetIncludingArchived(ctx, *out.SeasonID)
		if err != nil && !errors.Is(err, season.ErrNotFound) {
			return ReportPeriod{}, err
		}
		if item.EndDate != nil {
			// Within the last day's week.
			end := seasonCloses(*item.EndDate)
			ends = append(ends, &end)
		}
	}
	for _, end := range ends {
		if end != nil && end.Before(out.AsOf) {
			out.AsOf = end.UTC()
		}
	}
	return out, nil
}

// holds reports whether at is in the period's From and To (the Season is
// the record's own).
func (p ReportPeriod) holds(at time.Time) bool {
	return (p.From == nil || !at.Before(*p.From)) && (p.To == nil || at.Before(*p.To))
}

// reportRecords are the Team's closed meetings and published tasks of the
// period; none when there is no Season to count.
func (s *Service) reportRecords(ctx context.Context, team identity.WorkspaceGroup, period ReportPeriod) ([]Meeting, []Task, error) {
	if period.NoSeason {
		return nil, nil, nil
	}
	teams := []uuid.UUID{uuid.MustParse(team.ID)}
	meetings, err := s.store.ListMeetings(ctx, MeetingFilter{
		Teams: teams, From: period.From, To: period.To, Statuses: []Status{StatusClosed}, SeasonID: period.SeasonID, Limit: reportLimit,
	})
	if err != nil {
		return nil, nil, err
	}
	tasks, err := s.store.ListTasks(ctx, TaskFilter{
		Teams: teams, Statuses: []TaskStatus{TaskPublished}, SeasonID: period.SeasonID, DueFrom: period.From, Archived: true, Limit: reportLimit,
	})
	if err != nil {
		return nil, nil, err
	}
	return slices.DeleteFunc(meetings, func(m Meeting) bool { return !period.holds(m.StartsAt) }),
		slices.DeleteFunc(tasks, func(t Task) bool { return !period.holds(t.DueAt) }), nil
}

// reach tells of a record's scope whether it reaches into group (the
// record is for people of it) and whether it lies inside it whole. A Group
// that is gone, or no longer the Team's, is in no Sub-team.
func (s *Service) reach(ctx context.Context, team, group identity.WorkspaceGroup) func(scope []string) (reaches, inside bool, err error) {
	paths := map[string]string{}
	path := func(id string) (string, error) {
		if got, ok := paths[id]; ok {
			return got, nil
		}
		g, err := s.dir.WorkspaceGroup(ctx, id)
		if err != nil && !errors.Is(err, identity.ErrNotFound) {
			return "", unavailable(err)
		}
		if err != nil || g.TopTeamID != team.ID || !team.Contains(g.Path) {
			g.Path = ""
		}
		paths[id] = g.Path
		return g.Path, nil
	}
	return func(scope []string) (bool, bool, error) {
		if len(scope) == 0 {
			return true, false, nil
		}
		reaches, inside := false, true
		for _, id := range scope {
			p, err := path(id)
			if err != nil {
				return false, false, err
			}
			if p == "" {
				inside = false
				continue
			}
			in := group.Contains(p)
			inside = inside && in
			reaches = reaches || in || strings.HasPrefix(group.Path, p+"/")
		}
		return reaches, inside && reaches, nil
	}
}

// reportData reads what a report of scope (nil: the whole Team) counts.
//
// The whole Team's counts every row and assignment. A Sub-team's counts
// its people's, at the Team's records too, and, of the records that are
// for that Sub-team alone, also those of the people who left it and the
// anonymous ones: another Sub-team's people never show in it.
func (s *Service) reportData(ctx context.Context, team identity.WorkspaceGroup, scope *identity.WorkspaceGroup, q ReportQuery) (*reportData, error) {
	period, err := s.reportPeriod(ctx, q)
	if err != nil {
		return nil, err
	}
	d := &reportData{
		team: team, scope: scope, period: period, now: s.now().UTC(), members: map[uuid.UUID]identity.Person{},
		rows: map[uuid.UUID][]AttendanceRow{}, assignments: map[uuid.UUID][]Assignment{},
	}
	group := team
	if scope != nil {
		group = *scope
	}
	people, err := s.dir.WorkspaceScopeMembers(ctx, group, true, false)
	if err != nil {
		return nil, unavailable(err)
	}
	meetings, tasks, err := s.reportRecords(ctx, team, period)
	if err != nil {
		return nil, err
	}
	meetingIDs := make([]uuid.UUID, 0, len(meetings))
	for _, m := range meetings {
		meetingIDs = append(meetingIDs, m.ID)
	}
	rows, err := s.store.RowsOf(ctx, meetingIDs, nil)
	if err != nil {
		return nil, err
	}
	taskIDs := make([]uuid.UUID, 0, len(tasks))
	for _, t := range tasks {
		taskIDs = append(taskIDs, t.ID)
	}
	assignments, err := s.store.Assignments(ctx, taskIDs)
	if err != nil {
		return nil, err
	}

	// A person whose account is being erased is nobody's line any more:
	// what is still theirs counts as an anonymous row.
	named := make([]uuid.UUID, 0, len(people))
	for _, p := range people {
		named = append(named, p.ID)
	}
	for _, list := range rows {
		for _, r := range list {
			if r.UserID != nil {
				named = append(named, *r.UserID)
			}
		}
	}
	for _, a := range assignments {
		if a.UserID != nil {
			named = append(named, *a.UserID)
		}
	}
	erasing, err := s.store.Erasing(ctx, named)
	if err != nil {
		return nil, err
	}
	if d.names, err = s.store.People(ctx, named); err != nil {
		return nil, err
	}
	for _, p := range people {
		if !erasing[p.ID] {
			d.members[p.ID] = p
		}
	}
	// counts tells whether what is person's counts, and whose it is, of a
	// record inside the report's scope or not.
	counts := func(person *uuid.UUID, inside bool) (*uuid.UUID, bool) {
		if person != nil && erasing[*person] {
			person = nil
		}
		if person != nil {
			if _, ok := d.members[*person]; ok {
				return person, true
			}
		}
		return person, inside
	}
	reach := func([]string) (bool, bool, error) { return true, true, nil }
	if scope != nil {
		reach = s.reach(ctx, team, *scope)
	}
	for _, m := range meetings {
		reaches, inside, err := reach(m.Scope)
		if err != nil {
			return nil, err
		}
		if !reaches {
			continue
		}
		d.meetings = append(d.meetings, m)
		for _, r := range rows[m.ID] {
			if who, ok := counts(r.UserID, inside); ok {
				r.UserID = who
				d.rows[m.ID] = append(d.rows[m.ID], r)
			}
		}
	}
	byTask := map[uuid.UUID][]Assignment{}
	for _, a := range assignments {
		byTask[a.TaskID] = append(byTask[a.TaskID], a)
	}
	for _, t := range tasks {
		reaches, inside, err := reach(t.Scope)
		if err != nil {
			return nil, err
		}
		if !reaches {
			continue
		}
		var kept []Assignment
		for _, a := range byTask[t.ID] {
			if who, ok := counts(a.UserID, inside); ok {
				a.UserID = who
				a.fill(t, d.now)
				kept = append(kept, a)
			}
		}
		// A task for named people reaches a Sub-team only through them.
		if scope != nil && len(t.People) > 0 && len(kept) == 0 {
			continue
		}
		d.tasks = append(d.tasks, t)
		d.assignments[t.ID] = kept
	}
	if d.learning, err = s.learned(ctx, team, period.AsOf, nil); err != nil {
		return nil, err
	}
	if d.active, err = s.store.ActiveSince(ctx, uuid.MustParse(team.ID), d.activeSince()); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *reportData) activeSince() time.Time { return d.now.Add(-ReportWindowLength) }

// report counts d.
func (d *reportData) report() Report {
	out := Report{
		Team: refOf(d.team), Period: d.period, Meetings: []ReportMeeting{},
		Members:    ReportMembers{Total: len(d.members), ActiveSince: d.activeSince()},
		Attendance: ReportAttendance{Weeks: []ReportWeek{}}, Tasks: ReportTasks{Items: []ReportTask{}},
		Learning: ReportLearning{Modules: []ReportModule{}},
	}
	if d.scope != nil {
		ref := refOf(*d.scope)
		out.Scope = &ref
	}
	people := d.people()
	for _, m := range d.meetings {
		line := ReportMeeting{ID: m.ID, Title: m.Title, StartsAt: m.StartsAt, Scope: m.Scope}
		week := weekOf(&out.Attendance.Weeks, m.StartsAt)
		week.Meetings++
		for _, r := range d.rows[m.ID] {
			line.add(r.Status)
			week.add(r.Status)
			out.Attendance.addAt(r.Status, m.StartsAt, d.period.AsOf)
			if r.UserID != nil {
				person := people[*r.UserID]
				person.Meetings[m.ID] = r.Status
				person.Attendance.addAt(r.Status, m.StartsAt, d.period.AsOf)
			}
		}
		out.Meetings = append(out.Meetings, line)
	}
	missing := map[uuid.UUID]int{}
	for _, t := range d.tasks {
		line := ReportTask{ID: t.ID, Title: t.Title, DueAt: t.DueAt, Scope: t.Scope, Archived: t.ArchivedAt != nil}
		for _, a := range d.assignments[t.ID] {
			line.add(a)
			out.Tasks.add(a)
			if a.UserID == nil {
				continue
			}
			people[*a.UserID].Tasks.add(a)
			if a.State == StateMissing && !a.OutOfScope && !a.DueAt.Before(d.period.AsOf.Add(-ReportWindowLength)) {
				missing[*a.UserID]++
			}
		}
		if t.open() && t.DueAt.After(d.now) {
			out.Tasks.Open++
		}
		out.Tasks.Items = append(out.Tasks.Items, line)
	}
	for _, m := range d.learning {
		line := ReportModule{ID: m.ID, CourseID: m.CourseID, Course: m.course.Title, Title: m.Title, StartsOn: m.StartsOn}
		for id := range d.members {
			if !m.expected[id] {
				continue
			}
			_, done := m.done[id]
			line.add(done)
			out.Learning.add(done)
			people[id].Learning.add(done)
		}
		// A course for another Sub-team has nobody of this report.
		if line.Total > 0 {
			out.Learning.Modules = append(out.Learning.Modules, line)
		}
	}
	for id, person := range people {
		if person.Former {
			continue
		}
		if person.Active {
			out.Members.Active++
		}
		if run := d.absentRun(person.Meetings); run >= AbsentRun {
			person.Attention = append(person.Attention, Attention{Reason: AttentionAbsent, Count: run})
		}
		if n := missing[id]; n >= MissingTasks {
			person.Attention = append(person.Attention, Attention{Reason: AttentionMissing, Count: n})
		}
	}
	out.People = sortedPeople(people)
	return out
}

// people are the lines of everybody d names, empty.
func (d *reportData) people() map[uuid.UUID]*ReportPerson {
	out := map[uuid.UUID]*ReportPerson{}
	line := func(id uuid.UUID) {
		if out[id] != nil {
			return
		}
		member, in := d.members[id]
		p := &ReportPerson{
			UserID: id, FirstName: member.FirstName, LastName: member.LastName, Former: !in, Active: in && d.active[id],
			Meetings: map[uuid.UUID]AttendanceStatus{}, Attention: []Attention{},
		}
		if name, ok := d.names[id]; ok && name.FirstName+name.LastName != "" {
			p.FirstName, p.LastName = name.FirstName, name.LastName
		}
		out[id] = p
	}
	for id := range d.members {
		line(id)
	}
	for _, rows := range d.rows {
		for _, r := range rows {
			if r.UserID != nil {
				line(*r.UserID)
			}
		}
	}
	for _, list := range d.assignments {
		for _, a := range list {
			if a.UserID != nil {
				line(*a.UserID)
			}
		}
	}
	return out
}

// absentRun is how many of the person's last meetings, one after another,
// they were Absent at: a meeting they were not expected at is not theirs,
// and any other status ends the run.
func (d *reportData) absentRun(mine map[uuid.UUID]AttendanceStatus) int {
	run := 0
	for i := len(d.meetings) - 1; i >= 0; i-- {
		st, ok := mine[d.meetings[i].ID]
		if !ok {
			continue
		}
		if st != AttendanceAbsent {
			break
		}
		run++
	}
	return run
}

// mondayOf is the Monday of at's week in Istanbul.
func mondayOf(at time.Time) time.Time {
	day := dayOf(at)
	return day.AddDate(0, 0, 1-isoWeekday(day))
}

// weekOf is the last of weeks when at falls in it, else a new one after it,
// with the weeks between them: meetings come by start.
func weekOf(weeks *[]ReportWeek, at time.Time) *ReportWeek {
	monday := mondayOf(at).Format(time.DateOnly)
	for n := len(*weeks); n == 0 || (*weeks)[n-1].Week < monday; n = len(*weeks) {
		next := monday
		if n > 0 {
			last, _ := parseDay((*weeks)[n-1].Week)
			next = last.AddDate(0, 0, 7).Format(time.DateOnly)
		}
		*weeks = append(*weeks, ReportWeek{Week: next})
	}
	return &(*weeks)[len(*weeks)-1]
}

// sortedPeople are the members, then the former ones, by name.
func sortedPeople(people map[uuid.UUID]*ReportPerson) []ReportPerson {
	out := make([]ReportPerson, 0, len(people))
	for _, p := range people {
		out = append(out, *p)
	}
	order := peopleOrder()
	slices.SortFunc(out, func(a, b ReportPerson) int {
		return order(a.UserID, b.UserID, a.FirstName+" "+a.LastName, b.FirstName+" "+b.LastName, a.Former, b.Former)
	})
	return out
}

// peopleOrder compares two people for a table: the former ones last, then by
// name in the Turkish order.
func peopleOrder() func(a, b uuid.UUID, nameA, nameB string, formerA, formerB bool) int {
	order := collate.New(language.Turkish, collate.IgnoreCase)
	return func(a, b uuid.UUID, nameA, nameB string, formerA, formerB bool) int {
		if formerA != formerB {
			if formerA {
				return 1
			}
			return -1
		}
		if n := order.CompareString(nameA, nameB); n != 0 {
			return n
		}
		return strings.Compare(a.String(), b.String())
	}
}

// Progress answers person's card: their own to everyone, anybody's to the
// whole Team's managers and Privileged readers, and to a Sub-team's Leader
// that of their Sub-teams' people, of the records that reach those
// Sub-teams. Anyone else's, and that of nobody of the Team, is 404.
func (s *Service) Progress(ctx context.Context, p authz.Principal, groupID string, person uuid.UUID, q ReportQuery) (Progress, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return Progress{}, err
	}
	whole, err := c.access(ctx, team, nil)
	if err != nil {
		return Progress{}, err
	}
	var led []identity.WorkspaceGroup
	if person != c.id && !whole.Manage && !c.privRead {
		if led, err = s.ledTeamsOf(ctx, c, team, person); err != nil {
			return Progress{}, err
		}
		if len(led) == 0 {
			return Progress{}, ErrNotFound
		}
	}
	people, err := s.dir.WorkspaceScopeMembers(ctx, team, true, false)
	if err != nil {
		return Progress{}, unavailable(err)
	}
	at := slices.IndexFunc(people, func(one identity.Person) bool { return one.ID == person })
	erasing, err := s.store.Erasing(ctx, []uuid.UUID{person})
	if err != nil {
		return Progress{}, err
	}
	if erasing[person] {
		return Progress{}, ErrNotFound
	}
	period, err := s.reportPeriod(ctx, q)
	if err != nil {
		return Progress{}, err
	}
	meetings, tasks, err := s.reportRecords(ctx, team, period)
	if err != nil {
		return Progress{}, err
	}
	reaches := s.reachesAny(ctx, team, led)
	out := Progress{
		Team: refOf(team), Period: period, Person: ProgressPerson{UserID: person, Former: at < 0},
		Meetings: []ProgressMeeting{}, Assignments: []ProgressAssignment{}, Learning: ProgressLearning{Modules: []ProgressLearned{}},
	}
	ids := make([]uuid.UUID, 0, len(meetings))
	for _, m := range meetings {
		ids = append(ids, m.ID)
	}
	rows, err := s.store.RowsOf(ctx, ids, &person)
	if err != nil {
		return Progress{}, err
	}
	for _, m := range meetings {
		if len(rows[m.ID]) == 0 {
			continue
		}
		if ok, err := reaches(m.Scope); err != nil {
			return Progress{}, err
		} else if !ok {
			continue
		}
		st := rows[m.ID][0].Status
		out.Attendance.addAt(st, m.StartsAt, period.AsOf)
		out.Meetings = append(out.Meetings, ProgressMeeting{ID: m.ID, Title: m.Title, StartsAt: m.StartsAt, Status: st})
	}
	ids = ids[:0]
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	mine, err := s.store.MyAssignments(ctx, person, ids)
	if err != nil {
		return Progress{}, err
	}
	now := s.now().UTC()
	for _, t := range tasks {
		a, ok := mine[t.ID]
		if !ok {
			continue
		}
		if ok, err := reaches(t.Scope); err != nil {
			return Progress{}, err
		} else if !ok {
			continue
		}
		a.fill(t, now)
		out.Tasks.add(a)
		out.Assignments = append(out.Assignments, ProgressAssignment{
			TaskID: t.ID, Title: t.Title, MaxScore: t.MaxScore, DueAt: a.DueAt, State: a.State, Late: a.Late,
			SubmittedAt: a.SubmittedAt, Score: a.Score, OutOfScope: a.OutOfScope,
		})
	}
	learned, err := s.learned(ctx, team, period.AsOf, &person)
	if err != nil {
		return Progress{}, err
	}
	for _, m := range learned {
		line := ProgressLearned{ID: m.ID, CourseID: m.CourseID, Course: m.course.Title, Title: m.Title, StartsOn: m.StartsOn, Expected: m.expected[person]}
		d, done := m.done[person]
		if !line.Expected && !done {
			continue
		}
		if ok, err := reaches(m.course.Scope); err != nil {
			return Progress{}, err
		} else if !ok {
			continue
		}
		if done {
			line.Done = &d
		}
		if line.Expected {
			out.Learning.add(done)
		}
		out.Learning.Modules = append(out.Learning.Modules, line)
	}
	if at < 0 && len(out.Meetings) == 0 && len(out.Assignments) == 0 && len(out.Learning.Modules) == 0 {
		return Progress{}, ErrNotFound
	}
	if at >= 0 {
		out.Person.FirstName, out.Person.LastName = people[at].FirstName, people[at].LastName
		active, err := s.store.ActiveSince(ctx, uuid.MustParse(team.ID), now.Add(-ReportWindowLength))
		if err != nil {
			return Progress{}, err
		}
		out.Person.Active = active[person]
	}
	names, err := s.store.People(ctx, []uuid.UUID{person})
	if err != nil {
		return Progress{}, err
	}
	if name, ok := names[person]; ok && name.FirstName+name.LastName != "" {
		out.Person.FirstName, out.Person.LastName = name.FirstName, name.LastName
	}
	return out, nil
}

// ledTeamsOf are the Sub-teams of team the caller leads that person is in
// now.
func (s *Service) ledTeamsOf(ctx context.Context, c *caller, team identity.WorkspaceGroup, person uuid.UUID) ([]identity.WorkspaceGroup, error) {
	subs, err := s.ledTeams(ctx, c, team)
	if err != nil {
		return nil, err
	}
	var out []identity.WorkspaceGroup
	for _, sub := range subs {
		people, err := s.dir.WorkspaceScopeMembers(ctx, sub, true, false)
		if err != nil {
			return nil, unavailable(err)
		}
		if slices.ContainsFunc(people, func(one identity.Person) bool { return one.ID == person }) {
			out = append(out, sub)
		}
	}
	return out, nil
}

// reachesAny tells whether a record's scope reaches one of groups; with
// none every record counts.
func (s *Service) reachesAny(ctx context.Context, team identity.WorkspaceGroup, groups []identity.WorkspaceGroup) func(scope []string) (bool, error) {
	if len(groups) == 0 {
		return func([]string) (bool, error) { return true, nil }
	}
	reach := make([]func([]string) (bool, bool, error), 0, len(groups))
	for _, g := range groups {
		reach = append(reach, s.reach(ctx, team, g))
	}
	return func(scope []string) (bool, error) {
		for _, one := range reach {
			if ok, _, err := one(scope); err != nil || ok {
				return ok, err
			}
		}
		return false, nil
	}
}
