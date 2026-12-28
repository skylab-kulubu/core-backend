package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// everyStream has every notice of a Team's work on.
var everyStream = workspace.NoticeStreams{Meetings: true, Minutes: true, Dues: true, Polls: true, Notices: true, Digest: true, Status: true}

// memberStreams leaves out the Leaders' two, which every open Team has at
// their hours.
var memberStreams = workspace.NoticeStreams{Meetings: true, Minutes: true, Dues: true, Polls: true, Notices: true}

// workEnv is the workspace with the notices of its work on. The outbox is
// worked by the env's own clock: a notice due at a time goes once the test
// has come to it, one queued minutes ahead at the next pass.
type workEnv struct {
	*workspaceEnv
	prefs      *commpref.Service
	job        *workspace.NoticeJob
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer
	sent       []workSent
	// refuse is what SkyNotify answers instead of taking a notice.
	refuse error
	// during runs once while a notice is being sent, after it was read.
	during func()
}

// workSent is one request as SkyNotify gets it.
type workSent struct {
	typ, key  string
	who       []uuid.UUID
	channels  map[uuid.UUID][]string
	variables map[string]any
	source    mail.NotificationSource
	expires   *time.Time
}

func (e *workEnv) TeamTask(_ context.Context, typ, key string, n mail.TeamTask) error {
	return e.take(workSent{typ: typ, key: key, who: []uuid.UUID{n.Person}, channels: map[uuid.UUID][]string{n.Person: n.Channels},
		variables: map[string]any{"TeamName": n.TeamName, "TeamId": n.TeamID, "TaskTitle": n.TaskTitle, "TeamTaskId": n.TaskID.String(), "DueAt": n.DueAt},
		source:    mail.NotificationSource{Kind: "team_task", Ref: n.TaskID.String()}, expires: n.ExpiresAt})
}

func (e *workEnv) TeamWork(_ context.Context, typ, key string, n mail.TeamWork) error {
	s := workSent{typ: typ, key: key, channels: map[uuid.UUID][]string{}, source: n.Source, expires: n.ExpiresAt,
		variables: map[string]any{"TeamName": n.TeamName, "TeamId": n.TeamID}}
	maps.Copy(s.variables, n.Variables)
	for _, p := range n.People {
		s.who = append(s.who, p.Person)
		s.channels[p.Person] = p.Channels
	}
	return e.take(s)
}

func (e *workEnv) take(s workSent) error {
	if during := e.during; during != nil {
		e.during = nil
		during()
	}
	if e.refuse == nil {
		e.sent = append(e.sent, s)
	}
	return e.refuse
}

func newWorkEnv(t *testing.T, on workspace.NoticeStreams) *workEnv {
	t.Helper()
	e := &workEnv{workspaceEnv: newWorkspaceEnvNotices(t, "pilot", "on")}
	e.prefs = commpref.NewService(commpref.TestConfig(make([]byte, 32), "https://api.example.test"), commpref.NewMemoryStore(), e.dir, authz.DefaultPrivilegedRoots())
	notices, err := workspace.NewWorkNotices(e.svc, e, e.prefs)
	if err != nil {
		t.Fatal(err)
	}
	e.store.NotifyWork(on)
	e.deliverers = notices.Deliverers(everyStream)
	e.deliverers[mailoutbox.KindTaskAssigned], e.deliverers[mailoutbox.KindTaskReviewed] = notices.Assigned(), notices.Reviewed()
	e.job = workspace.NewNoticeJob(e.svc)
	return e
}

func (e *workEnv) ok(as, method, route, body string) {
	e.t.Helper()
	if got := e.send(as, method, route, body); got.status >= 300 {
		e.t.Fatalf("%s %s %s: %d %s", as, method, route, got.status, got.body)
	}
}

