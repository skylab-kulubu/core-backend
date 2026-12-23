package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Each rule on its threshold and just beside it.
func TestTeamAlerts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	const day = 24 * time.Hour
	// attendance counts came of of rows in the last four weeks (weeks 1)
	// or the four before (weeks 5).
	attendance := func(f *teamFacts, weeks, came, of int) {
		at := now.AddDate(0, 0, -7*weeks)
		f.recent.addNAt(AttendancePresent, came, at, now)
		f.recent.addNAt(AttendanceAbsent, of-came, at, now)
	}
	for name, c := range map[string]struct {
		change func(*teamFacts)
		want   string
	}{
		"nothing to say":                 {func(*teamFacts) {}, ""},
		"a meeting 21 days ago":          {func(f *teamFacts) { f.lastMeeting = ago(21 * day) }, "no_recent_meeting 21/21 2026-11-10T09:00:00Z"},
		"a meeting a second later":       {func(f *teamFacts) { f.lastMeeting = ago(21*day - time.Second) }, ""},
		"no meeting ever":                {func(f *teamFacts) { f.lastMeeting = nil }, "no_recent_meeting -/21 -"},
		"attendance of 60 %":             {func(f *teamFacts) { attendance(f, 1, 6, 10) }, ""},
		"attendance under 60 %":          {func(f *teamFacts) { attendance(f, 1, 59, 100) }, "low_attendance 0.59/0.6 -"},
		"only the excused":               {func(f *teamFacts) { f.recent.addNAt(AttendanceExcused, 4, now.Add(-day), now) }, ""},
		"fifteen points less":            {func(f *teamFacts) { attendance(f, 5, 19, 20); attendance(f, 1, 16, 20) }, "attendance_drop 0.15/0.15 -"},
		"fourteen points less":           {func(f *teamFacts) { attendance(f, 5, 95, 100); attendance(f, 1, 81, 100) }, ""},
		"more than before":               {func(f *teamFacts) { attendance(f, 5, 7, 10); attendance(f, 1, 9, 10) }, ""},
		"no four weeks before":           {func(f *teamFacts) { attendance(f, 1, 7, 10) }, ""},
		"half on time":                   {func(f *teamFacts) { f.due = TaskTally{OnTime: 2, Late: 1, Missing: 1} }, ""},
		"under half on time":             {func(f *teamFacts) { f.due.OnTime, f.due.Missing = 2, 3; f.due.rate() }, "low_on_time 0.4/0.5 -"},
		"only the excused's assignments": {func(f *teamFacts) { f.due.Excused = 3 }, ""},
		"no Leader":                      {func(f *teamFacts) { f.leaders = 0 }, "no_leader -/- -"},
		"every Leader's term is over":    {func(f *teamFacts) { f.leaders, f.termEnded = 0, ago(2*day) }, "no_leader -/- 2026-11-29T09:00:00Z"},
		"one Leader's term is over":      {func(f *teamFacts) { f.termEnded = ago(2 * day) }, ""},
		"no status ever":                 {func(f *teamFacts) { f.status = nil }, "no_status -/30 -"},
		"a status 30 days ago":           {func(f *teamFacts) { f.status.WrittenAt = *ago(30 * day) }, "no_status 30/30 2026-11-01T09:00:00Z"},
		"a status a second later":        {func(f *teamFacts) { f.status.WrittenAt = *ago(30*day - time.Second) }, ""},
		"in the rules' order": {func(f *teamFacts) {
			f.lastMeeting, f.status, f.leaders = nil, nil, 0
			attendance(f, 5, 9, 10)
			attendance(f, 1, 1, 2)
		},
			"no_recent_meeting -/21 -, low_attendance 0.5/0.6 -, attendance_drop 0.4/0.15 -, no_leader -/- -, no_status -/30 -"},
	} {
		f := &teamFacts{leaders: 1, lastMeeting: ago(day), status: &StatusUpdate{Status: StatusOnTrack, WrittenAt: *ago(day)}}
		c.change(f)
		number := func(n *float64) string {
			if n == nil {
				return "-"
			}
			return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.3f", *n), "0"), ".")
		}
		alerts := f.alerts(now)
		if alerts == nil {
			t.Errorf("%s: null, want a list", name)
		}
		var got []string
		for _, a := range alerts {
			since := "-"
			if a.Since != nil {
				since = a.Since.Format(time.RFC3339)
			}
			got = append(got, fmt.Sprintf("%s %s/%s %s", a.Code, number(a.Value), number(a.Threshold), since))
		}
		if s := strings.Join(got, ", "); s != c.want {
			t.Errorf("%s: %q, want %q", name, s, c.want)
		}
	}
}

