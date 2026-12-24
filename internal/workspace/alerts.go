package workspace

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The alerts of a Team (docs/team-workspace.md "Alerts"): six stated rules,
// no score. They speak of now, whatever period a report or the club's
// overview is of.
const (
	// AlertNoRecentMeeting: no meeting held for NoMeetingDays days, or ever.
	AlertNoRecentMeeting = "no_recent_meeting"
	// AlertLowAttendance: the last four weeks' rate is under
	// LowAttendancePercent.
	AlertLowAttendance = "low_attendance"
	// AlertAttendanceDrop: that rate is AttendanceDropPoints points or more
	// under the four weeks' before.
	AlertAttendanceDrop = "attendance_drop"
	// AlertLowOnTime: under LowOnTimePercent of the assignments due in the
	// last four weeks were submitted on time.
	AlertLowOnTime = "low_on_time"
	// AlertNoLeader: the Team has no Leader who serves: the account of every
	// one it has is disabled, or their management membership term is over.
	AlertNoLeader = "no_leader"
	// AlertNoStatus: no status update for NoStatusDays days, or ever.
	AlertNoStatus = "no_status"
)

// The rules' thresholds.
const (
	NoMeetingDays        = 21
	LowAttendancePercent = 60
	AttendanceDropPoints = 15
	LowOnTimePercent     = 50
	NoStatusDays         = 30
)

// Alert is one alert with why it is there.
type Alert struct {
	// Code is no_recent_meeting, low_attendance, attendance_drop,
	// low_on_time, no_leader or no_status; a list has them in this order.
	Code string `json:"code"`
	// Value is what crossed Threshold: whole days for no_recent_meeting and
	// no_status, a rate for low_attendance and low_on_time, how far the rate
	// fell for attendance_drop (0.2: twenty points). Null when there never
	// was a meeting or an update, and for no_leader.
	Value     *float64 `json:"value"`
	Threshold *float64 `json:"threshold"`
	// Since is the last meeting's start, the last update or the end of the
	// last Leader's term; null when there is none, and for the rates.
	Since *time.Time `json:"since"`
}

// teamFacts are a Team's facts of now, which its alerts are counted from,
// and with a period the period's meetings and assignments too.
type teamFacts struct {
	// people are the Team's people now, without the accounts being erased.
	people map[uuid.UUID]bool
	active map[uuid.UUID]bool
	// leaders is how many Leaders serve now; termEnded the latest end of
	// the terms of those whose term is over.
	leaders   int
	termEnded *time.Time

	lastMeeting *time.Time
	// heldBefore: a meeting was held in the NoMeetingDays days before the
	// last NoMeetingDays.
	heldBefore bool
	status     *StatusUpdate
	recent     AttendanceTrend
	due        TaskTally

	meetings []meetingCount
	tasks    TaskTally
}

// meetingCount is a closed meeting's rows by status.
type meetingCount struct {
	startsAt time.Time
	rows     map[AttendanceStatus]int
}

// teamFacts reads the facts of teams, by Team id, in a number of database
// queries that does not grow with them; only their people are read from
// Keycloak Team by Team (WorkspaceTeamsPeople). A nil period counts now
// alone.
func (s *Service) teamFacts(ctx context.Context, teams []identity.WorkspaceGroup, period *ReportPeriod) (map[string]*teamFacts, error) {
	now := s.now().UTC()
	out := make(map[string]*teamFacts, len(teams))
	ids := make([]uuid.UUID, 0, len(teams))
	for _, team := range teams {
		out[team.ID] = &teamFacts{people: map[uuid.UUID]bool{}, active: map[uuid.UUID]bool{}}
		ids = append(ids, uuid.MustParse(team.ID))
	}
	if len(teams) == 0 {
		return out, nil
	}
	scopes, err := s.dir.WorkspaceTeamsPeople(ctx, teams)
	if err != nil {
		return nil, unavailable(err)
	}
	var named, leaderGroups []uuid.UUID
	for _, scope := range scopes {
		for _, p := range scope.People {
			named = append(named, p.ID)
		}
		for _, l := range scope.Leaders {
			if id, err := uuid.Parse(l.GroupID); err == nil {
				leaderGroups = append(leaderGroups, id)
			}
		}
	}
	erasing, err := s.store.Erasing(ctx, named)
	if err != nil {
		return nil, err
	}
	active, err := s.store.ActiveByTeam(ctx, ids, now.Add(-ReportWindowLength))
	if err != nil {
		return nil, err
	}
	ended, err := s.store.EndedLeaderTerms(ctx, leaderGroups, now)
	if err != nil {
		return nil, err
	}
	for _, team := range teams {
		f, scope := out[team.ID], scopes[team.ID]
		for _, p := range scope.People {
			if erasing[p.ID] {
				continue
			}
			f.people[p.ID] = true
			if active[uuid.MustParse(team.ID)][p.ID] {
				f.active[p.ID] = true
			}
		}
		f.countLeaders(scope.Leaders, erasing, ended)
	}
	if err := s.readMeetings(ctx, out, ids, now, period); err != nil {
		return nil, err
	}
	if err := s.readTasks(ctx, out, ids, now, period); err != nil {
		return nil, err
	}
	last, err := s.store.LastStatusUpdates(ctx, ids)
	if err != nil {
		return nil, err
	}
	if last, err = s.statusAuthors(ctx, last); err != nil {
		return nil, err
	}
	for i := range last {
		out[last[i].teamID.String()].status = &last[i]
	}
	return out, nil
}

