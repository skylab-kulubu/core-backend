package httpx_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type taskAnswer struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Status         string          `json:"status"`
	SeasonID       *string         `json:"seasonId"`
	DueAt          time.Time       `json:"dueAt"`
	SubmissionType string          `json:"submissionType"`
	Scope          []string        `json:"scope"`
	People         []string        `json:"people"`
	Counts         map[string]int  `json:"counts"`
	Can            map[string]bool `json:"can"`
	Mine           *assignmentJSON `json:"mine"`
}

type assignmentJSON struct {
	UserID        *string    `json:"userId"`
	FirstName     string     `json:"firstName"`
	Status        string     `json:"status"`
	State         string     `json:"state"`
	DueAt         time.Time  `json:"dueAt"`
	ExtendedDueAt *time.Time `json:"extendedDueAt"`
	CloseAt       *time.Time `json:"closeAt"`
	OutOfScope    bool       `json:"outOfScope"`
	Late          bool       `json:"late"`
	Versions      int        `json:"versions"`
	Score         *int       `json:"score"`
	CanReview     bool       `json:"canReview"`
	CanSubmit     *bool      `json:"canSubmit"`
	SubmitRefusal string     `json:"submitRefusal"`
	Submissions   []struct {
		Version int    `json:"version"`
		Kind    string `json:"kind"`
		Late    bool   `json:"late"`
		Text    string `json:"text"`
		Files   []struct {
			MediaID string `json:"mediaId"`
			Name    string `json:"name"`
			Scan    string `json:"scan"`
		} `json:"files"`
		Links []string `json:"links"`
	} `json:"submissions"`
	Can map[string]bool `json:"can"`
}

// task creates a task as as and answers its route.
func (e *workspaceEnv) task(as, body string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/tasks", body)
	wantStatus(e.t, as+" creates a task", got, fiber.StatusCreated, "")
	return e.ws(airlab) + "/tasks/" + decode[taskAnswer](e.t, got).ID
}

// published creates and publishes a task as the Team's Leader.
func (e *workspaceEnv) published(body string) string {
	e.t.Helper()
	route := e.task("leader", body)
	wantStatus(e.t, "publish", e.send("leader", fiber.MethodPost, route+"/publish", ""), fiber.StatusOK, "")
	return route
}

func (e *workspaceEnv) assignmentOf(route, who string) string {
	return route + "/assignments/" + e.people[who].String()
}

// upload sends a PDF as a team_submission Media as as.
func (e *workspaceEnv) upload(as string) rawResponse {
	e.t.Helper()
	pdf := make([]byte, 2048)
	copy(pdf, "%PDF-1.7\n")
	return e.uploadFile(as, "odev.pdf", pdf)
}

// uploadFile sends data under name as a team_submission Media as as.
func (e *workspaceEnv) uploadFile(as, name string, data []byte) rawResponse {
	e.t.Helper()
	return e.uploadPurpose(as, media.PurposeTeamSubmission, name, data)
}