func (e *workEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

// count answers a query's number.
func (e *workEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *workEnv) waiting() int {
	return e.count(`SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`)
}

// at brings the clock to a time and runs the job.
func (e *workEnv) at(when string) {
	e.t.Helper()
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		e.t.Fatal(err)
	}
	e.now = at
	e.delegation.ForgetAll()
	if err := e.job.Run(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// pass sends what is due by the env's clock, as the outbox's worker does, and
// answers it.
func (e *workEnv) pass() []workSent {
	e.t.Helper()
	ctx := context.Background()
	timed := []string{"team_meeting_reminder", "team_task_due_soon", "team_poll_closing"}
	rows, err := e.pool.Query(ctx, `UPDATE mail_outbox SET claim_token = gen_random_uuid(), claimed_until = now() + interval '1 hour', attempts = attempts + 1
		WHERE done_at IS NULL AND (kind <> ALL($1::text[]) OR next_attempt_at <= $2) RETURNING id, kind, ref_id`, timed, e.now)
	if err != nil {
		e.t.Fatal(err)
	}
	type row struct {
		id, ref uuid.UUID
		kind    mailoutbox.Kind
	}
	var due []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.kind, &r.ref); err != nil {
			e.t.Fatal(err)
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	e.sent = nil
	for _, r := range due {
		outcome := "sent"
		switch err := e.deliverers[r.kind].DeliverMail(ctx, r.ref, mailoutbox.IdempotencyKey(r.kind, r.id)); {
		case errors.Is(err, mailoutbox.ErrNothingToSend):
			outcome = "skipped"
		case err != nil:
			e.t.Logf("%s: %v", r.kind, err)
			outcome = ""
		}
		e.exec(`UPDATE mail_outbox SET done_at = CASE WHEN $2 <> '' THEN now() END, outcome = NULLIF($2, ''), claim_token = NULL, claimed_until = NULL
			WHERE id = $1 AND done_at IS NULL`, r.id, outcome)
	}
	return e.sent
}

// told checks that typ and nothing else went, to exactly who, each once, and
// answers the last request.
func (e *workEnv) told(step string, typ string, who ...string) workSent {
	e.t.Helper()
	got := e.pass()
	var names []string
	for _, s := range got {
		if s.typ != typ {
			e.t.Fatalf("%s: %s went", step, s.typ)
		}
		for _, id := range s.who {
			for name, person := range e.people {
				if id == person {
					names = append(names, name)
				}
			}
		}
	}
	slices.Sort(names)
	// A copy: who may be wholeTeam itself, which the parallel tests share.
	who = slices.Sorted(slices.Values(who))
	if !slices.Equal(names, who) {
		e.t.Fatalf("%s: told %v, want %v", step, names, who)
	}
	if len(got) == 0 {
		return workSent{}
	}
	return got[len(got)-1]
}

func (e *workEnv) nobody(step string) {
	e.t.Helper()
	e.told(step, "")
}

// says checks a request's every variable, its source and its end.
func (e *workEnv) says(s workSent, source, ref string, expires string, want map[string]any) {
	e.t.Helper()
	want["TeamName"], want["TeamId"] = "AIRLAB", e.ids[airlab]
	if got, want := fmt.Sprintf("%#v", s.variables), fmt.Sprintf("%#v", want); got != want {
		e.t.Fatalf("%s says\n%s\nwant\n%s", s.typ, got, want)
	}
	if s.source != (mail.NotificationSource{Kind: source, Ref: ref}) {
		e.t.Fatalf("%s: source %v", s.typ, s.source)
	}
	end := ""
	if s.expires != nil {
		end = s.expires.UTC().Format(time.RFC3339)
	}
	if end != expires {
		e.t.Fatalf("%s ends %q, want %q", s.typ, end, expires)
	}
}

func lastPart(route string) string { return route[strings.LastIndex(route, "/")+1:] }

var wholeTeam = []string{"leader", "member", "cvLeader", "cvMember", "nlpMember", "dk"}

// without is the Team less some.
func without(names ...string) []string {
	return slices.DeleteFunc(slices.Clone(wholeTeam), func(n string) bool { return slices.Contains(names, n) })
}

func (e *workEnv) meetingAt(as, startsAt string, fields string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/meetings", `{"title":"Haftalık","startsAt":"`+startsAt+`","durationMinutes":60`+fields+`}`)
	wantStatus(e.t, "a meeting", got, fiber.StatusCreated, "")
	return e.ws(airlab) + "/meetings/" + decode[meetingAnswer](e.t, got).ID
}

// A meeting reminds the people it expects an hour before it starts, once
// however many cores run the job, and not who said they will not come.
func TestWorkspaceMeetingReminder(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	route := e.meetingAt("leader", "2026-12-03T15:00:00Z", `,"location":"B-201","onlineUrl":"https://meet.example.test/x?pwd=gizli"`)
	e.ok("member", fiber.MethodPut, route+"/absence-notice", `{"note":"Vize"}`)
	e.at("2026-12-03T07:59:00Z")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d queued seven hours before", n)
	}
	e.at("2026-12-03T10:00:00Z")
	other := workspace.NewNoticeJob(e.svc)
	for _, job := range []*workspace.NoticeJob{e.job, other, other} {
		if err := job.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	e.nobody("before its hour")
	e.at("2026-12-03T14:00:00Z")
	s := e.told("the hour before", "team.meeting.reminder", without("member")...)
	e.says(s, "team_meeting", lastPart(route), "2026-12-03T16:00:00Z", map[string]any{
		"MeetingTitle": "Haftalık", "MeetingId": lastPart(route), "StartsAt": "03.12.2026 18:00", "Venue": "B-201", "Online": true,
	})
	if !strings.HasPrefix(s.key, "core-mail-outbox:team_meeting_reminder:") {
		t.Fatalf("key %s", s.key)
	}
	e.at("2026-12-03T14:05:00Z")
	e.nobody("again")
}

// A meeting that moves reminds at its new hour alone; one called off,
// archived or made within its last hour reminds nobody. A meeting for a
// Sub-team without its Leaders reminds just those it expects.
func TestWorkspaceMeetingReminderFollowsTheMeeting(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	moved := e.meetingAt("leader", "2026-12-03T12:00:00Z", "")
	off := e.meetingAt("leader", "2026-12-03T12:00:00Z", "")
	archived := e.meetingAt("leader", "2026-12-03T12:00:00Z", "")
	e.at("2026-12-03T10:00:00Z")
	if n := e.waiting(); n != 3 {
		t.Fatalf("%d queued, want 3", n)
	}
	e.ok("leader", fiber.MethodPatch, moved, `{"startsAt":"2026-12-03T14:00:00Z"}`)
	e.ok("leader", fiber.MethodPost, off+"/cancel", "")
	e.told("the changes", "team.meeting.changed", append(without("leader"), without("leader")...)...)
	e.exec(`UPDATE team_meetings SET archived_at = now() WHERE id = $1`, lastPart(archived))
	e.at("2026-12-03T11:00:00Z")
	e.nobody("moved, called off, archived")
	e.meetingAt("leader", "2026-12-03T11:30:00Z", "")
	cv := e.meetingAt("cvLeader", "2026-12-03T14:00:00Z", `,"leadersIncluded":false,"scope":["`+e.ids[airlab+"/CV"]+`"]`)
	e.at("2026-12-03T11:01:00Z")
	e.nobody("made half an hour before")
	e.at("2026-12-03T13:00:00Z")
	got := e.pass()
	if len(got) != 2 {
		t.Fatalf("%d went", len(got))
	}
	for _, s := range got {
		want := len(wholeTeam)
		if s.source.Ref == lastPart(cv) {
			want = 1
		}
		if len(s.who) != want || s.variables["StartsAt"] != "03.12.2026 17:00" || s.variables["Venue"] != "" || s.variables["Online"] != false {
			t.Fatalf("%s: %d people, %v", s.source.Ref, len(s.who), s.variables)
		}
	}
	// Late, and it has begun.
	late := e.meetingAt("leader", "2026-12-03T18:00:00Z", "")
	e.at("2026-12-03T16:00:00Z")
	e.now = time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	e.nobody("begun " + late)
}

// A meeting that starts within a day, or that its people were told of, tells
// them when it is called off, on again, or at another time or place: what
// holds when the notice goes, against what they knew. Nothing else of it does.
func TestWorkspaceMeetingChanged(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	others := without("leader")
	far := e.meetingAt("leader", "2026-12-20T15:00:00Z", "")
	e.ok("leader", fiber.MethodPatch, far, `{"startsAt":"2026-12-21T15:00:00Z","location":"B-101"}`)
	e.ok("leader", fiber.MethodPost, far+"/cancel", "")
	e.ok("leader", fiber.MethodPost, far+"/restore", "")
	e.ok("leader", fiber.MethodPost, far+"/cancel", "")

	e.at("2026-12-10T15:00:00Z")
	route := e.meetingAt("leader", "2026-12-11T12:00:00Z", `,"location":"B-201"`)
	e.ok("member", fiber.MethodPut, route+"/absence-notice", `{"note":"Vize"}`)
	e.ok("leader", fiber.MethodPatch, route, `{"title":"Planlama","agenda":"Gündem","durationMinutes":90,"onlineUrl":"https://meet.example.test/x?pwd=gizli"}`)
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d queued for a far meeting, or for what is neither its time nor its place", n)
	}
	says := func(step, change, oldStart, start, oldPlace, place, ends string) {
		t.Helper()
		s := e.told(step, "team.meeting.changed", others...)
		e.says(s, "team_meeting", lastPart(route), ends, map[string]any{"Change": change, "MeetingTitle": "Planlama", "MeetingId": lastPart(route),
			"OldStartsAt": oldStart, "StartsAt": start, "OldVenue": oldPlace, "Venue": place, "Online": true})
	}
	e.ok("leader", fiber.MethodPatch, route, `{"startsAt":"2026-12-11T13:00:00Z","location":"B-301"}`)
	e.ok("leader", fiber.MethodPatch, route, `{"startsAt":"2026-12-11T14:00:00Z"}`)
	says("moved twice", "moved", "11.12.2026 15:00", "11.12.2026 17:00", "B-201", "B-301", "2026-12-11T15:30:00Z")
	e.ok("leader", fiber.MethodPost, route+"/cancel", "")
	e.ok("leader", fiber.MethodPost, route+"/restore", "")
	e.nobody("called off and on again")
	e.ok("leader", fiber.MethodPatch, route, `{"location":"B-401"}`)
	e.ok("leader", fiber.MethodPost, route+"/cancel", "")
	says("called off, as they knew it", "cancelled", "", "11.12.2026 17:00", "", "B-301", "2026-12-11T15:30:00Z")
	e.ok("leader", fiber.MethodPost, route+"/restore", "")
	e.ok("leader", fiber.MethodPost, route+"/cancel", "")
	e.nobody("on again and called off")
	e.ok("leader", fiber.MethodPost, route+"/restore", "")
	says("on again, against what they knew", "restored", "", "11.12.2026 17:00", "B-301", "B-401", "2026-12-11T15:30:00Z")
	e.ok("leader", fiber.MethodPatch, route, `{"startsAt":"2026-12-11T15:00:00Z"}`)
	e.ok("leader", fiber.MethodPost, route+"/cancel", "")
	says("moved and called off", "cancelled", "", "11.12.2026 17:00", "", "B-401", "2026-12-11T15:30:00Z")
	e.ok("leader", fiber.MethodPost, route+"/restore", "")
	says("on again at the new hour", "restored", "11.12.2026 17:00", "11.12.2026 18:00", "", "B-401", "2026-12-11T16:30:00Z")

	// Told of it once, they hear of it however far it goes.
	e.ok("leader", fiber.MethodPatch, route, `{"startsAt":"2026-12-20T14:00:00Z"}`)
	says("moved far", "moved", "11.12.2026 18:00", "20.12.2026 17:00", "", "B-401", "2026-12-20T15:30:00Z")
	e.ok("leader", fiber.MethodPatch, route, `{"location":"B-501"}`)
	says("another place", "moved", "", "20.12.2026 17:00", "B-401", "B-501", "2026-12-20T15:30:00Z")
	// A change while the last one is being sent is told after it.
	e.ok("leader", fiber.MethodPatch, route, `{"startsAt":"2026-12-20T15:00:00Z"}`)
	e.during = func() { e.ok("leader", fiber.MethodPost, route+"/cancel", "") }
	says("the first", "moved", "20.12.2026 17:00", "20.12.2026 18:00", "", "B-501", "2026-12-20T16:30:00Z")
	says("the one meanwhile", "cancelled", "", "20.12.2026 18:00", "", "B-501", "2026-12-20T16:30:00Z")

	// Nobody was told that the far one was off.
	e.at("2026-12-21T10:00:00Z")
	e.ok("leader", fiber.MethodPost, far+"/restore", "")
	e.nobody("on again, unheard of")
	// Reminded, then called off; and one that is over.
	e.at("2026-12-21T13:00:00Z")
	e.at("2026-12-21T14:00:00Z")
	e.told("the reminder", "team.meeting.reminder", wholeTeam...)
	e.ok("leader", fiber.MethodPost, far+"/cancel", "")
	e.told("called off within its hour", "team.meeting.changed", others...)
	e.ok("leader", fiber.MethodPost, far+"/restore", "")
	e.now = time.Date(2026, 12, 21, 16, 0, 0, 0, time.UTC)
	e.nobody("over before it went")
	e.ok("leader", fiber.MethodPatch, far, `{"startsAt":"2026-12-21T20:00:00Z"}`)
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d queued for a meeting that was over", n)
	}
	// Pulled in to within a day.
	soon := e.meetingAt("leader", "2026-12-28T15:00:00Z", "")
	e.ok("leader", fiber.MethodPatch, soon, `{"startsAt":"2026-12-22T09:00:00Z"}`)
	e.told("pulled in", "team.meeting.changed", others...)
}

