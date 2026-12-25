package workspace

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestConfigFromEnv(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode, pilot string
		want        Mode
		teams       int
		err         string
	}{
		{"", "", ModeOff, 0, ""},
		{"off", "", ModeOff, 0, ""},
		{"on", "", ModeOn, 0, ""},
		{"pilot", "AIRLAB, airlab ,WEBLAB", ModePilot, 2, ""},
		{"pilot", "", "", 0, PilotTeamsEnv},
		{"on", "AIRLAB", "", 0, "only with"},
		{"ON", "", "", 0, ModeEnv},
		{"pilot", "/UYELER/ARGE/AIRLAB", "", 0, "path"},
	} {
		got, err := ConfigFromEnv(env(map[string]string{ModeEnv: c.mode, PilotTeamsEnv: c.pilot}))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q %q: %v, want an error naming %q", c.mode, c.pilot, err, c.err)
			}
			continue
		}
		if err != nil || got.Mode != c.want || len(got.PilotTeams) != c.teams {
			t.Errorf("%q %q: %+v %v", c.mode, c.pilot, got, err)
		}
	}
	for raw, want := range map[string]bool{"": false, "off": false, "on": true} {
		if got, err := ConfigFromEnv(env(map[string]string{ModeEnv: "on", NoticesEnv: raw})); err != nil || got.Notices != want {
			t.Errorf("%s=%q: %+v %v", NoticesEnv, raw, got, err)
		}
	}
	if _, err := ConfigFromEnv(env(map[string]string{ModeEnv: "on", NoticesEnv: "yes"})); err == nil || !strings.Contains(err.Error(), NoticesEnv) {
		t.Errorf("another %s: %v", NoticesEnv, err)
	}
	pilot := Config{Mode: ModePilot, PilotTeams: []string{"AIRLAB"}}
	if !pilot.Opens("airlab") || pilot.Opens("WEBLAB") || !(Config{Mode: ModeOn}).Opens("WEBLAB") || (Config{Mode: ModeOff}).Opens("AIRLAB") {
		t.Fatal("Opens")
	}
}

func TestOccurrences(t *testing.T) {
	t.Parallel()
	end := "2026-12-22"
	s := Series{Weekday: 2, StartTime: "18:00", DurationMinutes: 90, StartsOn: "2026-12-01", EndsOn: &end}
	// Tuesday 1 December, 19:00 in Istanbul: today's meeting has begun but
	// is not over, so it is made; 22 December is the last.
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	got := occurrences(s, now, now.Add(Horizon), now)
	if len(got) != 4 || got[0].Day != "2026-12-01" || got[3].Day != "2026-12-22" {
		t.Fatalf("%+v", got)
	}
	if !got[0].StartsAt.Equal(time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)) || got[0].EndsAt.Sub(got[0].StartsAt) != 90*time.Minute {
		t.Fatalf("Istanbul's 18:00 is 15:00 UTC: %+v", got[0])
	}
	// Over: not made.
	later := time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC)
	if got := occurrences(s, later, later.Add(Horizon), later); len(got) != 3 || got[0].Day != "2026-12-08" {
		t.Fatalf("after today's end: %+v", got)
	}
	// Sunday is 7; a start after from waits for it.
	sunday := Series{Weekday: 7, StartTime: "10:30", DurationMinutes: 60, StartsOn: "2026-12-10"}
	got = occurrences(sunday, now, now.Add(14*24*time.Hour), now)
	if len(got) != 1 || got[0].Day != "2026-12-13" {
		t.Fatalf("sundays %+v", got)
	}
}

func TestSeasonFor(t *testing.T) {
	t.Parallel()
	day := func(s string) *time.Time {
		d, _ := time.Parse(time.DateOnly, s)
		return &d
	}
	fall, spring, active := uuid.New(), uuid.New(), uuid.New()
	seasons := []season.Season{
		{ID: fall, StartDate: day("2026-09-01"), EndDate: day("2027-01-31")},
		{ID: spring, StartDate: day("2027-02-01"), EndDate: day("2027-06-30")},
		{ID: active, Active: true},
	}
	if got := seasonFor(seasons, time.Date(2027, 1, 31, 20, 0, 0, 0, time.UTC)); got == nil || *got != fall {
		t.Errorf("the last day of a Season is in it: %v", got)
	}
	// The last day ends, and the next Season's first begins, at Istanbul's
	// midnight: 21:00 UTC. No moment between them is in neither.
	if got := seasonFor(seasons, time.Date(2027, 1, 31, 20, 59, 59, 0, time.UTC)); got == nil || *got != fall {
		t.Errorf("a second before Istanbul's midnight: %v", got)
	}
	if got := seasonFor(seasons, time.Date(2027, 1, 31, 21, 0, 0, 0, time.UTC)); got == nil || *got != spring {
		t.Errorf("Istanbul's midnight after the last day: %v", got)
	}
	if got := seasonFor(seasons[:1], time.Date(2026, 8, 31, 21, 0, 0, 0, time.UTC)); got == nil || *got != fall {
		t.Errorf("the first day's first moment: %v", got)
	}
	if got := seasonFor(seasons[:1], time.Date(2026, 8, 31, 20, 59, 59, 0, time.UTC)); got != nil {
		t.Errorf("before the first day: %v", got)
	}
	if got := seasonFor(seasons, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)); got == nil || *got != spring {
		t.Errorf("spring: %v", got)
	}
	if got := seasonFor(seasons, time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)); got == nil || *got != active {
		t.Errorf("none covers it: the active one, %v", got)
	}
	if got := seasonFor(seasons[:2], time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)); got != nil {
		t.Errorf("none at all: %v", got)
	}
}