// countLeaders counts the Leaders whose account is open and whose term is
// not over: a person in both Leader groups serves while either term runs.
func (f *teamFacts) countLeaders(leaders []identity.WorkspaceLeader, erasing map[uuid.UUID]bool, ended map[leaderTerm]time.Time) {
	serving := map[uuid.UUID]bool{}
	for _, l := range leaders {
		if erasing[l.UserID] {
			continue
		}
		end, over := ended[leaderTerm{group: l.GroupID, person: l.UserID}]
		if !over {
			if !l.Disabled {
				serving[l.UserID] = true
			}
			continue
		}
		if f.termEnded == nil || end.After(*f.termEnded) {
			f.termEnded = &end
		}
	}
	f.leaders = len(serving)
}

func (s *Service) readMeetings(ctx context.Context, out map[string]*teamFacts, ids []uuid.UUID, now time.Time, period *ReportPeriod) error {
	held, err := s.store.LastHeld(ctx, ids, now, now.AddDate(0, 0, -2*NoMeetingDays), now.AddDate(0, 0, -NoMeetingDays))
	if err != nil {
		return err
	}
	for id, h := range held {
		f := out[id.String()]
		f.lastMeeting, f.heldBefore = &h.last, h.before
	}
	var season *uuid.UUID
	if period != nil {
		season = period.SeasonID
	}
	counts, err := s.store.MeetingCounts(ctx, ids, now.Add(-2*ReportWindowLength), season)
	if err != nil {
		return err
	}
	for _, m := range counts {
		f := out[m.team.String()]
		for st, n := range m.rows {
			f.recent.addNAt(st, n, m.startsAt, now)
		}
		if season != nil && m.season != nil && *m.season == *season {
			f.meetings = append(f.meetings, m.meetingCount)
		}
	}
	return nil
}

func (s *Service) readTasks(ctx context.Context, out map[string]*teamFacts, ids []uuid.UUID, now time.Time, period *ReportPeriod) error {
	var season *uuid.UUID
	if period != nil {
		season = period.SeasonID
	}
	since := now.Add(-ReportWindowLength)
	counts, err := s.store.AssignmentCounts(ctx, ids, since, season)
	if err != nil {
		return err
	}
	for _, c := range counts {
		f := out[c.team.String()]
		c.assignment.fill(c.task, now)
		if due := c.assignment.DueAt; !due.Before(since) && due.Before(now) {
			f.due.addN(c.assignment, c.n)
		}
		if season != nil && c.task.SeasonID != nil && *c.task.SeasonID == *season {
			f.tasks.addN(c.assignment, c.n)
		}
	}
	return nil
}

// heldRecently: a meeting was held in the last NoMeetingDays days.
func (f *teamFacts) heldRecently(now time.Time) bool {
	return f.lastMeeting != nil && f.lastMeeting.After(now.AddDate(0, 0, -NoMeetingDays))
}

// alerts are the Team's alerts at now, in the rules' order. The rates are
// compared in whole numbers: 14 of 20 to 11 of 20 is fifteen points.
func (f *teamFacts) alerts(now time.Time) []Alert {
	out := []Alert{}
	add := func(code string, value, threshold *float64, since *time.Time) {
		out = append(out, Alert{Code: code, Value: value, Threshold: threshold, Since: since})
	}
	days := func(since *time.Time) *float64 {
		if since == nil {
			return nil
		}
		n := float64(int(now.Sub(*since) / (24 * time.Hour)))
		return &n
	}
	limit := func(n float64) *float64 { return &n }

	if !f.heldRecently(now) {
		add(AlertNoRecentMeeting, days(f.lastMeeting), limit(NoMeetingDays), f.lastMeeting)
	}
	came, of := f.recent.Recent.shown()
	if of > 0 && came*100 < of*LowAttendancePercent {
		add(AlertLowAttendance, f.recent.Recent.Rate, limit(LowAttendancePercent/100.0), nil)
	}
	before, ofBefore := f.recent.Previous.shown()
	if of > 0 && ofBefore > 0 && (before*of-came*ofBefore)*100 >= AttendanceDropPoints*of*ofBefore {
		fell := -*f.recent.Change
		add(AlertAttendanceDrop, &fell, limit(AttendanceDropPoints/100.0), nil)
	}
	if of := f.due.OnTime + f.due.Late + f.due.Missing; of > 0 && f.due.OnTime*100 < of*LowOnTimePercent {
		add(AlertLowOnTime, f.due.Rate, limit(LowOnTimePercent/100.0), nil)
	}
	if f.leaders == 0 {
		add(AlertNoLeader, nil, nil, f.termEnded)
	}
	if f.status == nil {
		add(AlertNoStatus, nil, limit(NoStatusDays), nil)
	} else if !f.status.WrittenAt.After(now.AddDate(0, 0, -NoStatusDays)) {
		add(AlertNoStatus, days(&f.status.WrittenAt), limit(NoStatusDays), &f.status.WrittenAt)
	}
	return out
}

// shown are the rate's two numbers: who came (Present, Late) of who was
// not excused.
func (t AttendanceTally) shown() (came, of int) {
	return t.Present + t.Late, t.Present + t.Late + t.Absent
}