// A meeting put back on while a worker takes the notice that it is off waits
// for it, and is told after it.
func TestWorkspaceMeetingRestoredWhileTold(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	e.at("2026-12-10T15:00:00Z")
	route := e.meetingAt("leader", "2026-12-11T12:00:00Z", "")
	e.ok("leader", fiber.MethodPost, route+"/cancel", "")
	tx, err := e.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `UPDATE mail_outbox SET claim_token = gen_random_uuid(), claimed_until = now() + interval '1 minute' WHERE done_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	restored := make(chan rawResponse, 1)
	go func() { restored <- e.send("leader", fiber.MethodPost, route+"/restore", "") }()
	blocked := func() bool {
		return e.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%team_meeting_changed%'`) > 0
	}
	for until := time.Now().Add(20 * time.Second); !blocked(); time.Sleep(10 * time.Millisecond) {
		if len(restored) > 0 || time.Now().After(until) {
			t.Fatal("the restore did not wait for the worker")
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "restore", <-restored, fiber.StatusOK, "")
	e.exec(`UPDATE mail_outbox SET done_at = now(), outcome = 'sent', claim_token = NULL, claimed_until = NULL WHERE claim_token IS NOT NULL`)
	if s := e.told("on again", "team.meeting.changed", without("leader")...); s.variables["Change"] != "restored" {
		t.Fatalf("says %v", s.variables)
	}
}

