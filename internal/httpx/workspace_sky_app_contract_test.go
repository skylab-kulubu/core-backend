package httpx_test

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The sky-app contract (docs/sky-app-team-workspace.md): the fields each
// answer the app reads must keep their names and JSON types, and the
// refusals their statuses and codes. A field core adds passes; a field
// renamed, removed or retyped fails here, and is a change for Mobile Lab.

// contractFields names an object's fields with their JSON kind: string,
// uuid, time (RFC 3339), int, number, bool, object, array; a trailing "?"
// also takes null.
type contractFields map[string]string

func joinFields(sets ...contractFields) contractFields {
	out := contractFields{}
	for _, set := range sets {
		for name, kind := range set {
			out[name] = kind
		}
	}
	return out
}

var (
	contractTeamRef  = contractFields{"id": "uuid", "code": "string", "path": "string", "displayName": "object"}
	contractWorkTeam = joinFields(contractTeamRef, contractFields{"role": "string"})
	contractMeeting  = contractFields{
		"id": "uuid", "teamId": "uuid", "seriesId": "uuid?", "seasonId": "uuid?", "title": "string",
		"startsAt": "time", "endsAt": "time", "durationMinutes": "int", "location": "string", "onlineUrl": "string",
		"agenda": "string", "status": "string", "lateAfterMinutes": "int", "leadersIncluded": "bool", "detached": "bool",
		"scope": "array", "createdBy": "uuid?", "createdAt": "time", "updatedAt": "time", "can": "object", "mine": "object?",
	}
	contractMeetingCan = contractFields{"manage": "bool", "self": "bool"}
	contractMine       = contractFields{"status": "string", "notice": "object?", "awaitingCode": "bool"}
	contractRate       = contractFields{
		"teamId": "uuid", "seasonId": "uuid?", "present": "int", "late": "int", "excused": "int", "absent": "int",
		"rate": "number?", "current": "bool",
	}
	contractAssignment = contractFields{
		"id": "uuid", "taskId": "uuid", "userId": "uuid?", "status": "string", "state": "string", "dueAt": "time",
		"extendedDueAt": "time?", "closeAt": "time?", "outOfScope": "bool", "submittedAt": "time?", "late": "bool",
		"versions": "int", "score": "int?", "reviewedBy": "uuid?", "reviewedAt": "time?", "createdAt": "time", "updatedAt": "time",
	}
	contractOwnAssignment = joinFields(contractAssignment, contractFields{"canSubmit": "bool"})
	contractWorkTask      = contractFields{
		"id": "uuid", "title": "string", "dueAt": "time", "closeAt": "time?", "submissionType": "string",
		"maxScore": "int?", "team": "object", "assignment": "object",
	}
	contractWorkPoll   = contractFields{"id": "uuid", "title": "string", "kind": "string", "closesAt": "time", "voted": "bool", "team": "object"}
	contractWorkNotice = contractFields{
		"id": "uuid", "teamId": "uuid", "body": "string", "pinnedUntil": "time?", "pinned": "bool", "scope": "array", "author": "object?",
		"createdAt": "time", "updatedAt": "time", "can": "object", "team": "object",
	}
	contractPoll = contractFields{
		"id": "uuid", "title": "string", "description": "string", "kind": "string", "resultVisibility": "string", "closesAt": "time",
		"status": "string", "closedAt": "time?", "outcome": "string", "voters": "int", "resultsVisible": "bool", "options": "array", "can": "object",
	}
	contractPollCan    = contractFields{"vote": "bool", "addOption": "bool"}
	contractPollOption = contractFields{"id": "uuid", "title": "string", "description": "string", "link": "string", "proposedBy": "object", "mine": "int?", "result": "object?"}
	contractPollResult = contractFields{"support": "int", "neutral": "int", "against": "int", "score": "int"}
	contractCourse     = contractFields{
		"id": "uuid", "teamId": "uuid", "title": "string", "summary": "string", "scope": "array", "completed": "int", "modules": "array", "can": "object",
	}
	contractCourseCan = contractFields{"manage": "bool", "complete": "bool"}
	contractModule    = contractFields{
		"id": "uuid", "courseId": "uuid", "position": "int", "title": "string", "summary": "string", "startsOn": "string?", "completion": "string", "mine": "object?",
	}
	contractModuleDone = contractFields{"completedAt": "time", "source": "string"}
	contractTask       = contractFields{
		"id": "uuid", "teamId": "uuid", "seasonId": "uuid?", "title": "string", "description": "string", "dueAt": "time",
		"closeAt": "time?", "submissionType": "string", "maxScore": "int?", "leadersIncluded": "bool", "status": "string",
		"publishedAt": "time?", "moduleId": "uuid?", "scope": "array", "people": "array", "createdBy": "uuid?", "createdAt": "time",
		"updatedAt": "time", "can": "object", "counts": "object", "mine": "object?",
	}
	contractTaskCan = contractFields{"manage": "bool", "review": "bool", "self": "bool", "readAssignments": "bool"}
	contractCounts  = contractFields{
		"assigned": "int", "missing": "int", "submitted": "int", "late": "int", "returned": "int", "accepted": "int",
		"excused": "int", "outOfScope": "int", "total": "int",
	}
	contractDetail = joinFields(contractOwnAssignment, contractFields{
		"firstName": "string", "lastName": "string", "erased": "bool", "canReview": "bool", "submissions": "array", "can": "object",
	})
	contractDetailCan  = contractFields{"submit": "bool", "review": "bool", "comment": "bool"}
	contractSubmission = contractFields{
		"id": "uuid", "version": "int", "kind": "string", "files": "array", "links": "array", "text": "string",
		"late": "bool", "submittedAt": "time", "contentRemoved": "bool",
	}
	contractFile    = contractFields{"mediaId": "uuid", "name": "string", "type": "string", "size": "int", "scan": "string"}
	contractComment = contractFields{
		"id": "uuid", "authorId": "uuid?", "firstName": "string", "lastName": "string", "erased": "bool", "body": "string",
		"decision": "string?", "score": "int?", "createdAt": "time",
	}
	contractCheckIn        = contractFields{"meeting": "object", "status": "string", "markedAt": "time", "already": "bool"}
	contractCheckInMeeting = contractFields{"id": "uuid", "title": "string", "startsAt": "time", "endsAt": "time", "team": "object"}
	contractNotice         = contractFields{"note": "string", "at": "time"}
	contractUpload         = contractFields{"id": "uuid", "name": "string", "type": "string", "size": "int", "purpose": "string", "status": "string"}
	contractReadLink       = contractFields{"url": "string", "expiresAt": "time"}
	contractCapabilities   = contractFields{"mode": "string", "teams": "array", "clubOverview": "bool"}
	contractProblem        = contractFields{"type": "string", "title": "string", "status": "int", "detail": "string", "instance": "string"}
)

