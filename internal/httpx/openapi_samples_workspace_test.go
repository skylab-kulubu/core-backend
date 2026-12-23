package httpx_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// The sample answers of the team workspace (api-belge 09 B): each route is
// called for real on a pilot workspace (Postgres, as workspace_test.go) and
// its answer checked against the document.

// workspaceSampleCall sends method target as the env's person as (no token
// when empty) with a JSON body (none when empty) and returns the answer
// unread.
func workspaceSampleCall(t *testing.T, e *workspaceEnv, as, method, target, body string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if as != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+e.token(as))
	}
	resp, err := e.app.Test(req, slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// workspaceSample calls method target as as, checks the answer against
// the document's operation method path and that it answered want, and
// returns the body.
func workspaceSample(t *testing.T, e *workspaceEnv, as, method, target, path, body string, want int) []byte {
	t.Helper()
	resp := workspaceSampleCall(t, e, as, method, target, body)
	got := documentedResponse(t, method, path, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s as %s: %d, want %d: %s", method, target, as, resp.StatusCode, want, got)
	}
	return got
}

// workspaceSampleField reads a top-level string field of a JSON object.
func workspaceSampleField(t *testing.T, body []byte, field string) string {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	got, _ := object[field].(string)
	if got == "" {
		t.Fatalf("no %s in %s", field, body)
	}
	return got
}

// A Team's series, meetings and attendance, "İşlerim" and the check-in.
func TestOpenAPISampleWorkspaceMeetings(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const (
		wsPath      = "/workspaces/{groupId}"
		seriesPath  = wsPath + "/meeting-series"
		meetingPath = wsPath + "/meetings/{meetingId}"
	)
	ws := e.ws(airlab)
	workspaceSample(t, e, "cvLeader", fiber.MethodGet, ws, wsPath, "", fiber.StatusOK)
	workspaceSample(t, e, "outsider", fiber.MethodGet, ws, wsPath, "", fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodGet, e.ws(airlab+"/CV"), wsPath, "", fiber.StatusNotFound)

	created := workspaceSample(t, e, "leader", fiber.MethodPost, ws+"/meeting-series", seriesPath,
		`{"title":"Haftalık toplantı","weekday":4,"startTime":"18:00","durationMinutes":90,"location":"B-201","onlineUrl":"https://meet.example/abc"}`,
		fiber.StatusCreated)
	series := ws + "/meeting-series/" + workspaceSampleField(t, created, "id")
	workspaceSample(t, e, "member", fiber.MethodPost, ws+"/meeting-series", seriesPath, `{"title":"x","weekday":4,"startTime":"18:00","durationMinutes":90}`, fiber.StatusForbidden)
	workspaceSample(t, e, "member", fiber.MethodGet, ws+"/meeting-series", seriesPath, "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPatch, series, seriesPath+"/{seriesId}", `{"location":"B-202","endsOn":""}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPatch, series, seriesPath+"/{seriesId}", `{"weekday":9}`, fiber.StatusBadRequest)

	meetings := ws + "/meetings"
	created = workspaceSample(t, e, "leader", fiber.MethodPost, meetings, wsPath+"/meetings",
		`{"title":"Haftalık","startsAt":"2026-12-01T09:10:00Z","durationMinutes":60,"agenda":"1. Makale"}`, fiber.StatusCreated)
	meeting := meetings + "/" + workspaceSampleField(t, created, "id")
	workspaceSample(t, e, "leader", fiber.MethodPost, meetings, wsPath+"/meetings",
		`{"title":"Kapsam","startsAt":"2026-12-02T15:00:00Z","durationMinutes":60,"scope":["`+e.ids["/UYELER/ARGE/WEBLAB"]+`"]}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodGet, meetings+"?status=scheduled,open&from=2026-12-01T00:00:00Z", wsPath+"/meetings", "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, meetings+"?status=later", wsPath+"/meetings", "", fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodGet, meeting, meetingPath, "", fiber.StatusOK)
	workspaceSample(t, e, "dk", fiber.MethodPatch, meeting, meetingPath, `{"agenda":"x"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPatch, meeting, meetingPath, `{"agenda":"1. Makale\n2. Demo"}`, fiber.StatusOK)

	created = workspaceSample(t, e, "leader", fiber.MethodPost, meetings, wsPath+"/meetings",
		`{"title":"Ertelenen","startsAt":"2026-12-02T12:00:00Z","durationMinutes":60}`, fiber.StatusCreated)
	other := meetings + "/" + workspaceSampleField(t, created, "id")
	workspaceSample(t, e, "leader", fiber.MethodPost, other+"/restore", meetingPath+"/restore", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, other+"/cancel", meetingPath+"/cancel", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, other+"/cancel", meetingPath+"/cancel", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, other+"/restore", meetingPath+"/restore", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, other+"/open", meetingPath+"/open", "", fiber.StatusConflict)

	notice := meeting + "/absence-notice"
	workspaceSample(t, e, "nlpMember", fiber.MethodPut, notice, meetingPath+"/absence-notice", `{"note":"Sınav haftası"}`, fiber.StatusOK)
	workspaceSample(t, e, "nlpMember", fiber.MethodDelete, notice, meetingPath+"/absence-notice", "", fiber.StatusNoContent)
	workspaceSample(t, e, "nlpMember", fiber.MethodDelete, notice, meetingPath+"/absence-notice", "", fiber.StatusNotFound)
	workspaceSample(t, e, "outsider", fiber.MethodPut, notice, meetingPath+"/absence-notice", `{"note":"x"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "nlpMember", fiber.MethodPut, notice, meetingPath+"/absence-notice", `{"note":"Sınav haftası"}`, fiber.StatusOK)

	workspaceSample(t, e, "leader", fiber.MethodGet, meeting+"/code", meetingPath+"/code", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, meeting+"/open", meetingPath+"/open", "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, meeting+"/code", meetingPath+"/code", "", fiber.StatusForbidden)
	code := workspaceSampleField(t, workspaceSample(t, e, "leader", fiber.MethodGet, meeting+"/code", meetingPath+"/code", "", fiber.StatusOK), "code")
	workspaceSample(t, e, "member", fiber.MethodPost, "/v1/workspaces/check-in", "/workspaces/check-in", `{"code":"`+otherCode(code)+`"}`, fiber.StatusUnprocessableEntity)
	workspaceSample(t, e, "member", fiber.MethodPost, "/v1/workspaces/check-in", "/workspaces/check-in", `{"code":"`+code+`","via":"qr"}`, fiber.StatusOK)
	workspaceSample(t, e, "outsider", fiber.MethodPost, "/v1/workspaces/check-in", "/workspaces/check-in", `{"code":"`+code+`"}`, fiber.StatusUnprocessableEntity)
	workspaceSample(t, e, "member", fiber.MethodPost, "/v1/workspaces/check-in", "/workspaces/check-in", `{"code":"`+code+`","via":"sms"}`, fiber.StatusBadRequest)

	workspaceSample(t, e, "leader", fiber.MethodGet, meeting+"/attendance", meetingPath+"/attendance", "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, meeting+"/attendance", meetingPath+"/attendance", "", fiber.StatusOK)
	mark := meeting + "/attendance/" + e.people["cvMember"].String()
	workspaceSample(t, e, "leader", fiber.MethodPut, mark, meetingPath+"/attendance/{userId}", `{"status":"excused"}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPut, mark, meetingPath+"/attendance/{userId}", `{"status":"pending"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "leader", fiber.MethodPut, meeting+"/attendance/"+e.people["outsider"].String(), meetingPath+"/attendance/{userId}",
		`{"status":"present"}`, fiber.StatusConflict)
	workspaceSample(t, e, "dk", fiber.MethodGet, meeting+"/attendance/changes", meetingPath+"/attendance/changes", "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, meeting+"/attendance/changes", meetingPath+"/attendance/changes", "", fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPost, meeting+"/close", meetingPath+"/close", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, meeting+"/close", meetingPath+"/close", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPatch, meeting, meetingPath, `{"agenda":"x"}`, fiber.StatusConflict)

	workspaceSample(t, e, "member", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusOK)
	workspaceSample(t, e, "service", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusForbidden)
	workspaceSample(t, e, "", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusUnauthorized)

	workspaceSample(t, e, "leader", fiber.MethodDelete, series, seriesPath+"/{seriesId}", "", fiber.StatusNoContent)
	workspaceSample(t, e, "leader", fiber.MethodDelete, series, seriesPath+"/{seriesId}", "", fiber.StatusNotFound)
	workspaceSample(t, e, "leader", fiber.MethodGet, ws+"/meeting-series?archived=true", seriesPath, "", fiber.StatusOK)
}

// A Team's tasks: the draft, its publication, a submission and its review,
// one person's due, the conversation, a file's read link and the archive.
func TestOpenAPISampleWorkspaceTasks(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const (
		tasksPath      = "/workspaces/{groupId}/tasks"
		taskPath       = tasksPath + "/{taskId}"
		assignmentPath = taskPath + "/assignments/{userId}"
	)
	tasks := e.ws(airlab) + "/tasks"
	created := workspaceSample(t, e, "leader", fiber.MethodPost, tasks, tasksPath,
		`{"title":"Hafta 3 ödevi","description":"CNN eğitimi","dueAt":"2026-12-08T20:59:00Z","closeAt":"2026-12-10T20:59:00Z","submissionType":"link","maxScore":10}`,
		fiber.StatusCreated)
	task := tasks + "/" + workspaceSampleField(t, created, "id")
	workspaceSample(t, e, "leader", fiber.MethodPost, tasks, tasksPath, `{"title":"Eksik"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "dk", fiber.MethodPost, tasks, tasksPath, `{"title":"x","dueAt":"2026-12-08T20:59:00Z","submissionType":"none"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodGet, tasks+"?status=draft,published", tasksPath, "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodGet, tasks+"?status=done", tasksPath, "", fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodGet, task, taskPath, "", fiber.StatusNotFound)
	workspaceSample(t, e, "leader", fiber.MethodPatch, task, taskPath, `{"description":"CNN eğitimi; notlar","closeAt":null}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/extensions", taskPath+"/extensions", `{"dueAt":"2026-12-12T20:59:00Z"}`, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/publish", taskPath+"/publish", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/publish", taskPath+"/publish", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPatch, task, taskPath, `{"submissionType":"text"}`, fiber.StatusConflict)
	workspaceSample(t, e, "member", fiber.MethodGet, task, taskPath, "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/extensions", taskPath+"/extensions", `{"dueAt":"2026-12-09T20:59:00Z"}`, fiber.StatusOK)

	workspaceSample(t, e, "member", fiber.MethodPost, task+"/submission", taskPath+"/submission", `{"text":"yalnız metin"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodPost, task+"/submission", taskPath+"/submission",
		`{"links":["https://github.com/example/odev"],"text":"Notebook bağlantısı"}`, fiber.StatusCreated)
	workspaceSample(t, e, "outsider", fiber.MethodPost, task+"/submission", taskPath+"/submission", `{"links":["https://x.test/a"]}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodGet, task+"/assignments", taskPath+"/assignments", "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, task+"/assignments", taskPath+"/assignments", "", fiber.StatusForbidden)
	member := e.assignmentOf(task, "member")
	workspaceSample(t, e, "member", fiber.MethodGet, member, assignmentPath, "", fiber.StatusOK)
	workspaceSample(t, e, "cvMember", fiber.MethodGet, member, assignmentPath, "", fiber.StatusNotFound)
	workspaceSample(t, e, "leader", fiber.MethodPost, e.assignmentOf(task, "cvMember")+"/review", assignmentPath+"/review",
		`{"version":1,"decision":"accept"}`, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, member+"/review", assignmentPath+"/review",
		`{"version":1,"decision":"return","comment":"Kayıp eğrisini de ekle","score":5,"dueAt":"2026-12-12T20:59:00Z"}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, member+"/review", assignmentPath+"/review", `{"version":1,"decision":"accept","score":11}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "dk", fiber.MethodPost, member+"/review", assignmentPath+"/review", `{"version":1,"decision":"accept"}`, fiber.StatusForbidden)
	cvMember := e.assignmentOf(task, "cvMember")
	workspaceSample(t, e, "cvLeader", fiber.MethodPatch, cvMember, assignmentPath, `{"dueAt":"2026-12-12T20:59:00Z"}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPatch, cvMember, assignmentPath, `{"excused":true,"dueAt":null}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPatch, cvMember, assignmentPath, `{}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodPost, member+"/comments", assignmentPath+"/comments", `{"body":"Eğriyi ekledim"}`, fiber.StatusCreated)
	workspaceSample(t, e, "member", fiber.MethodPost, member+"/comments", assignmentPath+"/comments", `{"body":"  "}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "dk", fiber.MethodGet, member+"/comments", assignmentPath+"/comments", "", fiber.StatusOK)
	workspaceSample(t, e, "dk", fiber.MethodPost, member+"/comments", assignmentPath+"/comments", `{"body":"x"}`, fiber.StatusForbidden)

	workspaceSample(t, e, "member", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusOK)

	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/restore", taskPath+"/restore", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/archive", taskPath+"/archive", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/archive", taskPath+"/archive", "", fiber.StatusConflict)
	workspaceSample(t, e, "member", fiber.MethodPost, task+"/submission", taskPath+"/submission", `{"links":["https://x.test/a"]}`, fiber.StatusConflict)
	workspaceSample(t, e, "member", fiber.MethodPost, member+"/comments", assignmentPath+"/comments", `{"body":"x"}`, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, task+"/restore", taskPath+"/restore", "", fiber.StatusOK)

	// A file task: the upload, the submission, a read link while the scan
	// runs and once clean.
	file := e.published(fileTask)
	mine := e.uploaded("cvMember")
	workspaceSample(t, e, "cvMember", fiber.MethodPost, file+"/submission", taskPath+"/submission", `{"files":["`+e.uploaded("nlpMember")+`"]}`,
		fiber.StatusUnprocessableEntity)
	workspaceSample(t, e, "cvMember", fiber.MethodPost, file+"/submission", taskPath+"/submission", `{"files":["`+mine+`"],"text":"notlar"}`,
		fiber.StatusCreated)
	link := e.assignmentOf(file, "cvMember") + "/files/" + mine + "/link"
	linkPath := assignmentPath + "/files/{mediaId}/link"
	workspaceSample(t, e, "cvMember", fiber.MethodPost, link, linkPath, "", fiber.StatusConflict)
	e.scanClean()
	workspaceSample(t, e, "cvLeader", fiber.MethodPost, link, linkPath, "", fiber.StatusCreated)
	workspaceSample(t, e, "nlpMember", fiber.MethodPost, link, linkPath, "", fiber.StatusNotFound)
}

// A meeting's minutes: the draft, its publication, an action item and the
// search.
func TestOpenAPISampleWorkspaceMinutes(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const (
		minutesPath = "/workspaces/{groupId}/meetings/{meetingId}/minutes"
		searchPath  = "/workspaces/{groupId}/minutes"
	)
	ahead := e.ws(airlab) + "/meetings/" + workspaceSampleField(t, workspaceSample(t, e, "leader", fiber.MethodPost, e.ws(airlab)+"/meetings",
		"/workspaces/{groupId}/meetings", `{"title":"Yarın","startsAt":"2026-12-02T15:00:00Z","durationMinutes":60}`, fiber.StatusCreated), "id")
	minutes := e.held("leader", "Haftalık") + "/minutes"
	workspaceSample(t, e, "leader", fiber.MethodGet, minutes, minutesPath, "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, minutes, minutesPath, "", fiber.StatusNotFound)
	workspaceSample(t, e, "outsider", fiber.MethodGet, minutes, minutesPath, "", fiber.StatusForbidden)
	workspaceSample(t, e, "", fiber.MethodGet, minutes, minutesPath, "", fiber.StatusUnauthorized)
	write := `{"version":0,"notes":"## Notlar\nVeri kümesi hazır","decisions":["YOLO ile başlanacak"]}`
	workspaceSample(t, e, "leader", fiber.MethodPost, minutes+"/publish", minutesPath+"/publish", `{"version":0}`, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, minutes+"/publish", minutesPath+"/publish", `{}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodPut, minutes, minutesPath, write, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPut, minutes, minutesPath, `{"version":0}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "leader", fiber.MethodPut, ahead+"/minutes", minutesPath, write, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPut, minutes, minutesPath, write, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPut, minutes, minutesPath, write, fiber.StatusConflict)
	item := `{"title":"Fiyat al","userId":"` + e.people["member"].String() + `","dueAt":"2026-12-08T20:59:00Z"}`
	workspaceSample(t, e, "leader", fiber.MethodPost, minutes+"/action-items", minutesPath+"/action-items", item, fiber.StatusCreated)
	workspaceSample(t, e, "leader", fiber.MethodPost, minutes+"/action-items", minutesPath+"/action-items", `{"title":"Fiyat al"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "leader", fiber.MethodPost, ahead+"/minutes/action-items", minutesPath+"/action-items", item, fiber.StatusConflict)
	workspaceSample(t, e, "dk", fiber.MethodPost, minutes+"/action-items", minutesPath+"/action-items", item, fiber.StatusForbidden)
	workspaceSample(t, e, "dk", fiber.MethodPost, minutes+"/publish", minutesPath+"/publish", `{"version":1}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPost, minutes+"/publish", minutesPath+"/publish", `{"version":1}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPut, minutes, minutesPath,
		`{"version":2,"notes":"Düzeltildi: YOLO","decisions":[],"chairId":"`+e.people["leader"].String()+`"}`, fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, minutes, minutesPath, "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, e.ws(airlab)+"/minutes?q=yolo", searchPath, "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, e.ws(airlab)+"/minutes?season=x", searchPath, "", fiber.StatusBadRequest)
	workspaceSample(t, e, "outsider", fiber.MethodGet, e.ws(airlab)+"/minutes", searchPath, "", fiber.StatusForbidden)
}

// A poll's life: ideas added and voted on, the close, an option made a task,
// the archive; and the refusals.
func TestOpenAPISampleWorkspacePolls(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const (
		pollsPath  = "/workspaces/{groupId}/polls"
		pollPath   = pollsPath + "/{pollId}"
		optionPath = pollPath + "/options/{optionId}"
	)
	polls := e.ws(airlab) + "/polls"
	created := workspaceSample(t, e, "leader", fiber.MethodPost, polls, pollsPath,
		`{"title":"Sıradaki proje","kind":"ideas","closesAt":"2026-12-08T18:00:00Z","options":[{"title":"Drone","link":"https://example.org/drone"}]}`, fiber.StatusCreated)
	poll := polls + "/" + workspaceSampleField(t, created, "id")
	workspaceSample(t, e, "leader", fiber.MethodPost, polls, pollsPath, `{"title":"Eksik"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "dk", fiber.MethodPost, polls, pollsPath, `{"title":"x","kind":"ideas","closesAt":"2026-12-08T18:00:00Z"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "member", fiber.MethodPost, poll+"/options", pollPath+"/options", `{"title":"Robot kol","description":"Altı eksen"}`, fiber.StatusCreated)
	workspaceSample(t, e, "member", fiber.MethodPost, poll+"/options", pollPath+"/options", `{"title":" "}`, fiber.StatusBadRequest)
	option := e.poll("member", poll).option(t, "Robot kol").ID
	vote := `{"optionId":"` + option + `","value":1}`
	workspaceSample(t, e, "member", fiber.MethodPut, poll+"/vote", pollPath+"/vote", vote, fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodPut, poll+"/vote", pollPath+"/vote", `{"optionId":"`+option+`"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "yk", fiber.MethodPut, poll+"/vote", pollPath+"/vote", vote, fiber.StatusForbidden)
	workspaceSample(t, e, "member", fiber.MethodPut, poll+"/vote", pollPath+"/vote", `{"optionId":"`+e.people["yk"].String()+`","value":1}`, fiber.StatusNotFound)
	workspaceSample(t, e, "member", fiber.MethodGet, poll, pollPath, "", fiber.StatusOK)
	workspaceSample(t, e, "outsider", fiber.MethodGet, poll, pollPath, "", fiber.StatusForbidden)
	workspaceSample(t, e, "member", fiber.MethodGet, poll+"0", pollPath, "", fiber.StatusNotFound)
	workspaceSample(t, e, "", fiber.MethodGet, poll, pollPath, "", fiber.StatusUnauthorized)
	workspaceSample(t, e, "member", fiber.MethodGet, polls+"?status=open", pollsPath, "", fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodGet, polls+"?status=x", pollsPath, "", fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPatch, poll, pollPath, `{"membersMayAdd":false,"weights":{"support":5,"neutral":1,"against":-5}}`, fiber.StatusOK)
	workspaceSample(t, e, "member", fiber.MethodPost, poll+"/options", pollPath+"/options", `{"title":"x"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPatch, poll, pollPath, `{"kind":"multi"}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "member", fiber.MethodPatch, poll, pollPath, `{"title":"x"}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPatch, poll, pollPath, `{"resultVisibility":"after_close"}`, fiber.StatusConflict)
	drone := poll + "/options/" + e.poll("leader", poll).option(t, "Drone").ID
	workspaceSample(t, e, "member", fiber.MethodDelete, drone, optionPath, "", fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodDelete, drone, optionPath, "", fiber.StatusNoContent)
	workspaceSample(t, e, "leader", fiber.MethodDelete, drone, optionPath, "", fiber.StatusNotFound)
	task := poll + "/options/" + option + "/to-task"
	workspaceSample(t, e, "leader", fiber.MethodPost, task, optionPath+"/to-task", `{"dueAt":"2026-12-20T18:00:00Z"}`, fiber.StatusConflict)
	workspaceSample(t, e, "member", fiber.MethodPost, poll+"/close", pollPath+"/close", `{}`, fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/close", pollPath+"/close", `{"outcome":"Robot kol yapılacak"}`, fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/close", pollPath+"/close", `{}`, fiber.StatusConflict)
	workspaceSample(t, e, "member", fiber.MethodPut, poll+"/vote", pollPath+"/vote", vote, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/options", pollPath+"/options", `{"title":"Geç"}`, fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, task, optionPath+"/to-task", `{}`, fiber.StatusBadRequest)
	workspaceSample(t, e, "leader", fiber.MethodPost, task, optionPath+"/to-task", `{"dueAt":"2026-12-20T18:00:00Z"}`, fiber.StatusCreated)
	workspaceSample(t, e, "member", fiber.MethodPost, poll+"/archive", pollPath+"/archive", "", fiber.StatusForbidden)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/archive", pollPath+"/archive", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/archive", pollPath+"/archive", "", fiber.StatusConflict)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/restore", pollPath+"/restore", "", fiber.StatusOK)
	workspaceSample(t, e, "leader", fiber.MethodPost, poll+"/restore", pollPath+"/restore", "", fiber.StatusConflict)
}

// A Team's status, and the club's overview with its file.
func TestOpenAPISampleWorkspaceClub(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	seedReport(t, e)
	const (
		statusPath = "/workspaces/{groupId}/status-updates"
		clubPath   = "/club/workspaces"
		csvPath    = "/club/workspaces.csv"
	)
	status, club := e.ws(airlab)+"/status-updates", "/v1/club/workspaces"
	const body = `{"status":"at_risk","note":"Vize haftası; iki kişi ayrıldı"}`
	for _, c := range []struct {
		as, method, target, path, body string
		want                           int
	}{
		{"leader", fiber.MethodPost, status, statusPath, body, fiber.StatusCreated},
		{"leader", fiber.MethodPost, status, statusPath, `{"status":"done"}`, fiber.StatusBadRequest},
		{"", fiber.MethodPost, status, statusPath, body, fiber.StatusUnauthorized},
		{"dk", fiber.MethodPost, status, statusPath, body, fiber.StatusForbidden},
		{"admin", fiber.MethodPost, e.ws(weblab) + "/status-updates", statusPath, body, fiber.StatusNotFound},
		{"leader", fiber.MethodPost, status, statusPath, `{"status":"on_track","note":"` + strings.Repeat("x", 17<<10) + `"}`, fiber.StatusRequestEntityTooLarge},
		{"dk", fiber.MethodGet, status, statusPath, "", fiber.StatusOK},
		{"", fiber.MethodGet, status, statusPath, "", fiber.StatusUnauthorized},
		{"member", fiber.MethodGet, status, statusPath, "", fiber.StatusForbidden},
		{"admin", fiber.MethodGet, e.ws(weblab) + "/status-updates", statusPath, "", fiber.StatusNotFound},
		{"dk", fiber.MethodGet, club, clubPath, "", fiber.StatusOK},
		{"dk", fiber.MethodGet, club + "?weeks=x", clubPath, "", fiber.StatusBadRequest},
		{"", fiber.MethodGet, club, clubPath, "", fiber.StatusUnauthorized},
		{"leader", fiber.MethodGet, club, clubPath, "", fiber.StatusForbidden},
		{"dk", fiber.MethodGet, club + ".csv", csvPath, "", fiber.StatusOK},
		{"dk", fiber.MethodGet, club + ".csv?area=" + uuid.NewString(), csvPath, "", fiber.StatusBadRequest},
		{"", fiber.MethodGet, club + ".csv", csvPath, "", fiber.StatusUnauthorized},
		{"leader", fiber.MethodGet, club + ".csv", csvPath, "", fiber.StatusForbidden},
	} {
		workspaceSample(t, e, c.as, c.method, c.target, c.path, c.body, c.want)
	}
}

// A Team's notices.
func TestOpenAPISampleWorkspaceNotices(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const listPath, onePath = "/workspaces/{groupId}/notices", "/workspaces/{groupId}/notices/{noticeId}"
	list := e.ws(airlab) + "/notices"
	one := list + "/" + workspaceSampleField(t, workspaceSample(t, e, "leader", fiber.MethodPost, list, listPath,
		`{"body":"Bu hafta toplantı Zoom'da","pinnedUntil":"2026-12-08T09:00:00Z","scope":["`+e.ids[airlab+"/CV"]+`"]}`, fiber.StatusCreated), "id")
	large := `{"body":"` + strings.Repeat("x", 17<<10) + `"}`
	for _, c := range []struct {
		as, method, target, path, body string
		want                           int
	}{
		{"leader", fiber.MethodPost, list, listPath, `{"body":""}`, fiber.StatusBadRequest},
		{"", fiber.MethodPost, list, listPath, `{"body":"x"}`, fiber.StatusUnauthorized},
		{"member", fiber.MethodPost, list, listPath, `{"body":"x"}`, fiber.StatusForbidden},
		{"admin", fiber.MethodPost, e.ws(weblab) + "/notices", listPath, `{"body":"x"}`, fiber.StatusNotFound},
		{"leader", fiber.MethodPost, list, listPath, large, fiber.StatusRequestEntityTooLarge},
		{"cvMember", fiber.MethodGet, list, listPath, "", fiber.StatusOK},
		{"cvMember", fiber.MethodGet, list + "?archived=x", listPath, "", fiber.StatusBadRequest},
		{"", fiber.MethodGet, list, listPath, "", fiber.StatusUnauthorized},
		{"outsider", fiber.MethodGet, list, listPath, "", fiber.StatusForbidden},
		{"cvLeader", fiber.MethodPatch, one, onePath, `{"pinnedUntil":null}`, fiber.StatusOK},
		{"cvLeader", fiber.MethodPatch, one, onePath, `{"pinnedUntil":"2020-01-01T00:00:00Z"}`, fiber.StatusBadRequest},
		{"", fiber.MethodPatch, one, onePath, `{"body":"x"}`, fiber.StatusUnauthorized},
		{"cvMember", fiber.MethodPatch, one, onePath, `{"body":"x"}`, fiber.StatusForbidden},
		{"nlpMember", fiber.MethodPatch, one, onePath, `{"body":"x"}`, fiber.StatusNotFound},
		{"cvLeader", fiber.MethodPatch, one, onePath, large, fiber.StatusRequestEntityTooLarge},
		{"cvMember", fiber.MethodGet, "/v1/users/me/work", "/users/me/work", "", fiber.StatusOK},
		{"", fiber.MethodDelete, one, onePath, "", fiber.StatusUnauthorized},
		{"cvMember", fiber.MethodDelete, one, onePath, "", fiber.StatusForbidden},
		{"nlpMember", fiber.MethodDelete, one, onePath, "", fiber.StatusNotFound},
		{"cvLeader", fiber.MethodDelete, one, onePath, "", fiber.StatusNoContent},
		{"cvLeader", fiber.MethodPatch, one, onePath, `{"body":"x"}`, fiber.StatusConflict},
		{"cvLeader", fiber.MethodGet, list + "?archived=true", listPath, "", fiber.StatusOK},
	} {
		workspaceSample(t, e, c.as, c.method, c.target, c.path, c.body, c.want)
	}
}

// A Team's report, a person's card and the downloads.
func TestOpenAPISampleWorkspaceReport(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	seedReport(t, e)
	const (
		reportPath   = "/workspaces/{groupId}/report"
		progressPath = "/workspaces/{groupId}/members/{userId}/progress"
		exportPath   = "/workspaces/{groupId}/exports/{file}"
	)
	ws := e.ws(airlab)
	card := ws + "/members/" + e.people["cvMember"].String() + "/progress"
	for _, c := range []struct {
		as, target, path string
		want             int
	}{
		{"leader", ws + "/report", reportPath, fiber.StatusOK},
		{"cvLeader", ws + "/report?scope=" + e.ids[airlab+"/CV"], reportPath, fiber.StatusOK},
		{"leader", ws + "/report?from=x", reportPath, fiber.StatusBadRequest},
		{"", ws + "/report", reportPath, fiber.StatusUnauthorized},
		{"member", ws + "/report", reportPath, fiber.StatusForbidden},
		{"admin", e.ws("/UYELER/ARGE/WEBLAB") + "/report", reportPath, fiber.StatusNotFound},
		{"cvMember", card, progressPath, fiber.StatusOK},
		{"cvLeader", card, progressPath, fiber.StatusOK},
		{"leader", ws + "/members/x/progress", progressPath, fiber.StatusBadRequest},
		{"", card, progressPath, fiber.StatusUnauthorized},
		{"outsider", card, progressPath, fiber.StatusForbidden},
		{"member", card, progressPath, fiber.StatusNotFound},
		{"leader", ws + "/exports/attendance.csv", exportPath, fiber.StatusOK},
		{"leader", ws + "/exports/attendance.xlsx", exportPath, fiber.StatusOK},
		{"leader", ws + "/exports/tasks.csv", exportPath, fiber.StatusOK},
		{"leader", ws + "/exports/tasks.xlsx", exportPath, fiber.StatusOK},
		{"leader", ws + "/exports/tasks.xlsx?scope=" + e.ids["/UYELER/ARGE/WEBLAB"], exportPath, fiber.StatusBadRequest},
		{"", ws + "/exports/tasks.csv", exportPath, fiber.StatusUnauthorized},
		{"member", ws + "/exports/tasks.csv", exportPath, fiber.StatusForbidden},
		{"leader", ws + "/exports/people.csv", exportPath, fiber.StatusNotFound},
	} {
		workspaceSample(t, e, c.as, fiber.MethodGet, c.target, c.path, "", c.want)
	}
	e.audit.SetUnavailable(true)
	workspaceSample(t, e, "leader", fiber.MethodGet, ws+"/exports/tasks.csv", exportPath, "", fiber.StatusServiceUnavailable)
}

// The learning path and the resource library.
func TestOpenAPISampleWorkspaceLearning(t *testing.T) {
	e := newWorkspaceEnv(t, "pilot")
	const (
		coursesPath   = "/workspaces/{groupId}/courses"
		coursePath    = coursesPath + "/{courseId}"
		modulePath    = "/workspaces/{groupId}/modules/{moduleId}"
		resourcesPath = "/workspaces/{groupId}/resources"
		resourcePath  = resourcesPath + "/{resourceId}"
	)
	ws := e.ws(airlab)
	nowhere := e.people["yk"].String()
	sample := func(as, method, target, path, body string, want int) []byte {
		t.Helper()
		return workspaceSample(t, e, as, method, ws+target, path, body, want)
	}
	course := "/courses/" + workspaceSampleField(t, sample("leader", fiber.MethodPost, "/courses", coursesPath, `{"title":"Derin öğrenme","summary":"On hafta"}`, fiber.StatusCreated), "id")
	sample("leader", fiber.MethodPost, "/courses", coursesPath, `{}`, fiber.StatusBadRequest)
	sample("dk", fiber.MethodPost, "/courses", coursesPath, `{"title":"x"}`, fiber.StatusForbidden)
	sample("leader", fiber.MethodPatch, course, coursePath, `{"summary":"Sekiz hafta"}`, fiber.StatusOK)
	sample("leader", fiber.MethodPatch, course, coursePath, `{"title":""}`, fiber.StatusBadRequest)
	sample("member", fiber.MethodPatch, course, coursePath, `{"title":"x"}`, fiber.StatusForbidden)
	sample("leader", fiber.MethodPatch, "/courses/"+nowhere, coursePath, `{"title":"x"}`, fiber.StatusNotFound)
	sample("leader", fiber.MethodPost, course+"/modules", coursePath+"/modules", `{"title":"CNN","startsOn":"2026-12-07"}`, fiber.StatusCreated)
	sample("leader", fiber.MethodPost, course+"/modules", coursePath+"/modules", `{"title":"x","startsOn":"x"}`, fiber.StatusBadRequest)
	sample("member", fiber.MethodPost, course+"/modules", coursePath+"/modules", `{"title":"x"}`, fiber.StatusForbidden)
	hand := "/modules/" + e.courses("leader", "")["Derin öğrenme"].Modules[0].ID
	sample("member", fiber.MethodPut, hand+"/progress", modulePath+"/progress", "", fiber.StatusOK)
	sample("yk", fiber.MethodPut, hand+"/progress", modulePath+"/progress", "", fiber.StatusForbidden)
	sample("member", fiber.MethodGet, "/courses", coursesPath, "", fiber.StatusOK)
	sample("", fiber.MethodGet, "/courses", coursesPath, "", fiber.StatusUnauthorized)
	sample("outsider", fiber.MethodGet, "/courses", coursesPath, "", fiber.StatusForbidden)
	sample("leader", fiber.MethodGet, course+"/progress", coursePath+"/progress", "", fiber.StatusOK)
	sample("leader", fiber.MethodGet, course+"/progress?scope=x", coursePath+"/progress", "", fiber.StatusBadRequest)
	sample("member", fiber.MethodGet, course+"/progress", coursePath+"/progress", "", fiber.StatusForbidden)
	sample("leader", fiber.MethodGet, "/report", "/workspaces/{groupId}/report", "", fiber.StatusOK)
	sample("member", fiber.MethodGet, "/members/"+e.people["member"].String()+"/progress", "/workspaces/{groupId}/members/{userId}/progress", "", fiber.StatusOK)
	sample("member", fiber.MethodDelete, hand+"/progress", modulePath+"/progress", "", fiber.StatusNoContent)
	sample("leader", fiber.MethodPatch, hand, modulePath, `{"completion":"task","position":1}`, fiber.StatusOK)
	sample("leader", fiber.MethodPatch, hand, modulePath, `{"completion":"x"}`, fiber.StatusBadRequest)
	sample("member", fiber.MethodPatch, hand, modulePath, `{"title":"x"}`, fiber.StatusForbidden)
	sample("member", fiber.MethodPut, hand+"/progress", modulePath+"/progress", "", fiber.StatusConflict)
	sample("member", fiber.MethodDelete, hand+"/progress", modulePath+"/progress", "", fiber.StatusConflict)
	sample("member", fiber.MethodDelete, "/modules/"+nowhere+"/progress", modulePath+"/progress", "", fiber.StatusNotFound)

	resource := "/resources/" + workspaceSampleField(t, sample("member", fiber.MethodPost, "/resources", resourcesPath,
		`{"kind":"note","title":"Kurulum","note":"1. Python","tags":["kurulum"],"moduleId":"`+strings.TrimPrefix(hand, "/modules/")+`"}`, fiber.StatusCreated), "id")
	sample("member", fiber.MethodPost, "/resources", resourcesPath, `{"kind":"link","title":"x","url":"x"}`, fiber.StatusBadRequest)
	sample("dk", fiber.MethodPost, "/resources", resourcesPath, `{"kind":"note","title":"x","note":"y","scope":["`+e.ids[airlab+"/CV"]+`"]}`, fiber.StatusForbidden)
	sample("member", fiber.MethodPost, "/resources", resourcesPath, `{"kind":"file","title":"x","mediaId":"`+nowhere+`"}`, fiber.StatusUnprocessableEntity)
	sample("member", fiber.MethodGet, "/resources?q=python&tag=kurulum", resourcesPath, "", fiber.StatusOK)
	sample("member", fiber.MethodGet, "/resources?kind=x", resourcesPath, "", fiber.StatusBadRequest)
	sample("cvMember", fiber.MethodGet, resource, resourcePath, "", fiber.StatusOK)
	sample("cvMember", fiber.MethodGet, "/resources/"+nowhere, resourcePath, "", fiber.StatusNotFound)
	sample("cvMember", fiber.MethodPost, resource+"/link", resourcePath+"/link", "", fiber.StatusNotFound)
	sample("member", fiber.MethodPatch, resource, resourcePath, `{"moduleId":null}`, fiber.StatusOK)
	sample("member", fiber.MethodPatch, resource, resourcePath, `{"kind":"link"}`, fiber.StatusBadRequest)
	sample("cvMember", fiber.MethodPatch, resource, resourcePath, `{"title":"x"}`, fiber.StatusForbidden)
	sample("cvMember", fiber.MethodDelete, resource, resourcePath, "", fiber.StatusForbidden)
	sample("member", fiber.MethodDelete, resource, resourcePath, "", fiber.StatusNoContent)
	sample("member", fiber.MethodPatch, resource, resourcePath, `{"title":"x"}`, fiber.StatusConflict)

	pdf := make([]byte, 2048)
	copy(pdf, "%PDF-1.7\n")
	var uploaded struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(e.uploadPurpose("member", "team_resource", "ders.pdf", pdf).body, &uploaded); err != nil {
		t.Fatal(err)
	}
	file := "/resources/" + workspaceSampleField(t, sample("member", fiber.MethodPost, "/resources", resourcesPath,
		`{"kind":"file","title":"Ders notu","mediaId":"`+uploaded.ID+`"}`, fiber.StatusCreated), "id")
	sample("cvMember", fiber.MethodPost, file+"/link", resourcePath+"/link", "", fiber.StatusConflict)
	e.scanClean()
	sample("cvMember", fiber.MethodPost, file+"/link", resourcePath+"/link", "", fiber.StatusCreated)

	sample("leader", fiber.MethodPatch, hand, modulePath, `{"archived":true}`, fiber.StatusOK)
	sample("leader", fiber.MethodPatch, hand, modulePath, `{"title":"x"}`, fiber.StatusConflict)
	sample("leader", fiber.MethodPatch, course, coursePath, `{"archived":true}`, fiber.StatusOK)
	sample("leader", fiber.MethodPatch, course, coursePath, `{"title":"x"}`, fiber.StatusConflict)
	sample("leader", fiber.MethodPost, course+"/modules", coursePath+"/modules", `{"title":"x"}`, fiber.StatusConflict)
}