// A series that moves or drops the meeting its people are about to come to
// tells them of that one alone; its day planned again is the same meeting.
func TestWorkspaceMeetingChangedBySeries(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	others := without("leader")
	e.at("2026-12-10T16:00:00Z")
	got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", `{"title":"Haftalık","weekday":5,"startTime":"18:00","durationMinutes":60,"location":"B-201"}`)
	wantStatus(t, "a series", got, fiber.StatusCreated, "")
	series := e.ws(airlab) + "/meeting-series/" + decode[meetingAnswer](t, got).ID
	const next = `SELECT count(*) FROM team_meetings WHERE starts_at < '2026-12-12T21:00:00Z' AND archived_at IS NULL`
	var id string
	if err := e.pool.QueryRow(t.Context(), `SELECT id::text FROM team_meetings ORDER BY starts_at LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	says := func(step, change, oldStart, start, ends string) {
		t.Helper()
		s := e.told(step, "team.meeting.changed", others...)
		e.says(s, "team_meeting", id, ends, map[string]any{"Change": change, "MeetingTitle": "Haftalık", "MeetingId": id,
			"OldStartsAt": oldStart, "StartsAt": start, "OldVenue": "", "Venue": "B-201", "Online": false})
	}
	e.nobody("made")
	e.ok("leader", fiber.MethodPatch, series, `{"startTime":"19:00"}`)
	says("another hour", "moved", "11.12.2026 18:00", "11.12.2026 19:00", "2026-12-11T17:00:00Z")
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":6}`)
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":5}`)
	e.nobody("another day and back")
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":6}`)
	says("another day", "cancelled", "", "11.12.2026 19:00", "2026-12-11T17:00:00Z")
	if n := e.count(next); n != 1 {
		t.Fatalf("%d meetings that week, want Saturday's", n)
	}
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":5}`)
	says("back", "restored", "", "11.12.2026 19:00", "2026-12-11T17:00:00Z")
	if n := e.count(next); n != 1 {
		t.Fatalf("%d meetings that week, want Friday's", n)
	}
	e.ok("leader", fiber.MethodDelete, series, "")
	says("ended", "cancelled", "", "11.12.2026 19:00", "2026-12-11T17:00:00Z")
}

// A day of a series whose change still waits is told as called off when the
// series drops it, however far it went; planned again after its old hour has
// passed, it is told as on again.
func TestWorkspaceMeetingChangedBySeriesLate(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	e.at("2026-12-10T16:00:00Z")
	got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", `{"title":"Haftalık","weekday":5,"startTime":"18:00","durationMinutes":60}`)
	wantStatus(t, "a series", got, fiber.StatusCreated, "")
	series := e.ws(airlab) + "/meeting-series/" + decode[meetingAnswer](t, got).ID
	e.ok("leader", fiber.MethodPatch, series, `{"startTime":"20:00"}`)
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":6}`)
	s := e.told("moved beyond a day, then dropped", "team.meeting.changed", without("leader")...)
	if s.variables["Change"] != "cancelled" || s.variables["StartsAt"] != "11.12.2026 18:00" {
		t.Fatalf("says %v", s.variables)
	}
	e.now = time.Date(2026, 12, 11, 17, 5, 0, 0, time.UTC)
	e.ok("leader", fiber.MethodPatch, series, `{"weekday":5,"startTime":"21:00"}`)
	said := map[any]workSent{}
	for _, s := range e.pass() {
		said[s.variables["Change"]] = s
	}
	on, off := said["restored"], said["cancelled"]
	if len(said) != 2 || on.source != s.source || on.variables["OldStartsAt"] != "11.12.2026 18:00" || on.variables["StartsAt"] != "11.12.2026 21:00" ||
		off.variables["StartsAt"] != "12.12.2026 20:00" {
		t.Fatalf("Friday planned again says %v, Saturday dropped %v", on.variables, off.variables)
	}
}

// Minutes published tell the meeting's people once; a correction nobody.
func TestWorkspaceMinutesNotice(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	meeting := e.held("cvLeader", "CV haftalık", e.ids[airlab+"/CV"])
	e.ok("cvLeader", fiber.MethodPut, meeting+"/minutes", minutesText(0, "Gizli karar"))
	e.nobody("a draft")
	e.publish("cvLeader", meeting)
	s := e.told("published", "team.meeting.minutes-published", "cvMember")
	e.says(s, "team_meeting", lastPart(meeting), "", map[string]any{
		"MeetingTitle": "CV haftalık", "MeetingId": lastPart(meeting), "StartsAt": "01.12.2026 13:00",
	})
	e.ok("cvLeader", fiber.MethodPut, meeting+"/minutes", minutesText(e.minutes("cvLeader", meeting).Version, "Düzeltme"))
	e.nobody("a correction")
}

