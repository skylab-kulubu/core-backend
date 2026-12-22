package httpx_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type codeAnswer struct {
	Code        string `json:"code"`
	SecondsLeft int    `json:"secondsLeft"`
}

type attendanceAnswer struct {
	Status string         `json:"status"`
	Counts map[string]int `json:"counts"`
	Rows   []struct {
		UserID    *string `json:"userId"`
		FirstName string  `json:"firstName"`
		Status    string  `json:"status"`
		Source    string  `json:"source"`
		Notice    *struct {
			Note string `json:"note"`
		} `json:"notice"`
	} `json:"rows"`
	Mine *struct {
		Status string `json:"status"`
	} `json:"mine"`
}

func (e *workspaceEnv) checkIn(as, code string) rawResponse {
	return e.send(as, fiber.MethodPost, "/v1/workspaces/check-in", `{"code":"`+code+`"}`)
}

func (e *workspaceEnv) code(meeting string) string {
	e.t.Helper()
	got := e.send("leader", fiber.MethodGet, meeting+"/code", "")
	wantStatus(e.t, "code", got, fiber.StatusOK, "")
	return decode[codeAnswer](e.t, got).Code
}

func (e *workspaceEnv) statuses(meeting string) map[string]string {
	e.t.Helper()
	got := e.send("leader", fiber.MethodGet, meeting+"/attendance", "")
	wantStatus(e.t, "attendance", got, fiber.StatusOK, "")
	out := map[string]string{}
	for _, r := range decode[attendanceAnswer](e.t, got).Rows {
		out[r.FirstName] = r.Status
	}
	return out
}

func otherCode(code string) string {
	n, _ := strconv.Atoi(code)
	return strconv.Itoa(100000 + (n+1)%900000)
}

