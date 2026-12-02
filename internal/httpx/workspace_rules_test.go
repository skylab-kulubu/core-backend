package httpx_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// meeting creates a meeting in the workspace of path as as and answers its
// route.
func (e *workspaceEnv) meeting(as, path, body string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodPost, e.ws(path)+"/meetings", body)
	wantStatus(e.t, as+" creates a meeting", got, fiber.StatusCreated, "")
	return e.ws(path) + "/meetings/" + decode[meetingAnswer](e.t, got).ID
}

// codeAs is an open meeting's code read by as.
func (e *workspaceEnv) codeAs(as, meeting string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, meeting+"/code", "")
	wantStatus(e.t, as+" reads the code", got, fiber.StatusOK, "")
	return decode[codeAnswer](e.t, got).Code
}

func (e *workspaceEnv) failures(who string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM team_checkin_failures WHERE user_id = $1`, e.people[who]).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

const ninetyTen = `{"title":"Haftalık","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60}`

// With every workspace open, a record is reached only through its own
// Team's path: another Team's path names no such meeting or series (404)
// for that Team's readers, Privileged included, and a person who does not
// read that Team's workspace is refused before any record (403). Nothing
// the requests asked for happens.
func TestWorkspaceRecordsStayInTheirTeam(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	web := "/UYELER/ARGE/WEBLAB"
	meeting := e.meeting("leader", airlab, ninetyTen)
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meeting-series", `{"title":"Seri","weekday":3,"startTime":"18:00","durationMinutes":60}`)
	wantStatus(t, "series", got, fiber.StatusCreated, "")
	seriesID := decode[meetingAnswer](t, got).ID
	wantStatus(t, "WEBLAB is open", e.send("webLeader", fiber.MethodGet, e.ws(web), ""), fiber.StatusOK, "")

	through := e.ws(web) + "/meetings/" + meeting[strings.LastIndex(meeting, "/")+1:]
	requests := []struct{ method, path, body string }{
		{fiber.MethodGet, through, ""},
		{fiber.MethodPatch, through, `{"title":"X"}`},
		{fiber.MethodPost, through + "/cancel", ""},
		{fiber.MethodPost, through + "/restore", ""},
		{fiber.MethodPost, through + "/open", ""},
		{fiber.MethodPost, through + "/close", ""},
		{fiber.MethodGet, through + "/code", ""},
		{fiber.MethodGet, through + "/attendance", ""},
		{fiber.MethodGet, through + "/attendance/changes", ""},
		{fiber.MethodPut, through + "/attendance/" + e.people["member"].String(), `{"status":"absent"}`},
		{fiber.MethodPut, through + "/absence-notice", `{"note":"x"}`},
		{fiber.MethodDelete, through + "/absence-notice", ""},
		{fiber.MethodPatch, e.ws(web) + "/meeting-series/" + seriesID, `{"title":"X"}`},
		{fiber.MethodDelete, e.ws(web) + "/meeting-series/" + seriesID, ""},
	}
	for _, as := range []string{"webLeader", "outsider", "yk", "admin", "dk"} {
		for _, r := range requests {
			wantStatus(t, as+" "+r.method+" "+r.path, e.send(as, r.method, r.path, r.body), fiber.StatusNotFound, "")
		}
	}
	// AIRLAB's own Leader and member read no WEBLAB workspace.
	for _, as := range []string{"leader", "member"} {
		for _, r := range requests {
			wantStatus(t, as+" "+r.method+" "+r.path, e.send(as, r.method, r.path, r.body), fiber.StatusForbidden, "")
		}
	}
	// The meeting and the series are as they were.
	got = e.send("leader", fiber.MethodGet, meeting, "")
	if m := decode[meetingAnswer](t, got); m.Status != "open" || m.Title != "Haftalık" {
		t.Fatalf("the meeting after the other Team's requests %s", got.body)
	}
	a := decode[attendanceAnswer](t, e.send("leader", fiber.MethodGet, meeting+"/attendance", ""))
	if a.Counts["present"]+a.Counts["late"]+a.Counts["excused"]+a.Counts["absent"] != 0 || a.Counts["notices"] != 0 {
		t.Fatalf("the attendance after the other Team's requests %+v", a.Counts)
	}
	series := decode[[]meetingAnswer](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/meeting-series", ""))
	if len(series) != 1 || series[0].Title != "Seri" {
		t.Fatalf("the series after the other Team's requests %+v", series)
	}
	// A WEBLAB member's check-in with the AIRLAB code names nothing.
	wantStatus(t, "outsider checks in", e.checkIn("outsider", e.code(meeting)), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
}

// Who takes an attendance: a Sub-team's Leader reads a whole-Team meeting
// but neither opens it, reads its code, marks nor closes it (403), and
// does not even read another Sub-team's meeting (404). DK, a member of
// NLP, writes nothing but does their own work there: their absence notice
// and their check-in.
func TestWorkspaceAttendanceWhoTakesIt(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	whole := e.meeting("leader", airlab, ninetyTen)
	nlp := e.meeting("leader", airlab, `{"title":"NLP","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[airlab+"/NLP"]+`"]}`)

	wantStatus(t, "dk's notice", e.send("dk", fiber.MethodPut, nlp+"/absence-notice", `{"note":"Yoldayım"}`), fiber.StatusOK, "")
	wantStatus(t, "dk takes it back", e.send("dk", fiber.MethodDelete, nlp+"/absence-notice", ""), fiber.StatusNoContent, "")
	wantStatus(t, "dk's notice again", e.send("dk", fiber.MethodPut, nlp+"/absence-notice", `{"note":"Geç kalırım"}`), fiber.StatusOK, "")

	wantStatus(t, "cvLeader opens the whole Team's", e.send("cvLeader", fiber.MethodPost, whole+"/open", ""), fiber.StatusForbidden, "")
	wantStatus(t, "cvLeader reads the whole Team's", e.send("cvLeader", fiber.MethodGet, whole, ""), fiber.StatusOK, "")
	for _, route := range []string{whole, nlp} {
		wantStatus(t, "open", e.send("leader", fiber.MethodPost, route+"/open", ""), fiber.StatusOK, "")
	}
	markCV := `{"status":"excused"}`
	wantStatus(t, "cvLeader reads the code", e.send("cvLeader", fiber.MethodGet, whole+"/code", ""), fiber.StatusForbidden, "")
	wantStatus(t, "cvLeader marks", e.send("cvLeader", fiber.MethodPut, whole+"/attendance/"+e.people["cvMember"].String(), markCV), fiber.StatusForbidden, "")
	wantStatus(t, "cvLeader closes", e.send("cvLeader", fiber.MethodPost, whole+"/close", ""), fiber.StatusForbidden, "")
	wantStatus(t, "cvLeader reads the changes", e.send("cvLeader", fiber.MethodGet, whole+"/attendance/changes", ""), fiber.StatusForbidden, "")
	if a := decode[attendanceAnswer](t, e.send("cvLeader", fiber.MethodGet, whole+"/attendance", "")); a.Rows != nil {
		t.Fatalf("cvLeader reads everyone's rows of the whole Team's meeting")
	}

	// The NLP meeting is no record of the CV Leader's.
	for _, r := range []struct{ method, path, body string }{
		{fiber.MethodGet, nlp, ""},
		{fiber.MethodPatch, nlp, `{"title":"X"}`},
		{fiber.MethodPost, nlp + "/close", ""},
		{fiber.MethodGet, nlp + "/code", ""},
		{fiber.MethodGet, nlp + "/attendance", ""},
		{fiber.MethodPut, nlp + "/attendance/" + e.people["nlpMember"].String(), `{"status":"absent"}`},
		{fiber.MethodPut, nlp + "/absence-notice", `{"note":"x"}`},
	} {
		wantStatus(t, "cvLeader "+r.method+" "+r.path, e.send("cvLeader", r.method, r.path, r.body), fiber.StatusNotFound, "")
	}
	wantStatus(t, "cvLeader's check-in at NLP", e.checkIn("cvLeader", e.code(nlp)), fiber.StatusForbidden, workspace.CodeNotInScope)

	// DK checks in at both: their own row, as any member's.
	type checkIn struct {
		Status  string `json:"status"`
		Meeting struct {
			Title string `json:"title"`
		} `json:"meeting"`
	}
	for _, route := range []string{nlp, whole} {
		code := e.code(route)
		got := e.checkIn("dk", code)
		wantStatus(t, "dk checks in", got, fiber.StatusOK, "")
		if c := decode[checkIn](t, got); c.Status != "present" {
			t.Fatalf("dk's check-in %s", got.body)
		}
	}
	wantStatus(t, "dk marks", e.send("dk", fiber.MethodPut, nlp+"/attendance/"+e.people["nlpMember"].String(), `{"status":"absent"}`), fiber.StatusForbidden, "")
	wantStatus(t, "dk closes", e.send("dk", fiber.MethodPost, nlp+"/close", ""), fiber.StatusForbidden, "")
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, nlp+"/close", ""), fiber.StatusOK, "")
	if st := e.statuses(nlp); st["dk"] != "present" || st["nlpMember"] != "absent" || len(st) != 2 {
		t.Fatalf("NLP after the close %v", st)
	}
}

// The close counts what the meeting and the Team say: a meeting without
// its Leaders expects none of them (the Team's nor a Sub-team's), and a
// Team that does not count absence notices leaves the one who sent one
// Absent.
func TestWorkspaceCloseFollowsTheSettings(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	got := e.send("leader", fiber.MethodPut, "/v1/groups/"+e.ids[airlab]+"/settings", `{"absenceNoticeExcused":false}`)
	wantStatus(t, "notices off", got, fiber.StatusOK, "")
	if want := `{"competitionManagers":"leaders","newsMemberAuthoring":"leaders","meetingLateMinutes":10,"absenceNoticeExcused":false}`; string(got.body) != want {
		t.Fatalf("settings %s, want %s", got.body, want)
	}
	meeting := e.meeting("leader", airlab, `{"title":"Üyeler","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"leadersIncluded":false}`)
	wantStatus(t, "nlp notice", e.send("nlpMember", fiber.MethodPut, meeting+"/absence-notice", `{"note":"Sınav"}`), fiber.StatusOK, "")
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "member checks in", e.checkIn("member", e.code(meeting)), fiber.StatusOK, "")
	live := decode[attendanceAnswer](t, e.send("leader", fiber.MethodGet, meeting+"/attendance", ""))
	if live.Counts["pending"] != 3 || live.Counts["present"] != 1 {
		t.Fatalf("the live list without the Leaders %+v", live.Counts)
	}
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	got = e.send("leader", fiber.MethodGet, meeting+"/attendance", "")
	rows := map[string]string{}
	for _, r := range decode[attendanceAnswer](t, got).Rows {
		rows[r.FirstName] = r.Status + ":" + r.Source
	}
	want := map[string]string{"member": "present:code", "cvMember": "absent:close", "nlpMember": "absent:close", "dk": "absent:close"}
	if len(rows) != len(want) {
		t.Fatalf("rows after the close %v, want %v", rows, want)
	}
	for who, row := range want {
		if rows[who] != row {
			t.Errorf("%s after the close %q, want %q", who, rows[who], row)
		}
	}
}

// Wrong codes sent at once: the person's lock lets five through as wrong
// (422) and refuses the rest (429), and the database keeps five. An
// attempt that is no wrong code (right, or not in the scope) is taken
// back.
func TestWorkspaceCheckInLimitHoldsAtOnce(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	token := e.token("member")
	const attempts = 20
	statuses := make(chan int, attempts)
	var wg sync.WaitGroup
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(fiber.MethodPost, "/v1/workspaces/check-in", strings.NewReader(`{"code":"000000"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
			if err != nil {
				statuses <- 0
				return
			}
			resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[fiber.StatusUnprocessableEntity] != workspace.MaxFailures || counts[fiber.StatusTooManyRequests] != attempts-workspace.MaxFailures {
		t.Fatalf("%d wrong codes at once: %v, want %d × 422 and the rest 429", attempts, counts, workspace.MaxFailures)
	}
	if n := e.failures("member"); n != workspace.MaxFailures {
		t.Fatalf("%d wrong codes kept, want %d", n, workspace.MaxFailures)
	}

	meeting := e.meeting("leader", airlab, `{"title":"CV","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[airlab+"/CV"]+`"]}`)
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	code := e.code(meeting)
	wantStatus(t, "cvMember's wrong code", e.checkIn("cvMember", otherCode(code)), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	wantStatus(t, "cvMember's right code", e.checkIn("cvMember", code), fiber.StatusOK, "")
	if n := e.failures("cvMember"); n != 1 {
		t.Fatalf("cvMember keeps %d wrong codes, want 1", n)
	}
	wantStatus(t, "nlpMember at CV", e.checkIn("nlpMember", code), fiber.StatusForbidden, workspace.CodeNotInScope)
	if n := e.failures("nlpMember"); n != 0 {
		t.Fatalf("nlpMember keeps %d wrong codes, want 0", n)
	}
}

// The workspace's two Team settings are a top Team's whose workspace is
// open: outside the pilot, on a Sub-team, and with the switch off they are
// neither written nor answered, and a body of nothing else is 400.
func TestWorkspaceTeamSettingsFollowTheSwitch(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	web, cv := "/UYELER/ARGE/WEBLAB", airlab+"/CV"
	put := func(env *workspaceEnv, as, path, body string) rawResponse {
		return env.send(as, fiber.MethodPut, "/v1/groups/"+env.ids[path]+"/settings", body)
	}
	attribute := func(env *workspaceEnv, path, name string) string {
		g, err := env.dir.GetGroup(context.Background(), env.ids[path])
		if err != nil {
			t.Fatal(err)
		}
		return g.Attributes[name]
	}
	answer := func(name string, got rawResponse, want string) {
		t.Helper()
		wantStatus(t, name, got, fiber.StatusOK, "")
		if string(got.body) != want {
			t.Errorf("%s: %s, want %s", name, got.body, want)
		}
	}
	answer("AIRLAB, in the pilot", put(e, "leader", airlab, `{"meetingLateMinutes":5}`),
		`{"competitionManagers":"leaders","newsMemberAuthoring":"leaders","meetingLateMinutes":5,"absenceNoticeExcused":true}`)

	wantStatus(t, "WEBLAB, outside the pilot", put(e, "webLeader", web, `{"meetingLateMinutes":5}`), fiber.StatusBadRequest, "")
	answer("WEBLAB with another setting", put(e, "webLeader", web, `{"competitionManagers":"members","absenceNoticeExcused":false}`),
		`{"competitionManagers":"members","newsMemberAuthoring":"leaders"}`)
	wantStatus(t, "WEBLAB out of range", put(e, "webLeader", web, `{"competitionManagers":"members","meetingLateMinutes":241}`), fiber.StatusBadRequest, "")
	if v := attribute(e, web, "team_absence_notice_excused"); v != "" {
		t.Errorf("WEBLAB's notice setting written: %q", v)
	}

	wantStatus(t, "a Sub-team", put(e, "leader", cv, `{"meetingLateMinutes":5}`), fiber.StatusBadRequest, "")
	answer("a Sub-team with another setting", put(e, "leader", cv, `{"competitionManagers":"leaders","meetingLateMinutes":5}`),
		`{"competitionManagers":"leaders","newsMemberAuthoring":"leaders"}`)
	if v := attribute(e, cv, "team_meeting_late_minutes"); v != "" {
		t.Errorf("CV's late setting written: %q", v)
	}

	off := newWorkspaceEnv(t, "")
	wantStatus(t, "off", put(off, "leader", airlab, `{"absenceNoticeExcused":false}`), fiber.StatusBadRequest, "")
	answer("off with another setting", put(off, "leader", airlab, `{"competitionManagers":"leaders","meetingLateMinutes":5}`),
		`{"competitionManagers":"leaders","newsMemberAuthoring":"leaders"}`)
	if v := attribute(off, airlab, "team_meeting_late_minutes"); v != "" {
		t.Errorf("the late setting written with the switch off: %q", v)
	}
}

// The job closes a meeting left open whose workspace is no longer open:
// AIRLAB, out of the pilot, as any other (the people of the Team now);
// WEBLAB, whose Group is gone, with the rows it has.
func TestWorkspaceCloseJobOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	web := "/UYELER/ARGE/WEBLAB"
	air := e.meeting("leader", airlab, ninetyTen)
	webMeeting := e.meeting("webLeader", web, ninetyTen)
	wantStatus(t, "open AIRLAB", e.send("leader", fiber.MethodPost, air+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "open WEBLAB", e.send("webLeader", fiber.MethodPost, webMeeting+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "member checks in", e.checkIn("member", e.code(air)), fiber.StatusOK, "")
	wantStatus(t, "outsider checks in", e.checkIn("outsider", e.codeAs("webLeader", webMeeting)), fiber.StatusOK, "")

	ctx := context.Background()
	if err := e.dir.DeleteGroup(ctx, e.ids[web]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	// Two hours past the end, a core whose pilot opens neither Team runs
	// the job.
	e.now = time.Date(2026, 12, 1, 12, 11, 0, 0, time.UTC)
	e.service("pilot", "GECEKODU").RunOnce(ctx)

	statuses := e.statuses(air)
	want := map[string]string{"member": "present", "leader": "absent", "cvLeader": "absent", "cvMember": "absent", "nlpMember": "absent", "dk": "absent"}
	if len(statuses) != len(want) {
		t.Fatalf("AIRLAB after the job %v", statuses)
	}
	for who, st := range want {
		if statuses[who] != st {
			t.Errorf("AIRLAB: %s %q, want %q", who, statuses[who], st)
		}
	}
	webID := webMeeting[strings.LastIndex(webMeeting, "/")+1:]
	var status, rows string
	if err := e.pool.QueryRow(ctx, `SELECT m.status, COALESCE((SELECT string_agg(a.status || ':' || a.source, ',') FROM team_meeting_attendance a WHERE a.meeting_id = m.id), '')
		FROM team_meetings m WHERE m.id = $1`, webID).Scan(&status, &rows); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || rows != "present:code" {
		t.Fatalf("WEBLAB's meeting after the job: %s, rows %q", status, rows)
	}
}

// meetingStatus is a meeting's status as stored, whoever may read it.
func (e *workspaceEnv) meetingStatus(route string) string {
	e.t.Helper()
	var status string
	if err := e.pool.QueryRow(context.Background(), `SELECT status FROM team_meetings WHERE id = $1`, route[strings.LastIndex(route, "/")+1:]).Scan(&status); err != nil {
		e.t.Fatal(err)
	}
	return status
}

// The close freezes nothing on a Keycloak read it cannot be sure of: a
// Team's Group whose ancestors by id and by path disagree (a tree changing
// under the read) is no deleted Team, and a scope Group read so is no
// deleted Sub-team. The job leaves such a meeting open and a manager's
// close is 503; once Keycloak reads right again, the next run closes it as
// any other. A Sub-team truly deleted still closes, expecting nobody of it.
func TestWorkspaceCloseWaitsForKeycloak(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	web, cv, nlp := "/UYELER/ARGE/WEBLAB", airlab+"/CV", airlab+"/NLP"
	webMeeting := e.meeting("webLeader", web, ninetyTen)
	cvMeeting := e.meeting("leader", airlab, `{"title":"CV","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[cv]+`"]}`)
	nlpMeeting := e.meeting("leader", airlab, `{"title":"NLP","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[nlp]+`"]}`)
	wantStatus(t, "open WEBLAB", e.send("webLeader", fiber.MethodPost, webMeeting+"/open", ""), fiber.StatusOK, "")
	for _, route := range []string{cvMeeting, nlpMeeting} {
		wantStatus(t, "open", e.send("leader", fiber.MethodPost, route+"/open", ""), fiber.StatusOK, "")
	}
	wantStatus(t, "outsider checks in", e.checkIn("outsider", e.codeAs("webLeader", webMeeting)), fiber.StatusOK, "")
	wantStatus(t, "cvMember checks in", e.checkIn("cvMember", e.code(cvMeeting)), fiber.StatusOK, "")
	wantStatus(t, "nlpMember checks in", e.checkIn("nlpMember", e.code(nlpMeeting)), fiber.StatusOK, "")

	// WEBLAB's and CV's chains break: the Group above each, by id, is one
	// Keycloak does not answer. NLP is deleted.
	ctx := context.Background()
	e.dir.SetGroupParent(e.ids[web], uuid.NewString())
	e.dir.SetGroupParent(e.ids[cv], uuid.NewString())
	if err := e.dir.DeleteGroup(ctx, e.ids[nlp]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "a manager closes the CV meeting", e.send("leader", fiber.MethodPost, cvMeeting+"/close", ""), fiber.StatusServiceUnavailable, "directory_unavailable")

	e.now = time.Date(2026, 12, 1, 12, 11, 0, 0, time.UTC)
	e.svc.RunOnce(ctx)
	if st := e.meetingStatus(webMeeting); st != "open" {
		t.Fatalf("WEBLAB's meeting, its chain unsure, is %s", st)
	}
	if st := e.meetingStatus(cvMeeting); st != "open" {
		t.Fatalf("the CV meeting, its scope unsure, is %s", st)
	}
	var nlpRows string
	if err := e.pool.QueryRow(ctx, `SELECT string_agg(status || ':' || source, ',') FROM team_meeting_attendance WHERE meeting_id = $1`,
		nlpMeeting[strings.LastIndex(nlpMeeting, "/")+1:]).Scan(&nlpRows); err != nil {
		t.Fatal(err)
	}
	if st := e.meetingStatus(nlpMeeting); st != "closed" || nlpRows != "present:code" {
		t.Fatalf("the NLP meeting, its Sub-team deleted: %s, rows %q", st, nlpRows)
	}

	// Keycloak reads right again: the next run closes both as any other.
	e.dir.SetGroupParent(e.ids[web], e.ids["/UYELER/ARGE"])
	e.dir.SetGroupParent(e.ids[cv], e.ids[airlab])
	e.delegation.ForgetAll()
	e.svc.RunOnce(ctx)
	if st := e.statuses(cvMeeting); e.meetingStatus(cvMeeting) != "closed" || len(st) != 2 || st["cvMember"] != "present" || st["cvLeader"] != "absent" {
		t.Fatalf("the CV meeting after the next run: %v", st)
	}
	got := e.send("webLeader", fiber.MethodGet, webMeeting+"/attendance", "")
	rows := map[string]string{}
	for _, r := range decode[attendanceAnswer](t, got).Rows {
		rows[r.FirstName] = r.Status
	}
	if e.meetingStatus(webMeeting) != "closed" || len(rows) != 2 || rows["outsider"] != "present" || rows["webLeader"] != "absent" {
		t.Fatalf("WEBLAB's meeting after the next run: %s", got.body)
	}
}

// The counts' notices are those of the people on the list: a notice sent
// before the scope narrowed, by someone it no longer holds, is not
// counted. A manager's list of nobody is [], never null.
func TestWorkspaceNoticesCountTheScope(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	meeting := e.meeting("leader", airlab, ninetyTen)
	for _, who := range []string{"nlpMember", "cvMember"} {
		wantStatus(t, who+"'s notice", e.send(who, fiber.MethodPut, meeting+"/absence-notice", `{"note":"Sınav"}`), fiber.StatusOK, "")
	}
	notices := func(as string) int {
		t.Helper()
		got := e.send(as, fiber.MethodGet, meeting+"/attendance", "")
		wantStatus(t, as+" reads the list", got, fiber.StatusOK, "")
		return decode[attendanceAnswer](t, got).Counts["notices"]
	}
	if n := notices("leader"); n != 2 {
		t.Fatalf("whole Team: %d notices, want 2", n)
	}
	wantStatus(t, "narrow to CV", e.send("leader", fiber.MethodPatch, meeting, `{"scope":["`+e.ids[airlab+"/CV"]+`"]}`), fiber.StatusOK, "")
	for _, as := range []string{"leader", "cvMember", "dk"} {
		if n := notices(as); n != 1 {
			t.Errorf("CV only, %s reads %d notices, want 1", as, n)
		}
	}
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	got := e.send("leader", fiber.MethodGet, meeting+"/attendance", "")
	if a := decode[attendanceAnswer](t, got); a.Counts["notices"] != 1 || a.Counts["excused"] != 1 || a.Counts["absent"] != 1 {
		t.Fatalf("after the close %s", got.body)
	}

	got = e.send("cvMember", fiber.MethodGet, meeting+"/attendance", "")
	wantStatus(t, "cvMember reads the list", got, fiber.StatusOK, "")
	if !strings.Contains(string(got.body), `"rows":null`) {
		t.Errorf("a member's list %s, want rows null", got.body)
	}

	// Nobody in the scope: a manager reads [] rows.
	empty := e.meeting("leader", airlab, `{"title":"Boş","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[airlab+"/CV"]+`"],"leadersIncluded":false}`)
	if err := e.dir.RemoveMember(context.Background(), e.ids[airlab+"/CV"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	for _, as := range []string{"leader", "dk"} {
		got := e.send(as, fiber.MethodGet, empty+"/attendance", "")
		wantStatus(t, as+" reads the empty list", got, fiber.StatusOK, "")
		if !strings.Contains(string(got.body), `"rows":[]`) {
			t.Errorf("%s's empty list %s, want rows []", as, got.body)
		}
	}
}

// A real code of an older slot is code_expired and no wrong code: a member
// sending it again and again is never stopped, and keeps no wrong code.
// A wrong code still counts.
func TestWorkspaceExpiredCodeIsNoWrongCode(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	meeting := e.meeting("leader", airlab, ninetyTen)
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	old := e.code(meeting)
	e.now = e.now.Add(3 * time.Minute)
	for i := 0; i < workspace.MaxFailures+2; i++ {
		wantStatus(t, "the old code", e.checkIn("member", old), fiber.StatusUnprocessableEntity, workspace.CodeCodeExpired)
	}
	if n := e.failures("member"); n != 0 {
		t.Fatalf("%d wrong codes kept for old codes, want 0", n)
	}
	wantStatus(t, "a wrong code", e.checkIn("member", "12ab56"), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	if n := e.failures("member"); n != 1 {
		t.Fatalf("%d wrong codes kept, want 1", n)
	}
	wantStatus(t, "the code now", e.checkIn("member", e.code(meeting)), fiber.StatusOK, "")
}

// "İşlerim"'s rates: each Team's Seasons by start, oldest first
// (not by id), the Season of today marked current.
func TestWorkspaceRatesMarkTheCurrentSeason(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	// The Season before, its id sorting after the current one's.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO seasons (id, name, start_date, end_date, active)
		VALUES ('00000000-0000-0000-0000-0000000000ff', '2025-2026', '2025-09-01', '2026-06-30', false)`); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"title":"Mart","startsAt":"2026-03-03T15:00:00Z","durationMinutes":60}`,
		ninetyTen,
	} {
		meeting := e.meeting("leader", airlab, body)
		wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
		wantStatus(t, "check in", e.checkIn("member", e.code(meeting)), fiber.StatusOK, "")
		wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	}
	type rate struct {
		SeasonID string `json:"seasonId"`
		Current  bool   `json:"current"`
		Present  int    `json:"present"`
		Late     int    `json:"late"`
	}
	got := e.send("member", fiber.MethodGet, "/v1/users/me/work", "")
	wantStatus(t, "work", got, fiber.StatusOK, "")
	rates := decode[struct {
		Rates []rate `json:"attendanceRates"`
	}](t, got).Rates
	if len(rates) != 2 || rates[0].SeasonID != "00000000-0000-0000-0000-0000000000ff" || rates[0].Current ||
		rates[1].SeasonID != "00000000-0000-0000-0000-00000000005e" || !rates[1].Current {
		t.Fatalf("rates %s", got.body)
	}
}

// A Group that Keycloak still has but whose own path is no Team's any more
// is certainly no Team of the workspace: a top Team moved out of the
// members' tree closes its meeting with the rows it has (the job), and a
// scope Sub-team renamed a Leader group's name is left out of a manager's
// close (200). A meeting whose scope Keycloak never answers for certain
// closes a day past its end with its rows (the safety net).
func TestWorkspaceCloseWhenTheGroupIsNoTeam(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	ctx := context.Background()
	web, cv, nlp := "/UYELER/ARGE/WEBLAB", airlab+"/CV", airlab+"/NLP"
	webMeeting := e.meeting("webLeader", web, ninetyTen)
	cvMeeting := e.meeting("leader", airlab, `{"title":"CV","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[cv]+`"]}`)
	nlpMeeting := e.meeting("leader", airlab, `{"title":"NLP","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"scope":["`+e.ids[nlp]+`"]}`)
	wantStatus(t, "open WEBLAB", e.send("webLeader", fiber.MethodPost, webMeeting+"/open", ""), fiber.StatusOK, "")
	for _, route := range []string{cvMeeting, nlpMeeting} {
		wantStatus(t, "open", e.send("leader", fiber.MethodPost, route+"/open", ""), fiber.StatusOK, "")
	}
	wantStatus(t, "outsider checks in", e.checkIn("outsider", e.codeAs("webLeader", webMeeting)), fiber.StatusOK, "")
	wantStatus(t, "cvMember checks in", e.checkIn("cvMember", e.code(cvMeeting)), fiber.StatusOK, "")
	wantStatus(t, "nlpMember checks in", e.checkIn("nlpMember", e.code(nlpMeeting)), fiber.StatusOK, "")
	rowsOf := func(route string) (string, string) {
		t.Helper()
		var status, rows string
		if err := e.pool.QueryRow(ctx, `SELECT m.status, COALESCE((SELECT string_agg(a.status || ':' || a.source, ',' ORDER BY a.status) FROM team_meeting_attendance a WHERE a.meeting_id = m.id), '')
			FROM team_meetings m WHERE m.id = $1`, route[strings.LastIndex(route, "/")+1:]).Scan(&status, &rows); err != nil {
			t.Fatal(err)
		}
		return status, rows
	}

	// NLP takes a Leader group's name: its Group is no Team, so the
	// manager's close leaves it out and expects nobody else.
	if _, err := e.dir.UpdateGroup(ctx, identity.Group{ID: e.ids[nlp], Name: "KOORDINATORLER"}); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "close the NLP meeting", e.send("leader", fiber.MethodPost, nlpMeeting+"/close", ""), fiber.StatusOK, "")
	if status, rows := rowsOf(nlpMeeting); status != "closed" || rows != "present:code" {
		t.Fatalf("the NLP meeting after its Sub-team's rename: %s, rows %q", status, rows)
	}

	// WEBLAB moves out of the members' tree; CV's chain breaks (still a
	// Team by its path).
	archive := identity.Group{ID: uuid.NewString(), Name: "ARSIV", Path: "/ARSIV"}
	e.dir.PutGroup(archive)
	if _, err := e.dir.MoveGroup(ctx, e.ids[web], archive.ID); err != nil {
		t.Fatal(err)
	}
	e.dir.SetGroupParent(e.ids[cv], uuid.NewString())
	e.delegation.ForgetAll()
	e.now = time.Date(2026, 12, 1, 12, 11, 0, 0, time.UTC)
	e.svc.RunOnce(ctx)
	if status, rows := rowsOf(webMeeting); status != "closed" || rows != "present:code" {
		t.Fatalf("WEBLAB's meeting out of the members' tree: %s, rows %q", status, rows)
	}
	if status, _ := rowsOf(cvMeeting); status != "open" {
		t.Fatalf("the CV meeting, its scope unsure, two hours on: %s", status)
	}
	// A day past its end, the safety net closes it with its rows.
	e.now = time.Date(2026, 12, 2, 10, 11, 0, 0, time.UTC)
	e.svc.RunOnce(ctx)
	if status, rows := rowsOf(cvMeeting); status != "closed" || rows != "present:code" {
		t.Fatalf("the CV meeting a day past its end: %s, rows %q", status, rows)
	}
}