// A poll tells who may vote that it is open, except who opened it, and a day
// before its close everybody who may, whoever voted: who has not is nobody's
// to know.
func TestWorkspacePollNotices(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	route := e.pollOf("leader", map[string]any{"description": "Gizli açıklama", "options": pollOptions("Robot", "Drone")})
	want := map[string]any{"PollTitle": "Sıradaki proje", "PollId": lastPart(route), "ClosesAt": "08.12.2026 21:00"}
	e.says(e.told("opened", "team.poll.opened", without("leader")...), "team_poll", lastPart(route), "2026-12-08T18:00:00Z", maps.Clone(want))
	e.vote("member", route, e.poll("member", route).option(t, "Robot").ID, 1)
	e.at("2026-12-07T17:59:00Z")
	e.nobody("before its day")
	e.at("2026-12-07T18:00:00Z")
	e.says(e.told("closing", "team.poll.closing", wholeTeam...), "team_poll", lastPart(route), "2026-12-08T18:00:00Z", maps.Clone(want))

	// Archived within the two minutes; one shorter than a day; one closed
	// early; one whose close moved.
	gone := e.pollOf("cvLeader", map[string]any{"scope": []string{e.ids[airlab+"/CV"]}, "closesAt": "2026-12-20T18:00:00Z"})
	e.ok("cvLeader", fiber.MethodPost, gone+"/archive", "")
	e.nobody("archived")
	short := e.pollOf("cvLeader", map[string]any{"scope": []string{e.ids[airlab+"/CV"]}, "closesAt": "2026-12-08T17:00:00Z"})
	e.told("opened "+short, "team.poll.opened", "cvMember")
	early := e.pollOf("cvLeader", map[string]any{"scope": []string{e.ids[airlab+"/CV"]}, "closesAt": "2026-12-10T18:00:00Z"})
	moved := e.pollOf("cvLeader", map[string]any{"scope": []string{e.ids[airlab+"/CV"]}, "closesAt": "2026-12-10T18:00:00Z"})
	e.told("two opened", "team.poll.opened", "cvMember", "cvMember")
	e.at("2026-12-09T17:00:00Z")
	if n := e.waiting(); n != 2 {
		t.Fatalf("%d wait, want the two that close on the 10th", n)
	}
	e.ok("cvLeader", fiber.MethodPost, early+"/close", "{}")
	e.ok("cvLeader", fiber.MethodPatch, moved, `{"closesAt":"2026-12-12T18:00:00Z"}`)
	e.at("2026-12-09T18:00:00Z")
	e.nobody("closed early, moved")
	e.at("2026-12-11T17:30:00Z")
	e.at("2026-12-11T18:00:00Z")
	if s := e.told("at the new close", "team.poll.closing", "cvLeader", "cvMember"); s.source.Ref != lastPart(moved) {
		t.Fatalf("of %s", s.source.Ref)
	}
}

// A notice tells its scope, except its writer, that it was written and
// nothing it says; an edit tells nobody, nor one archived at once.
func TestWorkspaceNoticePostedNotice(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	route := e.notice("cvLeader", `{"body":"Gizli not","scope":["`+e.ids[airlab+"/CV"]+`"]}`)
	e.says(e.told("written", "team.notice.posted", "cvMember"), "team_notice", lastPart(route), "", map[string]any{})
	e.ok("cvLeader", fiber.MethodPatch, route, `{"body":"Düzeltildi"}`)
	e.nobody("an edit")
	gone := e.notice("leader", `{"body":"Yanlış ekip"}`)
	e.ok("leader", fiber.MethodDelete, gone, "")
	e.nobody("archived")
}

const dueTask = `{"title":"Haftalık okuma","dueAt":"2026-12-08T20:59:00Z","submissionType":"none"`

// A due is told a day before to who still owes the task, once a due: an
// extension is told at its own day before.
func TestWorkspaceTaskDueSoon(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Dues: true})
	route := e.published(dueTask + `}`)
	e.nobody("published: the assignment has its own switch")
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "cvMember"), `{"excused":true}`)
	e.at("2026-12-07T15:00:00Z")
	e.at("2026-12-07T20:58:00Z")
	e.nobody("before its day")
	// Handed in after it was queued.
	e.ok("dk", fiber.MethodPost, route+"/submission", `{}`)
	e.at("2026-12-07T20:59:00Z")
	s := e.told("the day before", "team.task.due-soon", "nlpMember")
	e.says(s, "team_task", lastPart(route), "2026-12-08T20:59:00Z", map[string]any{
		"TaskTitle": "Haftalık okuma", "TeamTaskId": lastPart(route), "DueAt": "08.12.2026 23:59",
	})
	// Returned in the last day: the return says the due.
	e.ok("leader", fiber.MethodPost, e.assignmentOf(route, "member")+"/review", `{"version":1,"decision":"return","comment":"Eksik"}`)
	e.at("2026-12-07T21:10:00Z")
	e.nobody("again, and a return in the last day")

	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "nlpMember"), `{"dueAt":"2026-12-10T20:59:00Z"}`)
	e.told("extended", "team.task.changed", "nlpMember")
	e.at("2026-12-09T20:00:00Z")
	e.at("2026-12-09T20:59:00Z")
	if s := e.told("the day before the new due", "team.task.due-soon", "nlpMember"); s.variables["DueAt"] != "10.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	// Published, and pulled in, less than a day before.
	e.published(`{"title":"Yarına","dueAt":"2026-12-10T12:00:00Z","submissionType":"none"}`)
	far := e.published(`{"title":"Uzak","dueAt":"2026-12-20T12:00:00Z","submissionType":"none","people":["` + e.people["member"].String() + `"]}`)
	e.ok("leader", fiber.MethodPatch, far, `{"dueAt":"2026-12-10T12:00:00Z"}`)
	e.at("2026-12-09T21:01:00Z")
	e.told("pulled in", "team.task.changed", "member")
	e.at("2026-12-10T11:00:00Z")
	e.nobody("less than a day before")
}