// A meeting's attendance end to end (ADR 0096): the Team's late
// setting, absence notices, the Leader opens and reads the turning code,
// members check in (Present, Late past the setting), wrong, old and
// closed codes, the per-person budget, the live list (members see only
// counts and their own), a manager's marks with their history, the close
// (Absent, Excused for a notice), the rate in "İşlerim", and the job
// closing an attendance left open.
func TestWorkspaceAttendance(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	settings := "/v1/groups/" + e.ids[airlab] + "/settings"
	wantStatus(t, "dk sets", e.send("dk", fiber.MethodPut, settings, `{"meetingLateMinutes":5}`), fiber.StatusForbidden, "")
	wantStatus(t, "out of range", e.send("leader", fiber.MethodPut, settings, `{"meetingLateMinutes":241}`), fiber.StatusBadRequest, "")
	wantStatus(t, "leader sets", e.send("leader", fiber.MethodPut, settings, `{"meetingLateMinutes":5}`), fiber.StatusOK, "")

	create := func(as, body string) string {
		t.Helper()
		got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/meetings", body)
		wantStatus(t, "create", got, fiber.StatusCreated, "")
		m := decode[meetingAnswer](t, got)
		return e.ws(airlab) + "/meetings/" + m.ID
	}
	// 09:10 UTC, ten minutes from now.
	meeting := create("leader", `{"title":"Haftalık","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60}`)
	later := create("leader", `{"title":"Öğleden sonra","startsAt":"2026-12-01T12:00:00Z","durationMinutes":60}`)
	wantStatus(t, "too early", e.send("leader", fiber.MethodPost, later+"/open", ""), fiber.StatusConflict, workspace.CodeAttendanceNotYet)

	wantStatus(t, "nlp notice", e.send("nlpMember", fiber.MethodPut, meeting+"/absence-notice", `{"note":"Sınav haftası"}`), fiber.StatusOK, "")
	wantStatus(t, "outsider notice", e.send("outsider", fiber.MethodPut, meeting+"/absence-notice", `{"note":"x"}`), fiber.StatusForbidden, "")
	wantStatus(t, "long note", e.send("member", fiber.MethodPut, meeting+"/absence-notice", `{"note":"`+longNote+`"}`), fiber.StatusBadRequest, "workspace_invalid")

	for _, as := range []string{"member", "dk", "cvLeader"} {
		wantStatus(t, as+" opens", e.send(as, fiber.MethodPost, meeting+"/open", ""), fiber.StatusForbidden, "")
	}
	wantStatus(t, "code before open", e.send("leader", fiber.MethodGet, meeting+"/code", ""), fiber.StatusConflict, workspace.CodeMeetingNotOpen)
	opened := e.send("leader", fiber.MethodPost, meeting+"/open", "")
	wantStatus(t, "open", opened, fiber.StatusOK, "")
	if m := decode[meetingAnswer](t, opened); m.Status != "open" || m.Late != 5 {
		t.Fatalf("opened %s", opened.body)
	}
	wantStatus(t, "open again", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusConflict, workspace.CodeMeetingNotScheduled)
	for _, as := range []string{"dk", "member"} {
		wantStatus(t, as+" reads the code", e.send(as, fiber.MethodGet, meeting+"/code", ""), fiber.StatusForbidden, "")
	}
	code := e.code(meeting)
	if len(code) != 6 {
		t.Fatalf("code %q", code)
	}

	wantStatus(t, "wrong code", e.checkIn("member", otherCode(code)), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	wantStatus(t, "not a code", e.checkIn("member", "12ab56"), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	got := e.checkIn("member", code)
	wantStatus(t, "member checks in", got, fiber.StatusOK, "")
	type checkIn struct {
		Status  string `json:"status"`
		Already bool   `json:"already"`
		Meeting struct {
			Title string `json:"title"`
		} `json:"meeting"`
	}
	if c := decode[checkIn](t, got); c.Status != "present" || c.Already || c.Meeting.Title != "Haftalık" {
		t.Fatalf("check-in %s", got.body)
	}
	if c := decode[checkIn](t, e.checkIn("member", code)); c.Status != "present" || !c.Already {
		t.Fatalf("again: %+v", c)
	}
	// Outside the pilot's Teams the code names nothing.
	wantStatus(t, "outsider", e.checkIn("outsider", code), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	wantStatus(t, "service", e.checkIn("service", code), fiber.StatusForbidden, "")

	// Five minutes on, the first code is old; a code older than ten
	// minutes is simply wrong.
	e.now = e.now.Add(5 * time.Minute)
	wantStatus(t, "an old code", e.checkIn("cvMember", code), fiber.StatusUnprocessableEntity, workspace.CodeCodeExpired)
	// Twenty minutes in: past the start and the five late minutes.
	e.now = e.now.Add(15 * time.Minute)
	wantStatus(t, "a code twenty minutes old", e.checkIn("cvMember", code), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	now := e.code(meeting)
	if c := decode[checkIn](t, e.checkIn("cvLeader", now)); c.Status != "late" {
		t.Fatalf("cvLeader %+v", c)
	}
	// The code of the slot before stands too.
	e.now = e.now.Add(30 * time.Second)
	if got := e.checkIn("cvMember", now); got.status != fiber.StatusOK {
		t.Fatalf("the previous slot's code: %d %s", got.status, got.body)
	}

	// A CV meeting's code is not an NLP member's.
	cv := e.ids[airlab+"/CV"]
	cvMeeting := create("cvLeader", `{"title":"CV","startsAt":"2026-12-01T09:30:00Z","durationMinutes":30,"scope":["`+cv+`"]}`)
	wantStatus(t, "cv open", e.send("cvLeader", fiber.MethodPost, cvMeeting+"/open", ""), fiber.StatusOK, "")
	cvCode := decode[codeAnswer](t, e.send("cvLeader", fiber.MethodGet, cvMeeting+"/code", "")).Code
	if cvCode != e.code(meeting) {
		wantStatus(t, "nlp at the CV meeting", e.checkIn("nlpMember", cvCode), fiber.StatusForbidden, workspace.CodeNotInScope)
	}

	// Five wrong codes in ten minutes, then 429.
	for i := 0; i < workspace.MaxFailures; i++ {
		wantStatus(t, "wrong", e.checkIn("webLeader", "000000"), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)
	}
	limited := e.checkIn("webLeader", "000000")
	wantStatus(t, "sixth", limited, fiber.StatusTooManyRequests, workspace.CodeRateLimited)
	e.now = e.now.Add(workspace.FailureWindow + time.Second)
	wantStatus(t, "ten minutes on", e.checkIn("webLeader", "000000"), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid)

	// The live list: the Leader sees everyone, a member only the counts
	// and their own row.
	list := e.send("leader", fiber.MethodGet, meeting+"/attendance", "")
	wantStatus(t, "list", list, fiber.StatusOK, "")
	a := decode[attendanceAnswer](t, list)
	if a.Counts["present"] != 1 || a.Counts["late"] != 2 || a.Counts["pending"] != 3 || a.Counts["notices"] != 1 || len(a.Rows) != 6 {
		t.Fatalf("leader's list %s", list.body)
	}
	for _, r := range a.Rows {
		if r.FirstName == "nlpMember" && (r.Status != "pending" || r.Notice == nil || r.Notice.Note != "Sınav haftası") {
			t.Errorf("nlpMember's line %+v", r)
		}
	}
	mine := decode[attendanceAnswer](t, e.send("member", fiber.MethodGet, meeting+"/attendance", ""))
	if mine.Rows != nil || mine.Mine == nil || mine.Mine.Status != "present" || mine.Counts["present"] != 1 {
		t.Fatalf("member's list %+v", mine)
	}
	if dk := decode[attendanceAnswer](t, e.send("dk", fiber.MethodGet, meeting+"/attendance", "")); len(dk.Rows) != 6 {
		t.Fatalf("dk reads %d rows", len(dk.Rows))
	}

	// Marks: managers only, someone expected, a known status.
	mark := func(as, who, status string) rawResponse {
		return e.send(as, fiber.MethodPut, meeting+"/attendance/"+e.people[who].String(), `{"status":"`+status+`"}`)
	}
	wantStatus(t, "dk marks", mark("dk", "cvMember", "excused"), fiber.StatusForbidden, "")
	wantStatus(t, "member marks", mark("member", "cvMember", "excused"), fiber.StatusForbidden, "")
	wantStatus(t, "unknown status", mark("leader", "cvMember", "raporlu"), fiber.StatusBadRequest, "workspace_invalid")
	wantStatus(t, "someone not expected", mark("leader", "outsider", "present"), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	wantStatus(t, "leader marks", mark("leader", "cvMember", "excused"), fiber.StatusOK, "")

	last := e.code(meeting)
	wantStatus(t, "member closes", e.send("member", fiber.MethodPost, meeting+"/close", ""), fiber.StatusForbidden, "")
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	wantStatus(t, "close again", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusConflict, workspace.CodeMeetingNotOpen)
	want := map[string]string{
		"member": "present", "cvLeader": "late", "cvMember": "excused", "nlpMember": "excused", "leader": "absent", "dk": "absent",
	}
	statuses := e.statuses(meeting)
	for who, st := range want {
		if statuses[who] != st {
			t.Errorf("%s after the close: %q, want %q (%v)", who, statuses[who], st, statuses)
		}
	}
	if len(statuses) != len(want) {
		t.Errorf("rows after the close %v", statuses)
	}
	wantStatus(t, "a closed meeting's code", e.checkIn("dk", last), fiber.StatusConflict, workspace.CodeMeetingClosed)
	wantStatus(t, "notice after the close", e.send("nlpMember", fiber.MethodDelete, meeting+"/absence-notice", ""), fiber.StatusConflict, workspace.CodeMeetingNotEditable)
	e.now = e.now.Add(time.Minute)
	wantStatus(t, "a mark after the close", mark("leader", "dk", "present"), fiber.StatusOK, "")
	wantStatus(t, "joined later", mark("leader", "outsider", "present"), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	changes := e.send("leader", fiber.MethodGet, meeting+"/attendance/changes", "")
	wantStatus(t, "changes", changes, fiber.StatusOK, "")
	type change struct {
		UserID    string  `json:"userId"`
		OldStatus *string `json:"oldStatus"`
		NewStatus string  `json:"newStatus"`
		ChangedBy string  `json:"changedBy"`
		Basis     string  `json:"basis"`
	}
	ch := decode[[]change](t, changes)
	if len(ch) != 2 || ch[0].OldStatus == nil || *ch[0].OldStatus != "late" || ch[0].NewStatus != "excused" ||
		ch[0].UserID != e.people["cvMember"].String() || ch[1].OldStatus == nil || *ch[1].OldStatus != "absent" ||
		ch[1].ChangedBy != e.people["leader"].String() || ch[1].Basis != "leader" {
		t.Fatalf("changes %s", changes.body)
	}
	wantStatus(t, "member reads changes", e.send("member", fiber.MethodGet, meeting+"/attendance/changes", ""), fiber.StatusForbidden, "")

	// The rate: (Present + Late) / (Present + Late + Absent), Excused left out.
	type work struct {
		Rates []struct {
			Present, Late, Excused, Absent int
			Rate                           *float64 `json:"rate"`
		} `json:"attendanceRates"`
	}
	for as, rate := range map[string]float64{"member": 1, "leader": 0} {
		w := decode[work](t, e.send(as, fiber.MethodGet, "/v1/users/me/work", ""))
		if len(w.Rates) != 1 || w.Rates[0].Rate == nil || *w.Rates[0].Rate != rate {
			t.Errorf("%s rates %+v", as, w.Rates)
		}
	}
	if w := decode[work](t, e.send("nlpMember", fiber.MethodGet, "/v1/users/me/work", "")); len(w.Rates) != 1 || w.Rates[0].Rate != nil || w.Rates[0].Excused != 1 {
		t.Errorf("nlpMember rates %+v", w.Rates)
	}

	// The job closes the CV meeting two hours past its end: cvLeader and
	// cvMember never checked in there.
	e.now = time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC)
	e.svc.RunOnce(context.Background())
	cvStatuses := map[string]string{}
	got = e.send("cvLeader", fiber.MethodGet, cvMeeting+"/attendance", "")
	for _, r := range decode[attendanceAnswer](t, got).Rows {
		cvStatuses[r.FirstName] = r.Status
	}
	if decode[attendanceAnswer](t, got).Status != "closed" || cvStatuses["cvLeader"] != "absent" || cvStatuses["cvMember"] != "absent" || len(cvStatuses) != 2 {
		t.Fatalf("the job's close %s", got.body)
	}
}

const longNote = "0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789" +
	"0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789x"