// A series without an end stops at the active Season's last day while that
// day is not over in Istanbul.
func TestActiveSeasonEnd(t *testing.T) {
	t.Parallel()
	last := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	seasons := []season.Season{{ID: uuid.New(), Active: true, EndDate: &last}}
	if got := activeSeasonEnd(seasons, time.Date(2027, 1, 31, 20, 59, 59, 0, time.UTC)); got == nil || got.Format(time.DateOnly) != "2027-01-31" {
		t.Errorf("on the last day: %v", got)
	}
	if got := activeSeasonEnd(seasons, time.Date(2027, 1, 31, 21, 0, 0, 0, time.UTC)); got != nil {
		t.Errorf("once it is over: %v", got)
	}
}

func TestSettingsOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		attrs   map[string]string
		late    int
		excuse  bool
		members bool
	}{
		{nil, 10, true, true},
		{map[string]string{AttrLateMinutes: "15", AttrAbsenceNoticeExcused: "FALSE", AttrMemberResources: " False"}, 15, false, false},
		{map[string]string{AttrLateMinutes: "-1", AttrAbsenceNoticeExcused: "no", AttrMemberResources: "no"}, 10, true, true},
		{map[string]string{AttrLateMinutes: "999"}, 10, true, true},
	} {
		if got := SettingsOf(c.attrs); got.LateAfterMinutes != c.late || got.AbsenceNoticeExcused != c.excuse || got.MemberResources != c.members {
			t.Errorf("%v: %+v", c.attrs, got)
		}
	}
}

func TestInputs(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	base := Series{Title: "Haftalık", Weekday: 2, StartTime: "18:00", DurationMinutes: 90, StartsOn: "2026-12-01"}
	for name, c := range map[string]struct {
		in    SeriesInput
		field string
	}{
		"empty title":      {SeriesInput{Title: str("  ")}, "title"},
		"weekday 0":        {SeriesInput{Weekday: num(0)}, "weekday"},
		"clock":            {SeriesInput{StartTime: str("24:00")}, "startTime"},
		"duration":         {SeriesInput{DurationMinutes: num(4)}, "durationMinutes"},
		"end before start": {SeriesInput{EndsOn: str("2026-11-30")}, "endsOn"},
		"end too far":      {SeriesInput{EndsOn: str("2028-12-01")}, "endsOn"},
		"javascript url":   {SeriesInput{OnlineURL: str("javascript:alert(1)")}, "onlineUrl"},
		"url with user":    {SeriesInput{OnlineURL: str("https://a:b@meet.example.test")}, "onlineUrl"},
	} {
		_, err := c.in.applyTo(base)
		wantInvalid(t, name, err, c.field)
	}
	got, err := SeriesInput{Title: str(" Haftalık\ttoplantı\x00 "), OnlineURL: str("https://meet.example.test/x"), EndsOn: str("")}.applyTo(base)
	if err != nil || got.Title != "Haftalık toplantı" || got.EndsOn != nil {
		t.Fatalf("%+v %v", got, err)
	}
	start := time.Date(2026, 12, 3, 15, 0, 30, 0, time.UTC)
	m, err := MeetingInput{Title: str("CV"), StartsAt: &start, DurationMinutes: num(60), Agenda: str("1. Makale\r\n2. Demo")}.applyTo(Meeting{})
	if err != nil || !m.StartsAt.Equal(start.Truncate(time.Minute)) || m.DurationMinutes() != 60 || m.Agenda != "1. Makale\n2. Demo" {
		t.Fatalf("%+v %v", m, err)
	}
	// Moving keeps the length.
	moved := start.Add(24 * time.Hour)
	if m2, err := (MeetingInput{StartsAt: &moved}).applyTo(m); err != nil || m2.DurationMinutes() != 60 {
		t.Fatalf("moved %+v %v", m2, err)
	}
	_, err = MeetingInput{DurationMinutes: num(721)}.applyTo(m)
	wantInvalid(t, "too long", err, "durationMinutes")
	_, err = MeetingInput{EndsAt: &start}.applyTo(m)
	wantInvalid(t, "ends as it starts", err, "endsAt")
	_, err = MeetingInput{Agenda: str(strings.Repeat("a", MaxAgenda+1))}.applyTo(m)
	wantInvalid(t, "long agenda", err, "agenda")
}