// A due that moves is told to whose it moved and who still owes the task:
// the task's, a person's own and the bulk extension.
func TestWorkspaceTaskDueChanged(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Dues: true})
	route := e.published(dueTask + `}`)
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPatch, route, `{"title":"Okuma"}`)
	e.nobody("another field")
	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "cvMember"), `{"dueAt":"2026-12-12T20:59:00Z"}`)
	s := e.told("a person's own", "team.task.changed", "cvMember")
	e.says(s, "team_task", lastPart(route), "", map[string]any{"TaskTitle": "Okuma", "TeamTaskId": lastPart(route), "DueAt": "12.12.2026 23:59"})
	// cvMember's own is later still, and member handed it in.
	e.ok("leader", fiber.MethodPatch, route, `{"dueAt":"2026-12-10T20:59:00Z"}`)
	e.told("the task's", "team.task.changed", "nlpMember", "dk")
	e.ok("leader", fiber.MethodPost, route+"/extensions", `{"dueAt":"2026-12-11T20:59:00Z"}`)
	if s := e.told("the bulk extension", "team.task.changed", "nlpMember", "dk"); s.variables["DueAt"] != "11.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}

	// Moved twice before it goes: once, with the last. Moved and put back:
	// nothing. The same move later is told again.
	move := func(day string) {
		t.Helper()
		e.ok("leader", fiber.MethodPatch, route, `{"dueAt":"2026-12-`+day+`T20:59:00Z"}`)
	}
	move("14")
	move("15")
	s = e.told("moved twice", "team.task.changed", "cvMember", "nlpMember", "dk")
	if s.variables["DueAt"] != "15.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	move("16")
	move("15")
	e.nobody("put back")
	move("16")
	e.told("moved after all", "team.task.changed", "cvMember", "nlpMember", "dk")

	// Moved while a notice is being sent: that one read the due before.
	named := e.published(`{"title":"Kişiye","dueAt":"2026-12-20T09:00:00Z","submissionType":"none","people":["` + e.people["member"].String() + `"]}`)
	e.ok("leader", fiber.MethodPatch, named, `{"dueAt":"2026-12-21T09:00:00Z"}`)
	e.during = func() { e.ok("leader", fiber.MethodPatch, named, `{"dueAt":"2026-12-22T09:00:00Z"}`) }
	if s := e.told("while sending", "team.task.changed", "member"); s.variables["DueAt"] != "21.12.2026 12:00" {
		t.Fatalf("says %v", s.variables)
	}
	if s := e.told("the move meanwhile", "team.task.changed", "member"); s.variables["DueAt"] != "22.12.2026 12:00" {
		t.Fatalf("says %v", s.variables)
	}

	// SkyNotify refused one for now: its next try says the new due. It gave
	// no answer to one: it may have taken it, so the new due goes on its own.
	for _, c := range []struct {
		code, first, then string
		want              int
	}{{"skynotify_503", "23", "24", 1}, {mailoutbox.NoAnswer, "25", "26", 2}} {
		e.ok("leader", fiber.MethodPatch, named, `{"dueAt":"2026-12-`+c.first+`T09:00:00Z"}`)
		e.exec(`UPDATE mail_outbox SET attempts = 1, error_code = $1 WHERE done_at IS NULL`, c.code)
		e.ok("leader", fiber.MethodPatch, named, `{"dueAt":"2026-12-`+c.then+`T09:00:00Z"}`)
		if s := e.told(c.code, "team.task.changed", slices.Repeat([]string{"member"}, c.want)...); s.variables["DueAt"] != c.then+".12.2026 12:00" {
			t.Fatalf("after %s says %v", c.code, s.variables)
		}
	}
}