func (e *workspaceEnv) uploadPurpose(as, purpose, name string, data []byte) rawResponse {
	e.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("purpose", purpose); err != nil {
		e.t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		e.t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequest(fiber.MethodPost, "/v1/media", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+e.token(as))
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return rawResponse{status: resp.StatusCode, body: raw}
}

func (e *workspaceEnv) uploaded(as string) string {
	e.t.Helper()
	got := e.upload(as)
	wantStatus(e.t, as+" uploads", got, fiber.StatusCreated, "")
	return decode[struct {
		ID string `json:"id"`
	}](e.t, got).ID
}

// scanClean finishes every waiting malware scan as clean.
func (e *workspaceEnv) scanClean() {
	e.t.Helper()
	ctx := context.Background()
	for {
		claim, found, err := e.mediaStore.ClaimNextScan(ctx, time.Now().UTC(), uuid.Nil, func(media.Media) time.Duration { return time.Minute })
		if err != nil {
			e.t.Fatal(err)
		}
		if !found {
			return
		}
		if done, err := e.mediaStore.MarkScanClean(ctx, claim, claim.Media.Key, time.Now().UTC()); err != nil || !done {
			e.t.Fatalf("scan clean: %v %v", done, err)
		}
	}
}

const fileTask = `{"title":"Hafta 3 ödevi","description":"CNN eğitimi","dueAt":"2026-12-08T20:59:00Z","submissionType":"file","maxScore":10}`

// Who may do what on a task (ADR 0096): a draft is its
// managers' (and DK's to read); publishing opens an assignment for every
// member of the scope (Leader groups aside); the table is the managers'
// and DK's whole, a Sub-team's Leader sees and reviews only their
// Sub-team's people; a member reads only their own; DK writes nothing; an
// outsider and a service account reach nothing.
func TestWorkspaceTaskAuthorization(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	for _, c := range []struct {
		as     string
		status int
	}{
		{"leader", fiber.StatusCreated}, {"yk", fiber.StatusCreated}, {"admin", fiber.StatusCreated},
		{"cvLeader", fiber.StatusForbidden}, {"member", fiber.StatusForbidden}, {"dk", fiber.StatusForbidden},
		{"outsider", fiber.StatusForbidden}, {"webLeader", fiber.StatusForbidden}, {"service", fiber.StatusForbidden},
	} {
		wantStatus(t, c.as+" creates a whole-Team task", e.send(c.as, fiber.MethodPost, e.ws(airlab)+"/tasks", fileTask), c.status, "")
	}
	cv := e.ids[airlab+"/CV"]
	cvTask := e.task("cvLeader", `{"title":"CV okuması","dueAt":"2026-12-08T20:59:00Z","submissionType":"link","scope":["`+cv+`"]}`)
	route := e.task("leader", fileTask)

	// A draft: its managers and DK read it, nobody else.
	for _, c := range []struct {
		as     string
		status int
	}{
		{"leader", fiber.StatusOK}, {"yk", fiber.StatusOK}, {"dk", fiber.StatusOK},
		{"member", fiber.StatusNotFound}, {"cvLeader", fiber.StatusNotFound}, {"cvMember", fiber.StatusNotFound}, {"outsider", fiber.StatusForbidden},
	} {
		wantStatus(t, c.as+" reads the draft", e.send(c.as, fiber.MethodGet, route, ""), c.status, "")
	}
	for _, as := range []string{"dk", "cvLeader", "member"} {
		got := e.send(as, fiber.MethodPost, route+"/publish", "")
		if got.status != fiber.StatusForbidden && got.status != fiber.StatusNotFound {
			t.Errorf("%s publishes: %d %s", as, got.status, got.body)
		}
	}
	published := e.send("leader", fiber.MethodPost, route+"/publish", "")
	wantStatus(t, "publish", published, fiber.StatusOK, "")
	pt := decode[taskAnswer](t, published)
	// The members of AIRLAB and its Sub-teams, DK among NLP's; the
	// Leaders only in Leader groups have none.
	if pt.Status != "published" || pt.Counts["total"] != 4 || pt.Counts["assigned"] != 4 || pt.SeasonID == nil {
		t.Fatalf("published %s", published.body)
	}
	wantStatus(t, "publish again", e.send("leader", fiber.MethodPost, route+"/publish", ""), fiber.StatusConflict, workspace.CodeTaskNotDraft)
	wantStatus(t, "a draft-only field", e.send("leader", fiber.MethodPatch, route, `{"submissionType":"text"}`), fiber.StatusConflict, workspace.CodeTaskNotEditable)

	// Each member reads the task with their own assignment.
	for _, as := range []string{"member", "cvMember", "nlpMember", "dk"} {
		got := e.send(as, fiber.MethodGet, route, "")
		wantStatus(t, as+" reads", got, fiber.StatusOK, "")
		if a := decode[taskAnswer](t, got); a.Mine == nil || a.Mine.State != workspace.StateAssigned || a.Can["manage"] {
			t.Errorf("%s reads %s", as, got.body)
		}
	}
	// The table.
	table := func(as string) []assignmentJSON {
		t.Helper()
		got := e.send(as, fiber.MethodGet, route+"/assignments", "")
		wantStatus(t, as+" reads the table", got, fiber.StatusOK, "")
		return decode[[]assignmentJSON](t, got)
	}
	if rows := table("leader"); len(rows) != 4 || !rows[0].CanReview {
		t.Fatalf("leader's table %+v", rows)
	}
	if rows := table("dk"); len(rows) != 4 || rows[0].CanReview {
		t.Fatalf("dk's table %+v", rows)
	}
	if rows := table("cvLeader"); len(rows) != 1 || rows[0].FirstName != "cvMember" || !rows[0].CanReview {
		t.Fatalf("cvLeader's table %+v", rows)
	}
	for _, as := range []string{"member", "nlpMember"} {
		wantStatus(t, as+" reads the table", e.send(as, fiber.MethodGet, route+"/assignments", ""), fiber.StatusForbidden, "")
	}
	// Another member's assignment is nobody's but theirs and their
	// reviewers'.
	wantStatus(t, "member reads cvMember's", e.send("member", fiber.MethodGet, e.assignmentOf(route, "cvMember"), ""), fiber.StatusNotFound, "")
	wantStatus(t, "cvLeader reads nlpMember's", e.send("cvLeader", fiber.MethodGet, e.assignmentOf(route, "nlpMember"), ""), fiber.StatusNotFound, "")
	wantStatus(t, "dk reads cvMember's", e.send("dk", fiber.MethodGet, e.assignmentOf(route, "cvMember"), ""), fiber.StatusOK, "")

	// cvMember submits "Tamamladım"-like text? No: a file task takes files.
	wantStatus(t, "a link for a file task", e.send("cvMember", fiber.MethodPost, route+"/submission", `{"links":["https://github.com/x/y"]}`), fiber.StatusBadRequest, "workspace_invalid")
	file := e.uploaded("cvMember")
	wantStatus(t, "cvMember submits", e.send("cvMember", fiber.MethodPost, route+"/submission", `{"files":["`+file+`"],"text":"notlar"}`), fiber.StatusCreated, "")

	// Reviews: the Sub-team's Leader reviews their own Sub-team's people
	// only; DK and members review nobody; a score is within the maximum.
	review := `{"version":1,"decision":"return","comment":"Grafikleri ekle"}`
	wantStatus(t, "dk reviews", e.send("dk", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review", review), fiber.StatusForbidden, "")
	wantStatus(t, "member reviews", e.send("member", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review", review), fiber.StatusNotFound, "")
	wantStatus(t, "cvLeader reviews nlpMember", e.send("cvLeader", fiber.MethodPost, e.assignmentOf(route, "nlpMember")+"/review", review), fiber.StatusNotFound, "")
	wantStatus(t, "review of no submission", e.send("leader", fiber.MethodPost, e.assignmentOf(route, "nlpMember")+"/review", review), fiber.StatusConflict, workspace.CodeNotSubmitted)
	wantStatus(t, "score above the maximum", e.send("cvLeader", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review",
		`{"version":1,"decision":"accept","score":11}`), fiber.StatusBadRequest, "workspace_invalid")
	got := e.send("cvLeader", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review", review)
	wantStatus(t, "cvLeader returns cvMember's", got, fiber.StatusOK, "")
	if a := decode[assignmentJSON](t, got); a.Status != "returned" || a.State != workspace.StateReturned {
		t.Fatalf("returned %s", got.body)
	}

	// The conversation: the person and their reviewers write; DK reads.
	comments := e.assignmentOf(route, "cvMember") + "/comments"
	e.now = e.now.Add(time.Minute)
	wantStatus(t, "cvMember writes", e.send("cvMember", fiber.MethodPost, comments, `{"body":"Tamam, ekliyorum"}`), fiber.StatusCreated, "")
	wantStatus(t, "dk writes", e.send("dk", fiber.MethodPost, comments, `{"body":"x"}`), fiber.StatusForbidden, "")
	wantStatus(t, "nlpMember reads", e.send("nlpMember", fiber.MethodGet, comments, ""), fiber.StatusNotFound, "")
	got = e.send("dk", fiber.MethodGet, comments, "")
	wantStatus(t, "dk reads", got, fiber.StatusOK, "")
	thread := decode[[]struct {
		FirstName string  `json:"firstName"`
		Body      string  `json:"body"`
		Decision  *string `json:"decision"`
	}](t, got)
	if len(thread) != 2 || thread[0].Decision == nil || *thread[0].Decision != "return" || thread[0].FirstName != "cvLeader" || thread[1].Body != "Tamam, ekliyorum" {
		t.Fatalf("thread %s", got.body)
	}

	// The CV task is the CV Leader's; NLP sees nothing of it.
	wantStatus(t, "cvLeader publishes", e.send("cvLeader", fiber.MethodPost, cvTask+"/publish", ""), fiber.StatusOK, "")
	wantStatus(t, "nlpMember reads the CV task", e.send("nlpMember", fiber.MethodGet, cvTask, ""), fiber.StatusNotFound, "")
	wantStatus(t, "nlpMember submits to it", e.send("nlpMember", fiber.MethodPost, cvTask+"/submission", `{"links":["https://github.com/x/y"]}`), fiber.StatusNotFound, "")
	list := func(as string) int {
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/tasks", "")
		wantStatus(t, as+" lists", got, fiber.StatusOK, "")
		return len(decode[[]taskAnswer](t, got))
	}
	if n := list("nlpMember"); n != 1 {
		t.Errorf("nlpMember lists %d tasks, want 1", n)
	}
	if n := list("cvMember"); n != 2 {
		t.Errorf("cvMember lists %d tasks, want 2", n)
	}
	// Drafts: the three Leaders' and Privileged's tasks of the start.
	if n := list("leader"); n != 5 {
		t.Errorf("leader lists %d tasks, want 5", n)
	}
	wantStatus(t, "service lists", e.send("service", fiber.MethodGet, e.ws(airlab)+"/tasks", ""), fiber.StatusForbidden, "")
}

// A task reaches nothing through another Team's path: 404 for that Team's
// readers (Privileged too), 403 for a person who does not read that
// Team's workspace; nothing the requests asked for happens.
func TestWorkspaceTasksStayInTheirTeam(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "on")
	route := e.published(fileTask)
	id := route[strings.LastIndex(route, "/")+1:]
	through := e.ws("/UYELER/ARGE/WEBLAB") + "/tasks/" + id
	member := e.people["member"].String()
	requests := []struct{ method, path, body string }{
		{fiber.MethodGet, through, ""},
		{fiber.MethodPatch, through, `{"title":"X"}`},
		{fiber.MethodPost, through + "/archive", ""},
		{fiber.MethodPost, through + "/extensions", `{"dueAt":"2026-12-20T20:00:00Z"}`},
		{fiber.MethodPost, through + "/submission", `{"links":["https://x.test"]}`},
		{fiber.MethodGet, through + "/assignments", ""},
		{fiber.MethodGet, through + "/assignments/" + member, ""},
		{fiber.MethodPatch, through + "/assignments/" + member, `{"excused":true}`},
		{fiber.MethodPost, through + "/assignments/" + member + "/review", `{"version":1,"decision":"accept"}`},
		{fiber.MethodGet, through + "/assignments/" + member + "/comments", ""},
		{fiber.MethodPost, through + "/assignments/" + member + "/comments", `{"body":"x"}`},
		{fiber.MethodPost, through + "/assignments/" + member + "/files/" + uuid.NewString() + "/link", ""},
	}
	for _, as := range []string{"webLeader", "outsider", "yk", "admin", "dk"} {
		for _, r := range requests {
			wantStatus(t, as+" "+r.method+" "+r.path, e.send(as, r.method, r.path, r.body), fiber.StatusNotFound, "")
		}
	}
	for _, as := range []string{"leader", "member"} {
		for _, r := range requests {
			wantStatus(t, as+" "+r.method+" "+r.path, e.send(as, r.method, r.path, r.body), fiber.StatusForbidden, "")
		}
	}
	got := e.send("leader", fiber.MethodGet, route, "")
	if a := decode[taskAnswer](t, got); a.Title != "Hafta 3 ödevi" || a.Counts["assigned"] != 4 {
		t.Fatalf("the task after the other Team's requests %s", got.body)
	}
}

// Submission files are private Media the person uploaded for the task:
// another person's file, or one linked to another task, is refused alike
// (file_invalid); a read link waits for the scan; once clean the person,
// their reviewers and DK get one, each written to the access log, and
// nobody else; with the workspace off nobody uploads one.
func TestWorkspaceTaskFiles(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.published(fileTask)
	other := e.published(`{"title":"Başka ödev","dueAt":"2026-12-09T20:59:00Z","submissionType":"file"}`)

	theirs := e.uploaded("nlpMember")
	mine := e.uploaded("cvMember")
	wantStatus(t, "another person's file", e.send("cvMember", fiber.MethodPost, route+"/submission", `{"files":["`+theirs+`"]}`),
		fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid)
	wantStatus(t, "no such file", e.send("cvMember", fiber.MethodPost, route+"/submission", `{"files":["`+uuid.NewString()+`"]}`),
		fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid)
	got := e.send("cvMember", fiber.MethodPost, route+"/submission", `{"files":["`+mine+`"]}`)
	wantStatus(t, "cvMember submits", got, fiber.StatusCreated, "")
	if a := decode[assignmentJSON](t, got); a.Versions != 1 || len(a.Submissions) != 1 || len(a.Submissions[0].Files) != 1 ||
		a.Submissions[0].Files[0].Scan != workspace.ScanPending || a.Submissions[0].Files[0].Name != "odev.pdf" {
		t.Fatalf("submitted %s", got.body)
	}
	wantStatus(t, "the same file for another task", e.send("cvMember", fiber.MethodPost, other+"/submission", `{"files":["`+mine+`"]}`),
		fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid)
	// A second version may keep the file.
	wantStatus(t, "version 2", e.send("cvMember", fiber.MethodPost, route+"/submission", `{"files":["`+mine+`"],"text":"düzeltilmiş"}`),
		fiber.StatusCreated, "")

	link := func(as, who, mediaID string) rawResponse {
		return e.send(as, fiber.MethodPost, e.assignmentOf(route, who)+"/files/"+mediaID+"/link", "")
	}
	wantStatus(t, "a link while scanning", link("cvMember", "cvMember", mine), fiber.StatusConflict, "media_scanning")
	e.scanClean()
	for _, as := range []string{"cvMember", "leader", "cvLeader", "dk"} {
		got := link(as, "cvMember", mine)
		wantStatus(t, as+"'s link", got, fiber.StatusCreated, "")
		if l := decode[media.ReadLink](t, got); !strings.Contains(l.URL, "/v1/media/"+mine+"/content?token=") {
			t.Fatalf("%s's link %s", as, got.body)
		}
	}
	for _, as := range []string{"nlpMember", "member"} {
		wantStatus(t, as+"'s link", link(as, "cvMember", mine), fiber.StatusNotFound, "")
	}
	wantStatus(t, "a file of another assignment", link("leader", "nlpMember", mine), fiber.StatusNotFound, "")
	var logged int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM media_read_links WHERE media_id = $1`, mine).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 4 {
		t.Fatalf("%d read links in the access log, want 4", logged)
	}
	if got := decode[assignmentJSON](t, e.send("cvMember", fiber.MethodGet, e.assignmentOf(route, "cvMember"), "")); len(got.Submissions) != 2 ||
		got.Submissions[0].Version != 2 || got.Submissions[0].Files[0].Scan != workspace.ScanClean || got.Submissions[0].Text != "düzeltilmiş" {
		t.Fatalf("cvMember's versions %+v", got.Submissions)
	}

	off := newWorkspaceEnv(t, "")
	wantStatus(t, "an upload with the workspace off", off.upload("member"), fiber.StatusForbidden, "purpose_forbidden")
	wantStatus(t, "a service account's upload", e.upload("service"), fiber.StatusForbidden, "purpose_forbidden")
}

// Due, late, missing and the close (ADR 0096): before the due a
// submission is on time, after it late (frozen); without one it reads
// missing; past the close nobody submits but whose own due, after an
// extension, is later; the extension to everyone who has not submitted
// moves their due at once; an excused person submits nothing; an accepted
// submission takes no new version.
func TestWorkspaceTaskDueAndClose(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.published(`{"title":"Sunum","dueAt":"2026-12-02T09:00:00Z","closeAt":"2026-12-03T09:00:00Z","submissionType":"none"}`)
	done := `{"text":"Tamamladım"}`
	wantStatus(t, "member on time", e.send("member", fiber.MethodPost, route+"/submission", done), fiber.StatusCreated, "")

	state := func(who string) assignmentJSON {
		t.Helper()
		got := e.send("leader", fiber.MethodGet, e.assignmentOf(route, who), "")
		wantStatus(t, who+"'s assignment", got, fiber.StatusOK, "")
		return decode[assignmentJSON](t, got)
	}
	// A day on: past the due, before the close.
	e.now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if a := state("member"); a.State != workspace.StateSubmitted || a.Late {
		t.Fatalf("member on time reads %+v", a)
	}
	if a := state("cvMember"); a.State != workspace.StateMissing {
		t.Fatalf("cvMember without a submission reads %s", a.State)
	}
	wantStatus(t, "cvMember late", e.send("cvMember", fiber.MethodPost, route+"/submission", done), fiber.StatusCreated, "")
	if a := state("cvMember"); a.State != workspace.StateLate || !a.Late {
		t.Fatalf("cvMember late reads %+v", a)
	}
	// nlpMember gets their own due; DK is excused.
	got := e.send("leader", fiber.MethodPatch, e.assignmentOf(route, "nlpMember"), `{"dueAt":"2026-12-05T09:00:00Z"}`)
	wantStatus(t, "nlpMember's extension", got, fiber.StatusOK, "")
	if a := decode[assignmentJSON](t, got); a.ExtendedDueAt == nil || a.State != workspace.StateAssigned || a.CloseAt == nil ||
		!a.CloseAt.Equal(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("extended %s", got.body)
	}
	wantStatus(t, "dk excused", e.send("leader", fiber.MethodPatch, e.assignmentOf(route, "dk"), `{"excused":true}`), fiber.StatusOK, "")
	wantStatus(t, "dk submits", e.send("dk", fiber.MethodPost, route+"/submission", done), fiber.StatusConflict, workspace.CodeAssignmentExcused)
	wantStatus(t, "dk excuses", e.send("dk", fiber.MethodPatch, e.assignmentOf(route, "member"), `{"excused":true}`), fiber.StatusForbidden, "")

	// Past the close: the task's due people are closed out; nlpMember's
	// own due still stands.
	e.now = time.Date(2026, 12, 3, 9, 1, 0, 0, time.UTC)
	wantStatus(t, "member's new version past the close", e.send("member", fiber.MethodPost, route+"/submission", done), fiber.StatusConflict, workspace.CodeSubmissionClosed)
	wantStatus(t, "nlpMember within their own due", e.send("nlpMember", fiber.MethodPost, route+"/submission", done), fiber.StatusCreated, "")
	if a := state("nlpMember"); a.State != workspace.StateSubmitted || a.Late {
		t.Fatalf("nlpMember reads %+v", a)
	}

	// The extension to everyone who has not submitted.
	other := e.task("leader", `{"title":"Okuma","dueAt":"2026-12-04T09:00:00Z","submissionType":"text"}`)
	wantStatus(t, "publish", e.send("leader", fiber.MethodPost, other+"/publish", ""), fiber.StatusOK, "")
	wantStatus(t, "member's text", e.send("member", fiber.MethodPost, other+"/submission", `{"text":"Özet"}`), fiber.StatusCreated, "")
	wantStatus(t, "empty text", e.send("cvMember", fiber.MethodPost, other+"/submission", `{"text":"  "}`), fiber.StatusBadRequest, "workspace_invalid")
	wantStatus(t, "dk extends", e.send("dk", fiber.MethodPost, other+"/extensions", `{"dueAt":"2026-12-10T09:00:00Z"}`), fiber.StatusForbidden, "")
	wantStatus(t, "a past due", e.send("leader", fiber.MethodPost, other+"/extensions", `{"dueAt":"2026-12-01T09:00:00Z"}`), fiber.StatusBadRequest, "workspace_invalid")
	got = e.send("leader", fiber.MethodPost, other+"/extensions", `{"dueAt":"2026-12-10T09:00:00Z"}`)
	wantStatus(t, "extend", got, fiber.StatusOK, "")
	if x := decode[workspace.Extensions](t, got); x.Updated != 3 {
		t.Fatalf("extended %s, want 3 (all but member)", got.body)
	}
	if a := decode[assignmentJSON](t, e.send("leader", fiber.MethodGet, e.assignmentOf(other, "member"), "")); a.ExtendedDueAt != nil {
		t.Fatalf("member, who submitted, got the extension: %+v", a)
	}

	// Accepted: no new version.
	wantStatus(t, "accept", e.send("leader", fiber.MethodPost, e.assignmentOf(other, "member")+"/review", `{"version":1,"decision":"accept","comment":"Güzel"}`), fiber.StatusOK, "")
	wantStatus(t, "after acceptance", e.send("member", fiber.MethodPost, other+"/submission", `{"text":"Ek"}`), fiber.StatusConflict, workspace.CodeAssignmentAccepted)
	wantStatus(t, "a score without a maximum", e.send("leader", fiber.MethodPost, e.assignmentOf(other, "member")+"/review", `{"version":1,"decision":"accept","score":3}`), fiber.StatusBadRequest, "workspace_invalid")

	// "İşlerim": the open assignments by the person's own due.
	type work struct {
		Tasks []struct {
			Title      string         `json:"title"`
			Assignment assignmentJSON `json:"assignment"`
		} `json:"tasks"`
	}
	w := decode[work](t, e.send("nlpMember", fiber.MethodGet, "/v1/users/me/work", ""))
	if len(w.Tasks) != 2 || w.Tasks[0].Title != "Sunum" || w.Tasks[1].Title != "Okuma" || w.Tasks[1].Assignment.State != workspace.StateAssigned {
		t.Fatalf("nlpMember's work %+v", w.Tasks)
	}
	if w := decode[work](t, e.send("member", fiber.MethodGet, "/v1/users/me/work", "")); len(w.Tasks) != 1 || w.Tasks[0].Title != "Sunum" {
		t.Fatalf("member's work %+v (the accepted one is no open work)", w.Tasks)
	}
}

// The scope after publishing: who joins before the due gets an assignment
// (on their first read, and from the job); who leaves keeps theirs, out of
// the scope; nobody is added past the due. Archive keeps the task and
// takes no submission; restore brings it back.
func TestWorkspaceTaskScopeChangesAndArchive(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	ctx := context.Background()
	route := e.published(`{"title":"Ödev","dueAt":"2026-12-08T20:59:00Z","submissionType":"link"}`)
	// outsider joins CV: the job opens theirs; cvMember leaves CV for the
	// webLeader's Team only.
	if err := e.dir.AddMember(ctx, e.ids[airlab+"/CV"], e.people["outsider"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.RemoveMember(ctx, e.ids[airlab+"/CV"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.AddMember(ctx, e.ids[airlab], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.RemoveMember(ctx, e.ids[airlab+"/NLP"], e.people["nlpMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	e.svc.RunOnce(ctx)
	rows := map[string]assignmentJSON{}
	for _, r := range decode[[]assignmentJSON](t, e.send("leader", fiber.MethodGet, route+"/assignments", "")) {
		rows[r.FirstName] = r
	}
	if len(rows) != 5 || rows["outsider"].OutOfScope || rows["cvMember"].OutOfScope || !rows["nlpMember"].OutOfScope {
		t.Fatalf("after the job %+v", rows)
	}
	got := e.send("leader", fiber.MethodGet, route, "")
	if a := decode[taskAnswer](t, got); a.Counts["total"] != 4 || a.Counts["outOfScope"] != 1 {
		t.Fatalf("counts %s", got.body)
	}
	// nlpMember is in no Team now: no workspace.
	wantStatus(t, "nlpMember reads", e.send("nlpMember", fiber.MethodGet, route, ""), fiber.StatusForbidden, "")

	// Archive: kept, read by its readers, no submission; restored, again.
	wantStatus(t, "member archives", e.send("member", fiber.MethodPost, route+"/archive", ""), fiber.StatusForbidden, "")
	wantStatus(t, "archive", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusOK, "")
	wantStatus(t, "archive again", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusConflict, workspace.CodeTaskArchived)
	wantStatus(t, "submit to an archived task", e.send("member", fiber.MethodPost, route+"/submission", `{"links":["https://x.test/a"]}`),
		fiber.StatusConflict, workspace.CodeTaskNotOpen)
	if n := len(decode[[]taskAnswer](t, e.send("member", fiber.MethodGet, e.ws(airlab)+"/tasks", ""))); n != 0 {
		t.Fatalf("member lists %d tasks with the one archived", n)
	}
	if n := len(decode[[]taskAnswer](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/tasks?archived=true", ""))); n != 1 {
		t.Fatalf("leader lists %d tasks with archived=true", n)
	}
	wantStatus(t, "restore", e.send("leader", fiber.MethodPost, route+"/restore", ""), fiber.StatusOK, "")
	wantStatus(t, "restore again", e.send("leader", fiber.MethodPost, route+"/restore", ""), fiber.StatusConflict, workspace.CodeTaskNotArchived)
	wantStatus(t, "submit again", e.send("member", fiber.MethodPost, route+"/submission", `{"links":["https://x.test/a"]}`), fiber.StatusCreated, "")

	// Past the due, a newcomer gets nothing.
	if err := e.dir.AddMember(ctx, e.ids[airlab], e.people["webLeader"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	e.now = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	e.svc.RunOnce(ctx)
	got = e.send("webLeader", fiber.MethodGet, route, "")
	wantStatus(t, "webLeader reads", got, fiber.StatusOK, "")
	if a := decode[taskAnswer](t, got); a.Mine != nil {
		t.Fatalf("a newcomer past the due got an assignment: %s", got.body)
	}
	wantStatus(t, "webLeader submits", e.send("webLeader", fiber.MethodPost, route+"/submission", `{"links":["https://x.test/b"]}`),
		fiber.StatusForbidden, workspace.CodeNotAssigned)
	if n := len(decode[[]assignmentJSON](t, e.send("leader", fiber.MethodGet, route+"/assignments", ""))); n != 5 {
		t.Fatalf("%d assignments past the due, want 5", n)
	}

	// Named people: only them, inside the scope.
	wantStatus(t, "an outsider named", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/tasks",
		`{"title":"Kişiye","dueAt":"2026-12-20T09:00:00Z","submissionType":"none","people":["`+uuid.NewString()+`"]}`), fiber.StatusBadRequest, workspace.CodePeopleInvalid)
	named := e.task("leader", `{"title":"Kişiye","dueAt":"2026-12-20T09:00:00Z","submissionType":"none","people":["`+e.people["leader"].String()+`","`+e.people["member"].String()+`"]}`)
	got = e.send("leader", fiber.MethodPost, named+"/publish", "")
	wantStatus(t, "publish the named task", got, fiber.StatusOK, "")
	if a := decode[taskAnswer](t, got); a.Counts["total"] != 2 || len(a.People) != 2 {
		t.Fatalf("named task %s", got.body)
	}
	wantStatus(t, "cvMember reads the named task", e.send("cvMember", fiber.MethodGet, named, ""), fiber.StatusNotFound, "")
	if a := decode[taskAnswer](t, e.send("member", fiber.MethodGet, named, "")); a.Mine == nil || len(a.People) != 0 {
		t.Fatalf("member reads the named task %+v", a)
	}
}

// An extension only moves a person's due forward: the extension to
// everyone who has not submitted leaves a later own due alone and must be
// after the task's due; one person's must be ahead and not before the
// task's; a task's due moved later than a person's own leaves nobody
// behind (the person's due is the later of the two).
func TestWorkspaceTaskExtensionsOnlyMoveForward(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.published(`{"title":"Ödev","dueAt":"2026-12-02T09:00:00Z","closeAt":"2026-12-03T09:00:00Z","submissionType":"none"}`)
	due := func(who string) assignmentJSON {
		t.Helper()
		got := e.send("leader", fiber.MethodGet, e.assignmentOf(route, who), "")
		wantStatus(t, who+"'s assignment", got, fiber.StatusOK, "")
		return decode[assignmentJSON](t, got)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ name, body string }{
		{"a past one", `{"dueAt":"2026-12-01T08:00:00Z"}`},
		{"before the task's", `{"dueAt":"2026-12-01T20:00:00Z"}`},
	} {
		wantStatus(t, "nlpMember's own due "+c.name, e.send("leader", fiber.MethodPatch, e.assignmentOf(route, "nlpMember"), c.body), fiber.StatusBadRequest, "workspace_invalid")
	}
	wantStatus(t, "nlpMember's own due", e.send("leader", fiber.MethodPatch, e.assignmentOf(route, "nlpMember"), `{"dueAt":"2026-12-06T09:00:00Z"}`), fiber.StatusOK, "")
	wantStatus(t, "everyone's before the task's", e.send("leader", fiber.MethodPost, route+"/extensions", `{"dueAt":"2026-12-01T20:00:00Z"}`), fiber.StatusBadRequest, "workspace_invalid")
	got := e.send("leader", fiber.MethodPost, route+"/extensions", `{"dueAt":"2026-12-04T09:00:00Z"}`)
	wantStatus(t, "everyone's", got, fiber.StatusOK, "")
	if x := decode[workspace.Extensions](t, got); x.Updated != 3 {
		t.Fatalf("extended %s, want 3: nlpMember's own later due stays", got.body)
	}
	if a := due("nlpMember"); !a.DueAt.Equal(at("2026-12-06T09:00:00Z")) || !a.CloseAt.Equal(at("2026-12-06T09:00:00Z")) {
		t.Fatalf("nlpMember after everyone's extension %+v", a)
	}
	if a := due("member"); !a.DueAt.Equal(at("2026-12-04T09:00:00Z")) {
		t.Fatalf("member after everyone's extension %+v", a)
	}
	// The task's due moves past both: nobody stays behind.
	wantStatus(t, "move the task", e.send("leader", fiber.MethodPatch, route, `{"dueAt":"2026-12-10T09:00:00Z","closeAt":"2026-12-11T09:00:00Z"}`), fiber.StatusOK, "")
	for _, who := range []string{"nlpMember", "member"} {
		if a := due(who); !a.DueAt.Equal(at("2026-12-10T09:00:00Z")) || !a.CloseAt.Equal(at("2026-12-11T09:00:00Z")) {
			t.Fatalf("%s after the task moved %+v", who, a)
		}
	}
}

// A review names the version it was given on: a newer one is 409
// submission_changed, none 400. A return may extend the person's due
// in the same step; an accept may not. An excuse forgets the
// review.
func TestWorkspaceTaskReviewNamesTheVersion(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.published(`{"title":"Okuma","dueAt":"2026-12-02T09:00:00Z","closeAt":"2026-12-02T10:00:00Z","submissionType":"text","maxScore":5}`)
	wantStatus(t, "v1", e.send("member", fiber.MethodPost, route+"/submission", `{"text":"İlk"}`), fiber.StatusCreated, "")
	wantStatus(t, "v2", e.send("member", fiber.MethodPost, route+"/submission", `{"text":"İkinci"}`), fiber.StatusCreated, "")
	review := e.assignmentOf(route, "member") + "/review"
	wantStatus(t, "no version", e.send("leader", fiber.MethodPost, review, `{"decision":"accept"}`), fiber.StatusBadRequest, "workspace_invalid")
	wantStatus(t, "an old version", e.send("leader", fiber.MethodPost, review, `{"version":1,"decision":"accept"}`), fiber.StatusConflict, workspace.CodeSubmissionChanged)
	wantStatus(t, "accept with a due", e.send("leader", fiber.MethodPost, review, `{"version":2,"decision":"accept","dueAt":"2026-12-05T09:00:00Z"}`), fiber.StatusBadRequest, "workspace_invalid")
	// Past the close, a return with a new due lets the person send again.
	e.now = time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)
	got := e.send("leader", fiber.MethodPost, review, `{"version":2,"decision":"return","comment":"Kaynak ekle","score":2,"dueAt":"2026-12-05T09:00:00Z"}`)
	wantStatus(t, "return with a due", got, fiber.StatusOK, "")
	if a := decode[assignmentJSON](t, got); a.Status != "returned" || a.ExtendedDueAt == nil || a.Score == nil || *a.Score != 2 {
		t.Fatalf("returned %s", got.body)
	}
	got = e.send("member", fiber.MethodGet, route, "")
	if a := decode[taskAnswer](t, got); a.Mine == nil || a.Mine.CanSubmit == nil || !*a.Mine.CanSubmit {
		t.Fatalf("member after the return %s", got.body)
	}
	wantStatus(t, "v3", e.send("member", fiber.MethodPost, route+"/submission", `{"text":"Üçüncü"}`), fiber.StatusCreated, "")
	// Excused: the review goes with the score.
	got = e.send("leader", fiber.MethodPatch, e.assignmentOf(route, "member"), `{"excused":true}`)
	wantStatus(t, "excuse", got, fiber.StatusOK, "")
	if a := decode[struct {
		assignmentJSON
		ReviewedBy *string `json:"reviewedBy"`
		ReviewedAt *string `json:"reviewedAt"`
	}](t, got); a.ReviewedBy != nil || a.ReviewedAt != nil || a.Score != nil {
		t.Fatalf("excused %s", got.body)
	}
	got = e.send("member", fiber.MethodGet, route, "")
	if a := decode[taskAnswer](t, got); a.Mine == nil || a.Mine.CanSubmit == nil || *a.Mine.CanSubmit || a.Mine.SubmitRefusal != workspace.CodeAssignmentExcused {
		t.Fatalf("member excused %s", got.body)
	}
}

// Who left the task's scope submits nothing (ADR 0096): 403
// not_in_scope, and canSubmit says so. A task for named people is no
// Sub-team Leader's whose Sub-teams hold none of them. Account
// erasure under way: nobody being erased gets an assignment or an
// attendance row, at the close, by a check-in or a manager's mark (409
// not_expected), and a row from before is not changed; the list awaits
// them nowhere (no pending line).
func TestWorkspaceTaskScopeAndErasure(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	ctx := context.Background()
	cv := e.ids[airlab+"/CV"]
	route := e.published(`{"title":"CV ödevi","dueAt":"2026-12-08T20:59:00Z","submissionType":"none","scope":["` + cv + `"]}`)
	if err := e.dir.RemoveMember(ctx, cv, e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.AddMember(ctx, e.ids[airlab], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	got := e.send("cvMember", fiber.MethodGet, route, "")
	wantStatus(t, "cvMember reads their task", got, fiber.StatusOK, "")
	if a := decode[taskAnswer](t, got); a.Mine == nil || a.Mine.CanSubmit == nil || *a.Mine.CanSubmit || a.Mine.SubmitRefusal != workspace.CodeNotInScope {
		t.Fatalf("cvMember out of the scope %s", got.body)
	}
	wantStatus(t, "cvMember submits", e.send("cvMember", fiber.MethodPost, route+"/submission", `{}`), fiber.StatusForbidden, workspace.CodeNotInScope)
	type work struct {
		Tasks []struct {
			Assignment assignmentJSON `json:"assignment"`
		} `json:"tasks"`
	}
	if w := decode[work](t, e.send("cvMember", fiber.MethodGet, "/v1/users/me/work", "")); len(w.Tasks) != 1 || w.Tasks[0].Assignment.CanSubmit == nil ||
		*w.Tasks[0].Assignment.CanSubmit || w.Tasks[0].Assignment.SubmitRefusal != workspace.CodeNotInScope {
		t.Fatalf("cvMember's work %+v", w.Tasks)
	}

	// A task for NLP's person alone: the CV Leader has nobody of it.
	named := e.task("leader", `{"title":"Kişiye","dueAt":"2026-12-08T20:59:00Z","submissionType":"none","people":["`+e.people["nlpMember"].String()+`"]}`)
	wantStatus(t, "publish", e.send("leader", fiber.MethodPost, named+"/publish", ""), fiber.StatusOK, "")
	wantStatus(t, "cvLeader reads it", e.send("cvLeader", fiber.MethodGet, named, ""), fiber.StatusNotFound, "")
	wantStatus(t, "cvLeader's table", e.send("cvLeader", fiber.MethodGet, named+"/assignments", ""), fiber.StatusNotFound, "")
	for _, task := range decode[[]taskAnswer](t, e.send("cvLeader", fiber.MethodGet, e.ws(airlab)+"/tasks", "")) {
		if task.Title == "Kişiye" {
			t.Fatalf("cvLeader lists the NLP person's task")
		}
	}

	// dk checks in at a meeting before asking for their account's erasure.
	before := e.meeting("leader", airlab, ninetyTen)
	wantStatus(t, "open before", e.send("leader", fiber.MethodPost, before+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "dk checks in", e.checkIn("dk", e.code(before)), fiber.StatusOK, "")

	// dk asks for their account's erasure: no new assignment, no row at a
	// meeting's close, a check-in or a manager's mark, and their row is not
	// changed.
	if _, err := user.NewPostgresStore(e.pool).RequestDeletion(ctx, e.people["dk"], nil); err != nil {
		t.Fatal(err)
	}
	mark := func(meeting string) rawResponse {
		return e.send("leader", fiber.MethodPut, meeting+"/attendance/"+e.people["dk"].String(), `{"status":"absent"}`)
	}
	wantStatus(t, "mark dk's row", mark(before), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	if st := e.statuses(before)["dk"]; st != "present" {
		t.Fatalf("dk's row after the mark %q", st)
	}
	wantStatus(t, "close before", e.send("leader", fiber.MethodPost, before+"/close", ""), fiber.StatusOK, "")
	whole := e.published(`{"title":"Herkese","dueAt":"2026-12-08T20:59:00Z","submissionType":"none"}`)
	for _, a := range decode[[]assignmentJSON](t, e.send("leader", fiber.MethodGet, whole+"/assignments", "")) {
		if a.UserID != nil && *a.UserID == e.people["dk"].String() {
			t.Fatalf("an assignment for an account being erased")
		}
	}
	meeting := e.meeting("leader", airlab, ninetyTen)
	if st, listed := e.statuses(meeting)["dk"]; listed {
		t.Fatalf("dk awaited at a scheduled meeting: %q", st)
	}
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, meeting+"/open", ""), fiber.StatusOK, "")
	if st, listed := e.statuses(meeting)["dk"]; listed {
		t.Fatalf("dk awaited at an open meeting: %q", st)
	}
	if st := e.statuses(meeting)["member"]; st != "pending" {
		t.Fatalf("member at the open meeting %q", st)
	}
	wantStatus(t, "dk checks in being erased", e.checkIn("dk", e.code(meeting)), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	wantStatus(t, "mark dk while open", mark(meeting), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, meeting+"/close", ""), fiber.StatusOK, "")
	wantStatus(t, "mark dk once closed", mark(meeting), fiber.StatusConflict, workspace.CodeAttendanceNotRecorded)
	var rows int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM team_meeting_attendance WHERE user_id = $1`, e.people["dk"]).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("dk's attendance rows %d %v; want the one before", rows, err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM team_meeting_attendance_changes WHERE user_id = $1`, e.people["dk"]).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("dk's attendance changes %d %v", rows, err)
	}
}

// A ZIP (a notebook inside) is a submission file; a bare notebook (JSON)
// is no file type of the purpose; a file the scan rejected gets no link
// (410 media_rejected).
func TestWorkspaceTaskZIPAndRejectedFiles(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	w, err := zw.Create("hafta3.ipynb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"cells":[],"metadata":{},"nbformat":4,"nbformat_minor":5}`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	got := e.uploadFile("member", "hafta3.zip", archive.Bytes())
	wantStatus(t, "a ZIP", got, fiber.StatusCreated, "")
	zipped := decode[struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}](t, got)
	if zipped.Type != "application/zip" {
		t.Fatalf("the ZIP %s", got.body)
	}
	wantStatus(t, "a bare notebook", e.uploadFile("member", "hafta3.ipynb", []byte(`{"cells":[],"nbformat":4}`)), fiber.StatusUnsupportedMediaType, "media_type_not_allowed")
	wantStatus(t, "a broken ZIP", e.uploadFile("member", "bozuk.zip", []byte("PK\x03\x04 not a zip at all")), fiber.StatusUnsupportedMediaType, "media_type_not_allowed")

	route := e.published(fileTask)
	wantStatus(t, "submit the ZIP", e.send("member", fiber.MethodPost, route+"/submission", `{"files":["`+zipped.ID+`"]}`), fiber.StatusCreated, "")
	ctx := context.Background()
	claim, found, err := e.mediaStore.ClaimNextScan(ctx, time.Now().UTC(), uuid.Nil, func(media.Media) time.Duration { return time.Minute })
	if err != nil || !found {
		t.Fatalf("claim %v %v", found, err)
	}
	if done, err := e.mediaStore.RejectScanned(ctx, claim, media.ScanInfected, "Eicar-Test-Signature", time.Now().UTC()); err != nil || !done {
		t.Fatalf("reject %v %v", done, err)
	}
	wantStatus(t, "the rejected file's link", e.send("member", fiber.MethodPost, e.assignmentOf(route, "member")+"/files/"+zipped.ID+"/link", ""),
		fiber.StatusGone, "media_rejected")
}

// With TEAM_WORKSPACE off, no task route is served.
func TestWorkspaceTasksOff(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "")
	task := e.ws(airlab) + "/tasks/" + uuid.NewString()
	member := e.people["member"].String()
	for _, r := range []struct{ method, path, body string }{
		{fiber.MethodGet, e.ws(airlab) + "/tasks", ""},
		{fiber.MethodPost, e.ws(airlab) + "/tasks", fileTask},
		{fiber.MethodGet, task, ""},
		{fiber.MethodPatch, task, `{"title":"X"}`},
		{fiber.MethodPost, task + "/publish", ""},
		{fiber.MethodPost, task + "/archive", ""},
		{fiber.MethodPost, task + "/restore", ""},
		{fiber.MethodPost, task + "/extensions", `{"dueAt":"2026-12-20T20:00:00Z"}`},
		{fiber.MethodPost, task + "/submission", `{}`},
		{fiber.MethodGet, task + "/assignments", ""},
		{fiber.MethodGet, task + "/assignments/" + member, ""},
		{fiber.MethodPatch, task + "/assignments/" + member, `{"excused":true}`},
		{fiber.MethodPost, task + "/assignments/" + member + "/review", `{"version":1,"decision":"accept"}`},
		{fiber.MethodGet, task + "/assignments/" + member + "/comments", ""},
		{fiber.MethodPost, task + "/assignments/" + member + "/comments", `{"body":"x"}`},
		{fiber.MethodPost, task + "/assignments/" + member + "/files/" + uuid.NewString() + "/link", ""},
	} {
		for _, as := range []string{"leader", "yk"} {
			wantStatus(t, as+" "+r.method+" "+r.path, e.send(as, r.method, r.path, r.body), fiber.StatusNotFound, "")
		}
	}
}