// A Leader serves while the term of one of their Leader groups runs; one
// without a term, too. A disabled account and one being erased lead
// nothing.
func TestLeadersInTerm(t *testing.T) {
	t.Parallel()
	ayse, baran, erased := uuid.New(), uuid.New(), uuid.New()
	const leaders, coordinators = "L", "K"
	early, late := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	ended := map[leaderTerm]time.Time{{leaders, ayse}: early, {leaders, baran}: late}
	in := func(people ...identity.WorkspaceLeader) *teamFacts {
		f := &teamFacts{}
		f.countLeaders(people, map[uuid.UUID]bool{erased: true}, ended)
		return f
	}
	if f := in(identity.WorkspaceLeader{UserID: ayse, GroupID: leaders}, identity.WorkspaceLeader{UserID: ayse, GroupID: coordinators}); f.leaders != 1 {
		t.Errorf("%d Leaders with one term running", f.leaders)
	}
	if f := in(identity.WorkspaceLeader{UserID: erased, GroupID: coordinators}); f.leaders != 0 || f.termEnded != nil {
		t.Errorf("an erased Leader %+v", f)
	}
	if f := in(identity.WorkspaceLeader{UserID: ayse, GroupID: coordinators, Disabled: true}); f.leaders != 0 || f.termEnded != nil {
		t.Errorf("a disabled Leader %+v", f)
	}
	if f := in(identity.WorkspaceLeader{UserID: ayse, GroupID: leaders}, identity.WorkspaceLeader{UserID: baran, GroupID: leaders}); f.leaders != 0 || f.termEnded == nil || !f.termEnded.Equal(late) {
		t.Errorf("both terms over %+v", f)
	}
}

// The series ends with the week the period closes in: a period that ended
// at a Monday's midnight closes in the week before.
func TestLastWeeks(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]string{
		"2026-12-01T09:00:00Z":      "2026-11-16 2026-11-23 2026-11-30",
		"2026-11-30T00:00:00+03:00": "2026-11-09 2026-11-16 2026-11-23",
	} {
		asOf, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, w := range lastWeeks(asOf, 3) {
			got = append(got, w.Week)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s: %s, want %s", at, s, want)
		}
	}
}

// slowDirectory answers the club's Teams only once the request is given up.
type slowDirectory struct{ Directory }

func (slowDirectory) WorkspaceClub(ctx context.Context) (identity.WorkspaceClub, error) {
	<-ctx.Done()
	return identity.WorkspaceClub{}, ctx.Err()
}

// Time that runs out while Keycloak is read is the overview's timeout; a
// caller who went away is not.
func TestClubOverviewTimeoutInKeycloak(t *testing.T) {
	t.Parallel()
	s := &Service{config: Config{Mode: ModeOn}, dir: slowDirectory{}, az: authz.NewAuthorizer(authz.DefaultPolicy()), now: time.Now}
	yk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	var p *ProblemError
	if _, err := s.ClubOverview(ctx, yk, ClubQuery{}); !errors.As(err, &p) || p.Code != CodeClubTimeout {
		t.Errorf("out of time: %v", err)
	}
	gone, leave := context.WithCancel(context.Background())
	leave()
	if _, err := s.ClubOverview(gone, yk, ClubQuery{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a caller gone: %v", err)
	}
}