// One change is one notice: a task assigned or returned to the person that
// still waits says the new due itself.
func TestWorkspaceTaskDueChangedOnce(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Dues: true})
	e.store.NotifyTasks(true)
	route := e.published(dueTask + `}`)
	e.ok("leader", fiber.MethodPatch, route, `{"dueAt":"2026-12-09T20:59:00Z"}`)
	if s := e.told("published and moved", "team.task.assigned", without("leader", "cvLeader")...); s.variables["DueAt"] != "09.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	review := e.assignmentOf(route, "member") + "/review"
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, review, `{"version":1,"decision":"return","comment":"Eksik","dueAt":"2026-12-12T20:59:00Z"}`)
	if s := e.told("returned with a due", "team.task.returned", "member"); s.variables["DueAt"] != "12.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	// Moved, and returned before that notice went.
	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "member"), `{"dueAt":"2026-12-13T20:59:00Z"}`)
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"return","comment":"Yine"}`)
	if s := e.told("moved, then returned", "team.task.returned", "member"); s.variables["DueAt"] != "13.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	// Returned, and moved before that notice went.
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, review, `{"version":3,"decision":"return","comment":"Son"}`)
	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "member"), `{"dueAt":"2026-12-14T20:59:00Z"}`)
	if s := e.told("returned, then moved", "team.task.returned", "member"); s.variables["DueAt"] != "14.12.2026 23:59" {
		t.Fatalf("says %v", s.variables)
	}
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d rows still wait", n)
	}
}

// On Monday at nine the Leaders of the Team are told the week that ended, in
// the report's own numbers, once.
func TestWorkspaceWeeklyDigest(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Digest: true})
	seedReport(t, e.workspaceEnv)
	e.at("2026-11-29T09:00:00Z")
	e.at("2026-11-30T05:59:00Z")
	e.nobody("before Monday at nine")
	e.at("2026-11-30T06:00:00Z")
	if err := workspace.NewNoticeJob(e.svc).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := e.told("Monday at nine", "team.leader.weekly-digest", "leader")
	report := decode[struct {
		People []struct {
			Attention []struct{} `json:"attention"`
		} `json:"people"`
		Alerts []alertAnswer `json:"alerts"`
	}](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report", ""))
	attention, alerts := 0, []map[string]string{}
	for _, p := range report.People {
		if len(p.Attention) > 0 {
			attention++
		}
	}
	for _, a := range report.Alerts {
		alerts = append(alerts, map[string]string{"Code": a.Code})
	}
	if attention == 0 || len(alerts) == 0 {
		t.Fatalf("the report has %d members and %d alerts to tell", attention, len(alerts))
	}
	// Derlem alone was held in the week: one came of two; 5.1.10 was due.
	e.says(s, "team", e.ids[airlab], "", map[string]any{
		"WeekStart": "23.11.2026", "WeekEnd": "29.11.2026", "MeetingCount": 1, "AttendanceRate": "50", "MissingCount": 1,
		"AttentionCount": attention, "Alerts": alerts,
	})
	e.at("2026-11-30T12:00:00Z")
	e.nobody("again")
	e.at("2026-12-01T06:00:00Z")
	e.nobody("Tuesday")
	// A quiet week still tells its alerts, its rate unknown.
	e.at("2026-12-07T06:00:00Z")
	if s := e.told("a quiet week", "team.leader.weekly-digest", "leader"); s.variables["MeetingCount"] != 0 || s.variables["AttendanceRate"] != "" || s.variables["WeekStart"] != "30.11.2026" {
		t.Fatalf("says %v", s.variables)
	}
}

// With nothing to count and no alert there is no digest: the Leader's status
// is fresh, and a meeting was held within three weeks.
func TestWorkspaceWeeklyDigestOfNothing(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Digest: true})
	s := &reportSeed{workspaceEnv: e.workspaceEnv, meetings: map[string]uuid.UUID{}, tasks: map[string]uuid.UUID{}}
	s.meeting("Haftalık", "", "2026-11-26", "closed", reportSeason, map[string]string{"leader": "present", "member": "present"})
	e.ok("leader", fiber.MethodPost, e.ws(airlab)+"/status-updates", `{"status":"on_track","note":""}`)
	e.at("2026-12-07T06:00:00Z")
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d queued", n)
	}
	e.nobody("nothing to say")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d still wait", n)
	}
}

// A Team whose last status update is two weeks old, or that never had one,
// reminds its Leaders, once in two weeks.
func TestWorkspaceStatusReminder(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{Status: true})
	e.at("2026-12-02T06:59:00Z")
	e.nobody("before ten")
	e.at("2026-12-02T07:00:00Z")
	e.says(e.told("never", "team.status.reminder", "leader"), "team", e.ids[airlab], "", map[string]any{"LastStatusAt": ""})
	for _, day := range []string{"2026-12-02T14:00:00Z", "2026-12-03T07:00:00Z", "2026-12-15T07:00:00Z"} {
		e.at(day)
		// Another core, which has not queued the day's.
		if err := workspace.NewNoticeJob(e.svc).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		e.nobody(day)
	}
	e.at("2026-12-16T07:00:00Z")
	e.told("two weeks later", "team.status.reminder", "leader")

	e.now = time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	e.ok("leader", fiber.MethodPost, e.ws(airlab)+"/status-updates", `{"status":"at_risk","note":"Gizli"}`)
	e.at("2026-12-30T07:00:00Z")
	e.nobody("ten days old")
	e.at("2027-01-04T07:00:00Z")
	// Written after it was queued.
	e.ok("leader", fiber.MethodPost, e.ws(airlab)+"/status-updates", `{"status":"on_track","note":""}`)
	e.nobody("a new one meanwhile")
	e.at("2027-01-18T07:00:00Z")
	if s := e.told("two weeks old", "team.status.reminder", "leader"); s.variables["LastStatusAt"] != "04.01.2027" {
		t.Fatalf("says %v", s.variables)
	}
}

// An update runs the core with the switch just turned on beside the one it
// replaces, which does not tell the stream, or has not the Team in its pilot,
// and works the same outbox. Neither loses the week's digest or the two
// weeks' reminder; switched off for good, it is settled and does not count as
// told.
func TestWorkspaceLeaderNoticesWhileCoreIsReplaced(t *testing.T) {
	t.Parallel()
	for name, old := range map[string]func(*workEnv) map[mailoutbox.Kind]mailoutbox.Deliverer{
		"the switch is off": func(e *workEnv) map[mailoutbox.Kind]mailoutbox.Deliverer {
			untold := e.store.Untold(func() time.Time { return e.now })
			return map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindTeamWeeklyDigest: untold, mailoutbox.KindTeamStatusReminder: untold}
		},
		"the Team is not in the pilot": func(e *workEnv) map[mailoutbox.Kind]mailoutbox.Deliverer {
			notices, err := workspace.NewWorkNotices(e.service("pilot", "WEBLAB"), e, e.prefs)
			if err != nil {
				e.t.Fatal(err)
			}
			return notices.Deliverers(everyStream)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newWorkEnv(t, workspace.NoticeStreams{Digest: true, Status: true})
			seedReport(t, e.workspaceEnv)
			before, after := old(e), e.deliverers
			both := func(step string) {
				t.Helper()
				if n := e.waiting(); n != 2 {
					t.Fatalf("%s: %d wait", step, n)
				}
			}
			told := func(step string) {
				t.Helper()
				e.deliverers = after
				var types []string
				for _, s := range e.pass() {
					types = append(types, s.typ)
				}
				slices.Sort(types)
				if !slices.Equal(types, []string{"team.leader.weekly-digest", "team.status.reminder"}) {
					t.Fatalf("%s: %v went", step, types)
				}
			}
			e.at("2026-12-07T08:00:00Z")
			if n := e.count(`SELECT count(*) FROM mail_outbox WHERE next_attempt_at = $1`, e.now.Add(workspace.TaskNoticeDelay)); n != 2 {
				t.Fatalf("%d go two minutes later", n)
			}
			// The old core gets to them first, up to its last minute.
			e.deliverers = before
			for _, minutes := range []time.Duration{2, 9} {
				e.now = time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC).Add(minutes*time.Minute - time.Second)
				e.nobody("by the old core")
				both("left to the new one")
			}
			told("by the new core")

			// Two weeks later the switch goes on and off again within minutes.
			e.at("2026-12-21T08:00:00Z")
			both("queued")
			e.deliverers = before
			e.at("2026-12-21T08:10:00Z")
			e.nobody("off")
			if n := e.waiting(); n != 0 {
				t.Fatalf("%d still wait", n)
			}
			// On again the same day.
			e.job = workspace.NewNoticeJob(e.svc)
			e.at("2026-12-21T12:00:00Z")
			both("queued again")
			told("the same day")
		})
	}
}

// Whom a notice goes to is read when it goes: not a person being erased, not
// one whose e-mail is off for the Team's work by mail, and in the Team
// wherever it was moved. SkyNotify away leaves it waiting under its key.
func TestWorkspaceWorkNoticeRecipients(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, memberStreams)
	e.pollOf("leader", nil)
	e.exec(`UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, e.people["member"])
	off := false
	if _, err := e.prefs.Update(t.Context(), e.people["cvMember"], []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Team(e.ids[airlab], commpref.KindTeamWork), Enabled: &off}}); err != nil {
		t.Fatal(err)
	}
	area, err := e.dir.CreateSubgroup(t.Context(), e.ids["/UYELER"], "ORGANIZASYON", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.delegation.WorkspaceGroup(t.Context(), e.ids[airlab]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dir.MoveGroup(t.Context(), e.ids[airlab], area.ID); err != nil {
		t.Fatal(err)
	}
	e.refuse = &mail.SendError{Status: http.StatusServiceUnavailable}
	e.nobody("SkyNotify is away")
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d wait", n)
	}
	e.refuse = nil
	s := e.told("moved", "team.poll.opened", without("leader", "member")...)
	for id, channels := range s.channels {
		want := []string{"email"}
		if id == e.people["cvMember"] {
			want = []string{}
		}
		if channels == nil || !slices.Equal(channels, want) {
			t.Fatalf("%s: %v, want %v", id, channels, want)
		}
	}
}