func contractKind(v any, kind string) bool {
	if strings.HasSuffix(kind, "?") {
		if v == nil {
			return true
		}
		kind = strings.TrimSuffix(kind, "?")
	}
	switch kind {
	case "string":
		_, ok := v.(string)
		return ok
	case "uuid":
		s, ok := v.(string)
		_, err := uuid.Parse(s)
		return ok && len(s) == 36 && err == nil
	case "time":
		s, ok := v.(string)
		_, err := time.Parse(time.RFC3339Nano, s)
		return ok && err == nil
	case "int":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	case "number":
		_, ok := v.(float64)
		return ok
	case "bool":
		_, ok := v.(bool)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	}
	return false
}

// wantContractFields checks that v is an object with every field of want, each of
// its kind, and answers the object.
func wantContractFields(t *testing.T, where string, v any, want contractFields) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Errorf("%s: %v is no object", where, v)
		return map[string]any{}
	}
	for name, kind := range want {
		value, present := m[name]
		if !present {
			t.Errorf("%s: no field %q", where, name)
			continue
		}
		if !contractKind(value, kind) {
			t.Errorf("%s.%s: %#v, want %s", where, name, value, kind)
		}
	}
	return m
}

// contractItem is v's i-th element; the test stops without it.
func contractItem(t *testing.T, where string, v any, i int) any {
	t.Helper()
	list, ok := v.([]any)
	if !ok || len(list) <= i {
		t.Fatalf("%s: %v has no element %d", where, v, i)
	}
	return list[i]
}

type contractResponse struct {
	status int
	header http.Header
	body   []byte
}

func (r contractResponse) json(t *testing.T) any {
	t.Helper()
	var out any
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("%s: %v", r.body, err)
	}
	return out
}