// wantInvalid checks that err refuses field, and is ErrInvalid.
func wantInvalid(t *testing.T, name string, err error, field string) {
	t.Helper()
	var invalid *InvalidError
	if !errors.As(err, &invalid) || invalid.Field != field || !errors.Is(err, ErrInvalid) {
		t.Errorf("%s: %v, want %s refused", name, err, field)
	}
}

// Which kind of task takes what: the field named is the one to change.
func TestSubmissionRefusalsNameTheField(t *testing.T) {
	t.Parallel()
	file, link := []uuid.UUID{uuid.New()}, []string{"https://github.com/x/y"}
	for _, c := range []struct {
		name  string
		kind  SubmissionType
		in    SubmissionInput
		field string
	}{
		{"a file task without files", SubmitFile, SubmissionInput{}, "files"},
		{"a link for a file task", SubmitFile, SubmissionInput{Files: file, Links: link}, "links"},
		{"the zero file", SubmitFile, SubmissionInput{Files: []uuid.UUID{uuid.Nil}}, "files"},
		{"a link task without links", SubmitLink, SubmissionInput{}, "links"},
		{"a file for a link task", SubmitLink, SubmissionInput{Files: file, Links: link}, "files"},
		{"no link", SubmitLink, SubmissionInput{Links: []string{"x"}}, "links"},
		{"a text task without text", SubmitText, SubmissionInput{Text: "  "}, "text"},
		{"a link for a text task", SubmitText, SubmissionInput{Text: "x", Links: link}, "links"},
		{"a file for a task that takes none", SubmitNone, SubmissionInput{Files: file}, "files"},
		{"a long text", SubmitNone, SubmissionInput{Text: strings.Repeat("a", MaxSubmissionText+1)}, "text"},
	} {
		_, err := c.in.check(c.kind)
		wantInvalid(t, c.name, err, c.field)
	}
	for kind, in := range map[SubmissionType]SubmissionInput{
		SubmitFile: {Files: file, Text: "note"}, SubmitLink: {Links: link, Text: "note"}, SubmitText: {Text: "x"}, SubmitNone: {},
	} {
		if _, err := in.check(kind); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestTeamRoleOf(t *testing.T) {
	t.Parallel()
	teams := []identity.PersonTeam{
		{Path: "/UYELER/ARGE/AIRLAB", Role: identity.TeamRoleMember},
		{Path: "/UYELER/ARGE/AIRLAB/CV", Role: identity.TeamRoleLeader},
		{Path: "/UYELER/ARGE/WEBLAB", Role: identity.TeamRoleLeader},
		{Path: "/UYELER/ARGE/AIRLABX/A", Role: identity.TeamRoleLeader},
	}
	if got := teamRoleOf(teams[0], teams); got != RoleSubTeamLeader {
		t.Errorf("AIRLAB %s", got)
	}
	if got := teamRoleOf(teams[2], teams); got != RoleLeader {
		t.Errorf("WEBLAB %s", got)
	}
	if got := teamRoleOf(identity.PersonTeam{Path: "/UYELER/ARGE/MOBILAB", Role: identity.TeamRoleMember}, teams); got != RoleMember {
		t.Errorf("MOBILAB %s", got)
	}
	if !topTeamPath("/UYELER/ARGE/AIRLAB") || topTeamPath("/UYELER/ARGE/AIRLAB/CV") || topTeamPath("/UYELER/ARGE") {
		t.Fatal("topTeamPath")
	}
}

// A person's extension shows as extendedDueAt only while it is after the
// task's due; once the task's due is moved to it or past it, null, and the
// due is the task's.
func TestAssignmentExtendedDueAt(t *testing.T) {
	t.Parallel()
	at := func(day int) time.Time { return time.Date(2026, 12, day, 9, 0, 0, 0, time.UTC) }
	extension := at(10)
	now := at(1)
	for _, c := range []struct {
		name      string
		taskDue   time.Time
		extension *time.Time
		want      *time.Time
		due       time.Time
	}{
		{"no extension", at(5), nil, nil, at(5)},
		{"after the task's due", at(5), &extension, &extension, at(10)},
		{"the task's due moved to it", at(10), &extension, nil, at(10)},
		{"the task's due moved past it", at(12), &extension, nil, at(12)},
	} {
		a := Assignment{extendedTo: c.extension}
		a.fill(Task{DueAt: c.taskDue}, now)
		if (a.ExtendedDueAt == nil) != (c.want == nil) || a.ExtendedDueAt != nil && !a.ExtendedDueAt.Equal(*c.want) || !a.DueAt.Equal(c.due) {
			t.Fatalf("%s: extendedDueAt %v dueAt %v; want %v %v", c.name, a.ExtendedDueAt, a.DueAt, c.want, c.due)
		}
	}
}