// Off, a stream queues nothing, and turned on it tells nothing of before.
// With the workspace closed nothing is sent. The job says when it last ran
// and what waits too long.
func TestWorkspaceWorkNoticesOff(t *testing.T) {
	t.Parallel()
	e := newWorkEnv(t, workspace.NoticeStreams{})
	meeting := e.held("leader", "Haftalık")
	e.ok("leader", fiber.MethodPut, meeting+"/minutes", minutesText(0, "Not"))
	e.publish("leader", meeting)
	e.notice("leader", `{"body":"Not"}`)
	e.pollOf("leader", nil)
	route := e.published(dueTask + `}`)
	e.ok("leader", fiber.MethodPatch, route, `{"dueAt":"2026-12-09T20:59:00Z"}`)
	soon := e.meetingAt("leader", "2026-12-07T09:30:00Z", "")
	e.at("2026-12-07T08:00:00Z")
	e.ok("leader", fiber.MethodPatch, soon, `{"location":"B-201"}`)
	e.ok("leader", fiber.MethodPost, soon+"/cancel", "")
	e.ok("leader", fiber.MethodPost, soon+"/restore", "")
	if n := e.count(`SELECT (SELECT count(*) FROM mail_outbox) + (SELECT count(*) FROM team_work_notices)`); n != 0 {
		t.Fatalf("%d queued while off", n)
	}
	if m := e.job.Prometheus(); strings.Contains(m, "last_success") || !strings.Contains(m, `skylab_team_work_notices_on{type="team.poll.closing"} 0`) {
		t.Fatalf("metrics while off\n%s", m)
	}

	e.store.NotifyWork(everyStream)
	e.at("2026-12-07T08:01:00Z")
	kinds := map[string]int{"team_meeting_reminder": 1, "team_weekly_digest": 1, "team_status_reminder": 1}
	for kind, want := range kinds {
		if n := e.count(`SELECT count(*) FROM mail_outbox WHERE kind = $1`, kind); n != want {
			t.Fatalf("%d %s queued, want %d", n, kind, want)
		}
	}
	if n := e.waiting(); n != 3 {
		t.Fatalf("%d wait, want what is still to come", n)
	}
	want := fmt.Sprintf("skylab_team_work_notices_last_success_timestamp_seconds %d\n", e.now.Unix())
	if m := e.job.Prometheus(); !strings.Contains(m, want) || !strings.Contains(m, "skylab_team_work_notices_last_run_failed 0\n") {
		t.Fatalf("metrics\n%s", m)
	}
	e.exec(`UPDATE mail_outbox SET next_attempt_at = now() + interval '1 hour'`)
	e.exec(`UPDATE mail_outbox SET next_attempt_at = now() - interval '16 minutes' WHERE kind = 'team_weekly_digest'`)
	e.at("2026-12-07T08:02:00Z")
	if m := e.job.Prometheus(); !strings.Contains(m, "skylab_team_work_notices_overdue 1\n") {
		t.Fatalf("metrics\n%s", m)
	}

	closed, err := workspace.NewWorkNotices(e.service("off", ""), e, e.prefs)
	if err != nil {
		t.Fatal(err)
	}
	for kind := range kinds {
		var ref uuid.UUID
		if err := e.pool.QueryRow(t.Context(), `SELECT ref_id FROM mail_outbox WHERE kind = $1`, kind).Scan(&ref); err != nil {
			t.Fatal(err)
		}
		// Too new, it may be another core's to send.
		tell := closed.Deliverers(everyStream)[mailoutbox.Kind(kind)]
		if err := tell.DeliverMail(t.Context(), ref, "k"); err == nil || errors.Is(err, mailoutbox.ErrNothingToSend) {
			t.Fatalf("%s a minute old, with the workspace closed: %v", kind, err)
		}
		e.exec(`UPDATE team_work_notices SET created_at = created_at - interval '10 minutes' WHERE id = $1`, ref)
		if err := tell.DeliverMail(t.Context(), ref, "k"); !errors.Is(err, mailoutbox.ErrNothingToSend) || len(e.sent) != 0 {
			t.Fatalf("%s with the workspace closed: %v, %d sent", kind, err, len(e.sent))
		}
	}
	// What was told is forgotten two months later, with the switch off too.
	e.now = e.now.AddDate(0, 0, 61)
	e.svc.RunOnce(t.Context())
	if n := e.count(`SELECT count(*) FROM team_work_notices`); n != 0 {
		t.Fatalf("%d remembered", n)
	}
}