// call sends a request as as ("" sends no token, "bad" a token core does
// not accept) and keeps the headers.
func (e *workspaceEnv) call(as, method, path, body string) contractResponse {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	switch as {
	case "":
	case "bad":
		req.Header.Set("Authorization", "Bearer not-a-token")
	default:
		req.Header.Set("Authorization", "Bearer "+e.token(as))
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return contractResponse{status: resp.StatusCode, header: resp.Header, body: raw}
}

// wantContractAnswer checks the status of an answer and its object's fields.
func wantContractAnswer(t *testing.T, where string, r contractResponse, status int, want contractFields) map[string]any {
	t.Helper()
	if r.status != status {
		t.Fatalf("%s: status %d (%s), want %d", where, r.status, r.body, status)
	}
	if cc := r.header.Get(fiber.HeaderCacheControl); r.header != nil && cc != "no-store" {
		t.Errorf("%s: Cache-Control %q, want no-store", where, cc)
	}
	return wantContractFields(t, where, r.json(t), want)
}

// statusCodes are the codes of the refusals the contract names no code for:
// the status's own, which says no more than the status.
var statusCodes = map[int]string{
	fiber.StatusBadRequest: "bad_request", fiber.StatusUnauthorized: "token_missing",
	fiber.StatusForbidden: "forbidden", fiber.StatusNotFound: "not_found",
}

// wantContractProblem checks an RFC 9457 problem: its status, code ("" for the
// status's own) and the extra members want names.
func wantContractProblem(t *testing.T, where string, r contractResponse, status int, code string, want contractFields) map[string]any {
	t.Helper()
	if r.status != status {
		t.Fatalf("%s: status %d (%s), want %d", where, r.status, r.body, status)
	}
	if ct := r.header.Get(fiber.HeaderContentType); r.header != nil && !strings.HasPrefix(ct, "application/problem+json") {
		t.Errorf("%s: Content-Type %q", where, ct)
	}
	if code == "" {
		code = statusCodes[status]
	}
	p := wantContractFields(t, where, r.json(t), joinFields(contractProblem, want))
	if got, _ := p["code"].(string); got != code {
		t.Errorf("%s: code %q (%s), want %q", where, got, r.body, code)
	}
	if got, _ := p["status"].(float64); int(got) != status {
		t.Errorf("%s: problem status %v, want %d", where, p["status"], status)
	}
	return p
}

// contractWorkspace is the capabilities' workspace field.
func contractWorkspace(t *testing.T, r contractResponse) any {
	t.Helper()
	caps, ok := r.json(t).(map[string]any)
	if !ok {
		t.Fatalf("capabilities %s", r.body)
	}
	return caps["workspace"]
}

func asContract(r rawResponse) contractResponse {
	return contractResponse{status: r.status, body: r.body}
}

// The member's whole path in sky-app: the capabilities, İşlerim, the
// absence notice, the check-in and its refusals, a file task from the
// list to the upload, the submission, the conversation and the read link,
// and the rate once the meeting is closed.
func TestSkyAppContract(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")

	// The capabilities: the feature is shown for a Team of the pilot.
	got := e.call("member", fiber.MethodGet, "/v1/users/me/capabilities", "")
	if got.status != fiber.StatusOK {
		t.Fatalf("capabilities %d %s", got.status, got.body)
	}
	caps := wantContractFields(t, "capabilities.workspace", contractWorkspace(t, got), contractCapabilities)
	if caps["mode"] != "pilot" || caps["clubOverview"] != false {
		t.Errorf("member's workspace %v", caps)
	}
	if team := wantContractFields(t, "capabilities.teams[0]", contractItem(t, "teams", caps["teams"], 0), contractWorkTeam); team["code"] != "AIRLAB" || team["role"] != workspace.RoleMember {
		t.Errorf("member's team %v", team)
	}
	got = e.call("outsider", fiber.MethodGet, "/v1/users/me/capabilities", "")
	if teams, ok := wantContractFields(t, "outsider's capabilities", contractWorkspace(t, got), contractCapabilities)["teams"].([]any); !ok || len(teams) != 0 {
		t.Errorf("outsider's teams %v", teams)
	}

	meeting := e.meeting("leader", airlab, ninetyTen)
	task := e.published(`{"title":"Hafta 3 ödevi","description":"CNN eğitimi","dueAt":"2026-12-08T20:59:00Z","closeAt":"2026-12-10T20:59:00Z","submissionType":"file","maxScore":10}`)
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	poll := e.pollOf("leader", map[string]any{"options": pollOptions("Drone")})

	e.notice("leader", `{"body":"Bu hafta toplantı Zoom'da"}`)

	// İşlerim.
	work := wantContractAnswer(t, "work", e.call("member", fiber.MethodGet, "/v1/users/me/work", ""), fiber.StatusOK,
		contractFields{"teams": "array", "meetings": "array", "attendanceRates": "array", "tasks": "array", "polls": "array", "notices": "array"})
	wantContractFields(t, "work.teams[0]", contractItem(t, "teams", work["teams"], 0), contractWorkTeam)
	m := wantContractFields(t, "work.meetings[0]", contractItem(t, "meetings", work["meetings"], 0), joinFields(contractMeeting, contractFields{"team": "object"}))
	wantContractFields(t, "work.meetings[0].can", m["can"], contractMeetingCan)
	wantContractFields(t, "work.meetings[0].team", m["team"], contractTeamRef)
	if mine := wantContractFields(t, "work.meetings[0].mine", m["mine"], contractMine); mine["status"] != "pending" || mine["awaitingCode"] != true {
		t.Errorf("member's own attendance %v", mine)
	}
	w := wantContractFields(t, "work.tasks[0]", contractItem(t, "tasks", work["tasks"], 0), contractWorkTask)
	wantContractFields(t, "work.tasks[0].team", w["team"], contractTeamRef)
	a := wantContractFields(t, "work.tasks[0].assignment", w["assignment"], contractOwnAssignment)
	if _, refused := a["submitRefusal"]; a["canSubmit"] != true || refused || a["state"] != "assigned" {
		t.Errorf("member's open assignment %v", a)
	}
	wp := wantContractFields(t, "work.polls[0]", contractItem(t, "polls", work["polls"], 0), contractWorkPoll)
	wantContractFields(t, "work.polls[0].team", wp["team"], contractTeamRef)
	n := wantContractFields(t, "work.notices[0]", contractItem(t, "notices", work["notices"], 0), contractWorkNotice)
	wantContractFields(t, "work.notices[0].team", n["team"], contractTeamRef)
	wantContractFields(t, "work.notices[0].author", n["author"], contractFields{"userId": "uuid", "firstName": "string", "lastName": "string"})

	// A poll: read, voted in, closed.
	pollAt := func(where string, r contractResponse) (map[string]any, map[string]any) {
		p := wantContractAnswer(t, where, r, fiber.StatusOK, contractPoll)
		wantContractFields(t, where+".can", p["can"], contractPollCan)
		return p, wantContractFields(t, where+".options[0]", contractItem(t, "options", p["options"], 0), contractPollOption)
	}
	_, option := pollAt("poll", e.call("member", fiber.MethodGet, poll, ""))
	optionID, _ := option["id"].(string)
	vote := func(value string) contractResponse {
		return e.call("member", fiber.MethodPut, poll+"/vote", `{"optionId":"`+optionID+`","value":`+value+`}`)
	}
	_, option = pollAt("vote", vote("1"))
	if result := wantContractFields(t, "vote.options[0].result", option["result"], contractPollResult); option["mine"] != 1.0 || result["support"] != 1.0 {
		t.Errorf("member's vote %v", option)
	}
	if _, option = pollAt("vote taken back", vote("null")); option["mine"] != nil {
		t.Errorf("member's vote taken back %v", option)
	}
	wantContractProblem(t, "a vote of 2", vote("2"), fiber.StatusBadRequest, workspace.CodeFieldInvalid, contractFields{"field": "string"})
	wantStatus(t, "close the poll", e.send("leader", fiber.MethodPost, poll+"/close", `{}`), fiber.StatusOK, "")
	wantContractProblem(t, "a vote after the close", vote("1"), fiber.StatusConflict, workspace.CodePollClosed, nil)

	wantContractProblem(t, "work without a token", e.call("", fiber.MethodGet, "/v1/users/me/work", ""), fiber.StatusUnauthorized, "", nil)
	wantContractProblem(t, "work with a bad token", e.call("bad", fiber.MethodGet, "/v1/users/me/work", ""), fiber.StatusUnauthorized, "token_invalid", nil)

	// The absence notice.
	notice := meeting + "/absence-notice"
	wantContractAnswer(t, "notice", e.call("nlpMember", fiber.MethodPut, notice, `{"note":"Sınav haftası"}`), fiber.StatusOK, contractNotice)
	wantContractProblem(t, "a long note", e.call("nlpMember", fiber.MethodPut, notice, `{"note":"`+longNote+`"}`), fiber.StatusBadRequest, "workspace_invalid", contractFields{"field": "string"})
	if got := e.call("nlpMember", fiber.MethodDelete, notice, ""); got.status != fiber.StatusNoContent {
		t.Errorf("notice taken back %d %s", got.status, got.body)
	}

	// The check-in.
	checkIn := func(as, body string) contractResponse {
		return e.call(as, fiber.MethodPost, "/v1/workspaces/check-in", body)
	}
	code := e.code(meeting)
	wantContractProblem(t, "a wrong code", checkIn("member", `{"code":"`+otherCode(code)+`"}`), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid, nil)
	wantContractProblem(t, "an unknown field", checkIn("member", `{"code":"`+code+`","person":"x"}`), fiber.StatusBadRequest, "invalid_body", nil)
	wantContractProblem(t, "an unknown via", checkIn("member", `{"code":"`+code+`","via":"nfc"}`), fiber.StatusBadRequest, "workspace_invalid", contractFields{"field": "string"})
	in := wantContractAnswer(t, "check-in", checkIn("member", `{"code":"`+code+`","via":"qr"}`), fiber.StatusOK, contractCheckIn)
	wantContractFields(t, "check-in.meeting.team", wantContractFields(t, "check-in.meeting", in["meeting"], contractCheckInMeeting)["team"], contractTeamRef)
	if in["status"] != "present" || in["already"] != false {
		t.Errorf("member's check-in %v", in)
	}
	if again := wantContractAnswer(t, "again", checkIn("member", `{"code":"`+code+`"}`), fiber.StatusOK, contractCheckIn); again["already"] != true {
		t.Errorf("checked in again %v", again)
	}
	wantContractProblem(t, "a service account", checkIn("service", `{"code":"`+code+`"}`), fiber.StatusForbidden, "", nil)
	wantContractProblem(t, "no token", checkIn("", `{"code":"`+code+`"}`), fiber.StatusUnauthorized, "", nil)
	wantContractProblem(t, "a bad token", checkIn("bad", `{"code":"`+code+`"}`), fiber.StatusUnauthorized, "token_invalid", nil)
	e.now = e.now.Add(5 * time.Minute)
	wantContractProblem(t, "an old code", checkIn("cvMember", `{"code":"`+code+`"}`), fiber.StatusUnprocessableEntity, workspace.CodeCodeExpired, nil)
	cv := e.ids[airlab+"/CV"]
	cvMeeting := e.meeting("cvLeader", airlab, `{"title":"CV","startsAt":"2026-12-01T09:15:00Z","durationMinutes":30,"scope":["`+cv+`"]}`)
	wantStatus(t, "cv open", e.send("cvLeader", fiber.MethodPost, cvMeeting+"/open", ""), fiber.StatusOK, "")
	if cvCode := e.codeAs("cvLeader", cvMeeting); cvCode != e.code(meeting) {
		wantContractProblem(t, "another scope's meeting", checkIn("nlpMember", `{"code":"`+cvCode+`"}`), fiber.StatusForbidden, workspace.CodeNotInScope, nil)
	}
	for i := 0; i < workspace.MaxFailures; i++ {
		wantContractProblem(t, "wrong", checkIn("webLeader", `{"code":"000000"}`), fiber.StatusUnprocessableEntity, workspace.CodeCodeInvalid, nil)
	}
	limited := checkIn("webLeader", `{"code":"000000"}`)
	p := wantContractProblem(t, "the limit", limited, fiber.StatusTooManyRequests, workspace.CodeRateLimited, contractFields{"retryAfterSeconds": "int"})
	if seconds, _ := p["retryAfterSeconds"].(float64); seconds <= 0 || limited.header.Get(fiber.HeaderRetryAfter) != strconv.Itoa(int(seconds)) {
		t.Errorf("the limit's retry: %v, Retry-After %q", p["retryAfterSeconds"], limited.header.Get(fiber.HeaderRetryAfter))
	}
	// An account being erased is not expected.
	erasing := e.meeting("leader", airlab, `{"title":"Ara","startsAt":"`+e.now.Add(10*time.Minute).Format(time.RFC3339)+`","durationMinutes":30}`)
	wantStatus(t, "open erasing", e.send("leader", fiber.MethodPost, erasing+"/open", ""), fiber.StatusOK, "")
	if _, err := user.NewPostgresStore(e.pool).RequestDeletion(context.Background(), e.people["dk"], nil); err != nil {
		t.Fatal(err)
	}
	wantContractProblem(t, "being erased", checkIn("dk", `{"code":"`+e.code(erasing)+`"}`), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded, nil)

	// The task: the list, the detail and the person's own assignment.
	list := e.call("member", fiber.MethodGet, e.ws(airlab)+"/tasks?status=published", "")
	if list.status != fiber.StatusOK {
		t.Fatalf("tasks %d %s", list.status, list.body)
	}
	listed := wantContractFields(t, "tasks[0]", contractItem(t, "tasks", list.json(t), 0), contractTask)
	wantContractFields(t, "tasks[0].can", listed["can"], contractTaskCan)
	wantContractFields(t, "tasks[0].counts", listed["counts"], contractCounts)
	wantContractFields(t, "tasks[0].mine", listed["mine"], contractOwnAssignment)
	wantContractAnswer(t, "task", e.call("member", fiber.MethodGet, task, ""), fiber.StatusOK, contractTask)
	own := e.assignmentOf(task, "member")
	detail := wantContractAnswer(t, "own assignment", e.call("member", fiber.MethodGet, own, ""), fiber.StatusOK, contractDetail)
	wantContractFields(t, "own assignment.can", detail["can"], contractDetailCan)

	// The upload, then the submission.
	wantContractProblem(t, "not a file the task takes", asContract(e.uploadFile("member", "notlar.txt", []byte("plain words, no PDF"))),
		fiber.StatusUnsupportedMediaType, "media_type_not_allowed", contractFields{"allowedTypes": "array"})
	up := e.upload("member")
	if up.status != fiber.StatusCreated {
		t.Fatalf("upload %d %s", up.status, up.body)
	}
	uploaded := wantContractFields(t, "upload", asContract(up).json(t), contractUpload)
	if uploaded["purpose"] != media.PurposeTeamSubmission || uploaded["status"] != "scanning" {
		t.Errorf("upload %s", up.body)
	}
	file := uploaded["id"].(string)
	submission := task + "/submission"
	wantContractProblem(t, "another kind's content", e.call("member", fiber.MethodPost, submission, `{"links":["https://github.com/x/y"]}`), fiber.StatusBadRequest, "workspace_invalid", contractFields{"field": "string"})
	wantContractProblem(t, "no such file", e.call("member", fiber.MethodPost, submission, `{"files":["`+uuid.NewString()+`"]}`),
		fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid, nil)
	sent := wantContractAnswer(t, "submission", e.call("member", fiber.MethodPost, submission, `{"files":["`+file+`"],"text":"Notebook ZIP içinde"}`), fiber.StatusCreated, contractDetail)
	version := wantContractFields(t, "submissions[0]", contractItem(t, "submissions", sent["submissions"], 0), contractSubmission)
	if f := wantContractFields(t, "submissions[0].files[0]", contractItem(t, "files", version["files"], 0), contractFile); f["scan"] != workspace.ScanPending || f["mediaId"] != file {
		t.Errorf("the sent file %v", f)
	}

	// The read link: refused while the scan runs, then given.
	link := own + "/files/" + file + "/link"
	scanning := e.call("member", fiber.MethodPost, link, "")
	p = wantContractProblem(t, "a link while scanning", scanning, fiber.StatusConflict, "media_scanning", contractFields{"retryAfterSeconds": "int"})
	if seconds, _ := p["retryAfterSeconds"].(float64); scanning.header.Get(fiber.HeaderRetryAfter) != strconv.Itoa(int(seconds)) {
		t.Errorf("scanning's Retry-After %q, retryAfterSeconds %v", scanning.header.Get(fiber.HeaderRetryAfter), p["retryAfterSeconds"])
	}
	e.scanClean()
	wantContractAnswer(t, "read link", e.call("member", fiber.MethodPost, link, ""), fiber.StatusCreated, contractReadLink)

	// The conversation.
	comments := own + "/comments"
	wantContractAnswer(t, "comment", e.call("member", fiber.MethodPost, comments, `{"body":"Eğriyi ekledim"}`), fiber.StatusCreated, contractComment)
	thread := e.call("member", fiber.MethodGet, comments, "")
	if thread.status != fiber.StatusOK {
		t.Fatalf("comments %d %s", thread.status, thread.body)
	}
	wantContractFields(t, "comments[0]", contractItem(t, "comments", thread.json(t), 0), contractComment)

	// Accepted: no new version, and the assignment says why.
	wantStatus(t, "accept", e.send("leader", fiber.MethodPost, own+"/review", `{"version":1,"decision":"accept","score":9}`), fiber.StatusOK, "")
	wantContractProblem(t, "after acceptance", e.call("member", fiber.MethodPost, submission, `{"files":["`+file+`"]}`),
		fiber.StatusConflict, workspace.CodeAssignmentAccepted, nil)
	read := wantContractAnswer(t, "task once accepted", e.call("member", fiber.MethodGet, task, ""), fiber.StatusOK, contractTask)
	if mine := wantContractFields(t, "mine once accepted", read["mine"], joinFields(contractOwnAssignment, contractFields{"submitRefusal": "string"})); mine["canSubmit"] != false ||
		mine["submitRefusal"] != workspace.CodeAssignmentAccepted || mine["state"] != "accepted" {
		t.Errorf("accepted assignment %v", mine)
	}

	// Past the person's close.
	closing := e.published(`{"title":"Bugün","dueAt":"2026-12-01T10:00:00Z","closeAt":"2026-12-01T11:00:00Z","submissionType":"none"}`)
	// A task with no close: past its due a late one is taken, but not from
	// whoever joined after the due.
	late := e.published(`{"title":"Geç olur","dueAt":"2026-12-01T10:00:00Z","submissionType":"none"}`)
	last := e.code(meeting)

	// The close: the rate in İşlerim, the closed meeting's code and notice.
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	work = wantContractAnswer(t, "work after the close", e.call("member", fiber.MethodGet, "/v1/users/me/work", ""), fiber.StatusOK,
		contractFields{"attendanceRates": "array"})
	if rate := wantContractFields(t, "attendanceRates[0]", contractItem(t, "attendanceRates", work["attendanceRates"], 0), contractRate); rate["rate"] != 1.0 || rate["current"] != true {
		t.Errorf("member's rate %v", rate)
	}
	wantContractProblem(t, "a closed meeting's code", checkIn("cvMember", `{"code":"`+last+`"}`), fiber.StatusConflict, workspace.CodeMeetingClosed, nil)
	wantContractProblem(t, "a notice after the close", e.call("nlpMember", fiber.MethodPut, notice, `{"note":"Geç kaldım"}`),
		fiber.StatusConflict, workspace.CodeMeetingNotEditable, nil)
	wantContractProblem(t, "a notice taken back after the close", e.call("nlpMember", fiber.MethodDelete, notice, ""),
		fiber.StatusConflict, workspace.CodeMeetingNotEditable, nil)

	e.now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	wantContractProblem(t, "past the close", e.call("member", fiber.MethodPost, closing+"/submission", `{}`), fiber.StatusConflict, workspace.CodeSubmissionClosed, nil)

	// Joined after the due: they read the task, with no assignment.
	if err := e.dir.AddMember(context.Background(), e.ids[airlab], e.people["outsider"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantContractProblem(t, "joined after the due", e.call("outsider", fiber.MethodPost, late+"/submission", `{}`), fiber.StatusForbidden, workspace.CodeNotAssigned, nil)

	// Archived: kept and read, but nothing is sent under it.
	wantStatus(t, "archive", e.send("leader", fiber.MethodPost, late+"/archive", ""), fiber.StatusOK, "")
	wantContractProblem(t, "an archived task", e.call("member", fiber.MethodPost, late+"/submission", `{}`), fiber.StatusConflict, workspace.CodeTaskNotOpen, nil)
	wantContractProblem(t, "a comment under an archived task", e.call("member", fiber.MethodPost, e.assignmentOf(late, "member")+"/comments", `{"body":"x"}`),
		fiber.StatusConflict, workspace.CodeTaskNotOpen, nil)
}

// The learning path in sky-app: the courses with the person's own progress,
// "Tamamladım" and its taking back, and a module its task completes.
func TestSkyAppContractLearning(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	course := e.course(`{"title":"Derin öğrenme","summary":"On hafta"}`, `{"title":"Giriş"}`, `{"title":"CNN","startsOn":"2026-12-07","completion":"task"}`)
	hand, byTask := e.ws(airlab)+"/modules/"+course.Modules[0].ID+"/progress", e.ws(airlab)+"/modules/"+course.Modules[1].ID+"/progress"
	read := func(where, as string) (map[string]any, [2]map[string]any) {
		t.Helper()
		got := e.call(as, fiber.MethodGet, e.ws(airlab)+"/courses", "")
		if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Fatalf("%s: %d %s", where, got.status, got.body)
		}
		c := wantContractFields(t, where, contractItem(t, where, got.json(t), 0), contractCourse)
		var modules [2]map[string]any
		for i := range modules {
			modules[i] = wantContractFields(t, where+".modules", contractItem(t, where+".modules", c["modules"], i), contractModule)
		}
		return c, modules
	}
	c, modules := read("courses", "member")
	if can := wantContractFields(t, "courses[0].can", c["can"], contractCourseCan); can["complete"] != true || can["manage"] != false {
		t.Errorf("member's can %v", can)
	}
	if modules[0]["mine"] != nil || modules[0]["startsOn"] != nil || modules[1]["startsOn"] != "2026-12-07" || modules[1]["completion"] != "task" {
		t.Errorf("modules %v", modules)
	}
	done := wantContractAnswer(t, "completed", e.call("member", fiber.MethodPut, hand, ""), fiber.StatusOK, contractModule)
	if mine := wantContractFields(t, "completed.mine", done["mine"], contractModuleDone); mine["source"] != "manual" {
		t.Errorf("completed by hand %v", mine)
	}
	if c, _ = read("courses once completed", "member"); c["completed"] != 1.0 {
		t.Errorf("completed %v", c["completed"])
	}
	for range 2 {
		if got := e.call("member", fiber.MethodDelete, hand, ""); got.status != fiber.StatusNoContent {
			t.Errorf("taken back %d %s", got.status, got.body)
		}
	}
	wantContractProblem(t, "by hand", e.call("member", fiber.MethodPut, byTask, ""), fiber.StatusConflict, workspace.CodeModuleByTask, nil)
	wantContractProblem(t, "outside the scope", e.call("yk", fiber.MethodPut, hand, ""), fiber.StatusForbidden, workspace.CodeNotInScope, nil)
	wantContractProblem(t, "no such module", e.call("member", fiber.MethodPut, e.ws(airlab)+"/modules/"+uuid.NewString()+"/progress", ""), fiber.StatusNotFound, "", nil)
	wantContractProblem(t, "no token", e.call("", fiber.MethodPut, hand, ""), fiber.StatusUnauthorized, "", nil)

	task := e.published(`{"title":"Ödev","dueAt":"2026-12-08T20:59:00Z","submissionType":"text","moduleId":"` + course.Modules[1].ID + `"}`)
	if got := wantContractAnswer(t, "the module's task", e.call("member", fiber.MethodGet, task, ""), fiber.StatusOK, contractTask); got["moduleId"] != course.Modules[1].ID {
		t.Errorf("the task's module %v", got["moduleId"])
	}
	wantStatus(t, "submit", e.send("member", fiber.MethodPost, task+"/submission", `{"text":"bitti"}`), fiber.StatusCreated, "")
	wantStatus(t, "accept", e.send("leader", fiber.MethodPost, e.assignmentOf(task, "member")+"/review", `{"version":1,"decision":"accept"}`), fiber.StatusOK, "")
	_, modules = read("courses once accepted", "member")
	if mine := wantContractFields(t, "accepted.mine", modules[1]["mine"], contractModuleDone); mine["source"] != "task" {
		t.Errorf("completed by its task %v", mine)
	}
	wantContractProblem(t, "a task's taken back", e.call("member", fiber.MethodDelete, byTask, ""), fiber.StatusConflict, workspace.CodeModuleByTask, nil)
}

// A refused route stops there: without a token every route is 401, and a
// path id that is no UUID is 404 before the body is read (an unknown field
// would be 400) or the service is asked.
func TestWorkspaceRouteRefusalsStop(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	task := e.ws(airlab) + "/tasks/" + uuid.NewString()
	for _, r := range []struct{ method, path string }{
		{fiber.MethodGet, "/v1/users/me/work"},
		{fiber.MethodPost, "/v1/workspaces/check-in"},
		{fiber.MethodGet, e.ws(airlab)},
		{fiber.MethodGet, e.ws(airlab) + "/meetings"},
		{fiber.MethodPost, e.ws(airlab) + "/meetings"},
		{fiber.MethodPut, e.ws(airlab) + "/meetings/" + uuid.NewString() + "/absence-notice"},
		{fiber.MethodGet, e.ws(airlab) + "/tasks"},
		{fiber.MethodPost, task + "/submission"},
		{fiber.MethodPost, task + "/assignments/" + uuid.NewString() + "/comments"},
	} {
		wantContractProblem(t, "no token "+r.method+" "+r.path, e.call("", r.method, r.path, `{"code":"123456"}`), fiber.StatusUnauthorized, "", nil)
	}
	for _, r := range []struct{ method, path string }{
		{fiber.MethodPut, e.ws(airlab) + "/meetings/not-a-uuid/absence-notice"},
		{fiber.MethodPut, e.ws(airlab) + "/meetings/not-a-uuid/attendance/" + uuid.NewString()},
		{fiber.MethodPatch, e.ws(airlab) + "/meetings/not-a-uuid"},
		{fiber.MethodPost, e.ws(airlab) + "/tasks/not-a-uuid/submission"},
		{fiber.MethodPatch, e.ws(airlab) + "/tasks/not-a-uuid"},
		{fiber.MethodPost, task + "/assignments/not-a-uuid/comments"},
		{fiber.MethodPost, task + "/assignments/not-a-uuid/review"},
	} {
		wantContractProblem(t, "bad id "+r.method+" "+r.path, e.call("leader", r.method, r.path, `{"unknown":1}`), fiber.StatusNotFound, "", nil)
	}
}

// With TEAM_WORKSPACE off the app hides the feature: the capabilities say
// off with no Teams, every route is 404 and a submission file cannot be
// uploaded.
func TestSkyAppContractOff(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "")
	got := e.call("member", fiber.MethodGet, "/v1/users/me/capabilities", "")
	if got.status != fiber.StatusOK {
		t.Fatalf("capabilities %d %s", got.status, got.body)
	}
	caps := wantContractFields(t, "capabilities.workspace", contractWorkspace(t, got), contractCapabilities)
	if teams, _ := caps["teams"].([]any); caps["mode"] != string(workspace.ModeOff) || len(teams) != 0 || caps["clubOverview"] != false {
		t.Errorf("off capabilities %s", got.body)
	}
	task := e.ws(airlab) + "/tasks/" + uuid.NewString()
	for _, r := range []struct{ method, path, body string }{
		{fiber.MethodGet, "/v1/users/me/work", ""},
		{fiber.MethodPost, "/v1/workspaces/check-in", `{"code":"123456"}`},
		{fiber.MethodPut, e.ws(airlab) + "/meetings/" + uuid.NewString() + "/absence-notice", `{"note":"x"}`},
		{fiber.MethodGet, e.ws(airlab) + "/tasks", ""},
		{fiber.MethodGet, task, ""},
		{fiber.MethodPost, task + "/submission", `{}`},
		{fiber.MethodPut, e.ws(airlab) + "/polls/" + uuid.NewString() + "/vote", `{}`},
		{fiber.MethodGet, e.ws(airlab) + "/courses", ""},
		{fiber.MethodPut, e.ws(airlab) + "/modules/" + uuid.NewString() + "/progress", ""},
	} {
		if got := e.call("member", r.method, r.path, r.body); got.status != fiber.StatusNotFound {
			t.Errorf("off %s %s: %d %s", r.method, r.path, got.status, got.body)
		}
	}
	wantContractProblem(t, "an upload with the workspace off", asContract(e.upload("member")), fiber.StatusForbidden, "purpose_forbidden", nil)
}
