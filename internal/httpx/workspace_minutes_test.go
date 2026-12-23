package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type personJSON struct {
	UserID    *string `json:"userId"`
	FirstName string  `json:"firstName"`
	Erased    bool    `json:"erased"`
	Removed   bool    `json:"removed"`
	Status    string  `json:"status"`
}

type minutesAnswer struct {
	MeetingID    string      `json:"meetingId"`
	State        string      `json:"state"`
	Version      int         `json:"version"`
	Notes        string      `json:"notes"`
	Decisions    []string    `json:"decisions"`
	Author       *personJSON `json:"author"`
	PublishedAt  *time.Time  `json:"publishedAt"`
	CorrectedAt  *time.Time  `json:"correctedAt"`
	CorrectedBy  *personJSON `json:"correctedBy"`
	Chair        *personJSON `json:"chair"`
	Participants struct {
		Counts map[string]int `json:"counts"`
		People []personJSON   `json:"people"`
	} `json:"participants"`
	ActionItems []struct {
		TaskID   string     `json:"taskId"`
		Title    string     `json:"title"`
		Assignee personJSON `json:"assignee"`
		Archived bool       `json:"archived"`
	} `json:"actionItems"`
	Can map[string]bool `json:"can"`
}

type foundJSON struct {
	MeetingID string `json:"meetingId"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Excerpt   string `json:"excerpt"`
}

// problemFields are a problem's extension members that say what to fix.
type problemFields struct {
	Field string `json:"field"`
	Param string `json:"param"`
	Max   int    `json:"max"`
}

// held creates a meeting an hour from now as as, for scope (the whole Team
// without one), and moves the clock into it.
func (e *workspaceEnv) held(as, title string, scope ...string) string {
	e.t.Helper()
	body, err := json.Marshal(map[string]any{"title": title, "startsAt": e.now.Add(time.Hour), "durationMinutes": 60, "scope": append([]string{}, scope...)})
	if err != nil {
		e.t.Fatal(err)
	}
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/meetings", string(body))
	wantStatus(e.t, as+" creates a meeting", got, fiber.StatusCreated, "")
	e.now = e.now.Add(65 * time.Minute)
	return e.ws(airlab) + "/meetings/" + decode[meetingAnswer](e.t, got).ID
}

func (e *workspaceEnv) minutes(as, meeting string) minutesAnswer {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, meeting+"/minutes", "")
	wantStatus(e.t, as+" reads the minutes", got, fiber.StatusOK, "")
	return decode[minutesAnswer](e.t, got)
}

// publish publishes the minutes as as, in the version as reads.
func (e *workspaceEnv) publish(as, meeting string) {
	e.t.Helper()
	wantStatus(e.t, as+" publishes", e.send(as, fiber.MethodPost, meeting+"/minutes/publish", version(e.minutes(as, meeting).Version)), fiber.StatusOK, "")
}

// version is a publication's body.
func version(n int) string { return fmt.Sprintf(`{"version":%d}`, n) }

// minutesText is a write's body.
func minutesText(version int, notes string) string {
	raw, _ := json.Marshal(map[string]any{"version": version, "notes": notes, "decisions": []string{}})
	return string(raw)
}

func (e *workspaceEnv) search(as, query string) []foundJSON {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/minutes"+query, "")
	wantStatus(e.t, as+" searches"+query, got, fiber.StatusOK, "")
	return decode[[]foundJSON](e.t, got)
}

// Who reads and writes a meeting's minutes: a draft, and whether there is
// one, is its managers' only; published, everyone's who reads the meeting.
func TestWorkspaceMinutesAccess(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv := e.held("cvLeader", "CV toplantısı", e.ids[airlab+"/CV"])
	draft := `{"version":0,"notes":"## Gündem\nVeri kümesi <b>seçildi</b>","decisions":["YOLO ile başlanacak","  "]}`

	readers := func(step string, managers, others int, code string) {
		t.Helper()
		for _, as := range []string{"cvLeader", "leader", "yk", "admin"} {
			wantStatus(t, step+": "+as, e.send(as, fiber.MethodGet, cv+"/minutes", ""), managers, "")
		}
		for _, as := range []string{"cvMember", "dk"} {
			wantStatus(t, step+": "+as, e.send(as, fiber.MethodGet, cv+"/minutes", ""), others, code)
		}
		for as, status := range map[string]int{
			"nlpMember": fiber.StatusNotFound, "member": fiber.StatusNotFound,
			"webLeader": fiber.StatusForbidden, "outsider": fiber.StatusForbidden, "service": fiber.StatusForbidden,
		} {
			wantStatus(t, step+": "+as, e.send(as, fiber.MethodGet, cv+"/minutes", ""), status, "")
		}
	}
	readers("no minutes", fiber.StatusOK, fiber.StatusNotFound, workspace.CodeMinutesNotPublished)
	if got := e.minutes("cvLeader", cv); got.State != "none" || got.Version != 0 || got.Author != nil || got.Decisions == nil {
		t.Fatalf("none: %+v", got)
	}
	none := e.send("cvMember", fiber.MethodGet, cv+"/minutes", "")

	for as, status := range map[string]int{
		"cvMember": fiber.StatusForbidden, "dk": fiber.StatusForbidden, "nlpMember": fiber.StatusNotFound,
		"webLeader": fiber.StatusForbidden, "outsider": fiber.StatusForbidden, "service": fiber.StatusForbidden,
	} {
		wantStatus(t, as+" writes", e.send(as, fiber.MethodPut, cv+"/minutes", draft), status, "")
		wantStatus(t, as+" publishes", e.send(as, fiber.MethodPost, cv+"/minutes/publish", version(1)), status, "")
		wantStatus(t, as+" makes an action item", e.send(as, fiber.MethodPost, cv+"/minutes/action-items", `{}`), status, "")
	}
	wantStatus(t, "cvLeader writes", e.send("cvLeader", fiber.MethodPut, cv+"/minutes", draft), fiber.StatusOK, "")
	readers("a draft", fiber.StatusOK, fiber.StatusNotFound, workspace.CodeMinutesNotPublished)
	if got := e.send("cvMember", fiber.MethodGet, cv+"/minutes", ""); string(got.body) != string(none.body) {
		t.Errorf("a draft shows: %s, before %s", got.body, none.body)
	}
	if got := e.send("cvMember", fiber.MethodGet, cv, ""); strings.Contains(string(got.body), "minutes") {
		t.Errorf("the meeting tells a member of the draft: %s", got.body)
	}

	wantStatus(t, "leader publishes", e.send("leader", fiber.MethodPost, cv+"/minutes/publish", version(1)), fiber.StatusOK, "")
	readers("published", fiber.StatusOK, fiber.StatusOK, "")
	got := e.minutes("cvMember", cv)
	if got.State != "published" || got.PublishedAt == nil || got.Notes != "## Gündem\nVeri kümesi <b>seçildi</b>" ||
		len(got.Decisions) != 1 || got.Decisions[0] != "YOLO ile başlanacak" || got.Author == nil || got.Author.FirstName != "cvLeader" || got.Can["manage"] {
		t.Fatalf("published: %+v", got)
	}
	if got := e.send("cvMember", fiber.MethodGet, cv, ""); !strings.Contains(string(got.body), `"minutesPublishedAt":"`) {
		t.Errorf("the meeting does not say the minutes are out: %s", got.body)
	}
	wantStatus(t, "publish again", e.send("cvLeader", fiber.MethodPost, cv+"/minutes/publish", version(1)), fiber.StatusConflict, workspace.CodeMinutesPublished)

	// Who leaves the Sub-team no longer reads them.
	if err := e.dir.RemoveMember(context.Background(), e.ids[airlab+"/CV"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.AddMember(context.Background(), e.ids[airlab+"/NLP"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	wantStatus(t, "a member who left", e.send("cvMember", fiber.MethodGet, cv+"/minutes", ""), fiber.StatusNotFound, "")

	off := newWorkspaceEnv(t, "off")
	for _, route := range []string{"/minutes", "/meetings/" + uuid.NewString() + "/minutes"} {
		wantStatus(t, "off: "+route, off.send("leader", fiber.MethodGet, off.ws(airlab)+route, ""), fiber.StatusNotFound, "")
	}
}

// The write replaces the text over the version it read: a rule broken says
// which field, and of two writers at once one is told to read again.
func TestWorkspaceMinutesWrite(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	body := minutesText
	ahead := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/meetings", `{"title":"Yarın","startsAt":"2026-12-02T15:00:00Z","durationMinutes":60}`)
	wantStatus(t, "a meeting ahead", ahead, fiber.StatusCreated, "")
	future := e.ws(airlab) + "/meetings/" + decode[meetingAnswer](t, ahead).ID
	wantStatus(t, "before it begins", e.send("leader", fiber.MethodPut, future+"/minutes", body(0, "x")), fiber.StatusConflict, workspace.CodeMeetingNotBegun)
	wantStatus(t, "an action item before it begins", e.send("leader", fiber.MethodPost, future+"/minutes/action-items",
		`{"title":"x","userId":"`+e.people["member"].String()+`","dueAt":"2026-12-09T15:00:00Z"}`), fiber.StatusConflict, workspace.CodeMeetingNotBegun)
	wantStatus(t, "cancel", e.send("leader", fiber.MethodPost, future+"/cancel", ""), fiber.StatusOK, "")
	wantStatus(t, "a cancelled one", e.send("leader", fiber.MethodPut, future+"/minutes", body(0, "x")), fiber.StatusConflict, workspace.CodeMeetingCancelled)

	m := e.held("leader", "Haftalık")
	many := make([]string, 51)
	for i := range many {
		many[i] = "karar"
	}
	tooMany, _ := json.Marshal(map[string]any{"version": 0, "notes": "", "decisions": many})
	for name, c := range map[string]struct {
		body, code string
		want       problemFields
	}{
		"no JSON":           {`{`, "invalid_body", problemFields{}},
		"an unknown field":  {`{"version":0,"notes":"","decisions":[],"html":"x"}`, "invalid_body", problemFields{}},
		"no version":        {`{"notes":"","decisions":[]}`, workspace.CodeFieldRequired, problemFields{Field: "version"}},
		"no notes":          {`{"version":0,"decisions":[]}`, workspace.CodeFieldRequired, problemFields{Field: "notes"}},
		"no decisions":      {`{"version":0,"notes":""}`, workspace.CodeFieldRequired, problemFields{Field: "decisions"}},
		"a negative one":    {body(-1, ""), workspace.CodeFieldInvalid, problemFields{Field: "version"}},
		"long notes":        {body(0, strings.Repeat("ş", 20001)), workspace.CodeFieldTooLong, problemFields{Field: "notes", Max: 20000}},
		"a long decision":   {`{"version":0,"notes":"","decisions":["` + strings.Repeat("a", 501) + `"]}`, workspace.CodeFieldTooLong, problemFields{Field: "decisions", Max: 500}},
		"too many of them":  {string(tooMany), workspace.CodeTooManyDecisions, problemFields{Field: "decisions", Max: 50}},
		"a version unknown": {body(3, "x"), "", problemFields{}},
	} {
		got := e.send("leader", fiber.MethodPut, m+"/minutes", c.body)
		if c.code == "" {
			wantStatus(t, name, got, fiber.StatusConflict, workspace.CodeMinutesChanged)
			continue
		}
		wantStatus(t, name, got, fiber.StatusBadRequest, c.code)
		if f := decode[problemFields](t, got); f != c.want {
			t.Errorf("%s: %+v, want %+v", name, f, c.want)
		}
	}
	for name, c := range map[string]struct {
		body, code, field string
	}{
		"no body": {"", "invalid_body", ""}, "no version": {`{}`, workspace.CodeFieldRequired, "version"}, "a negative version": {version(-1), workspace.CodeFieldInvalid, "version"},
	} {
		got := e.send("leader", fiber.MethodPost, m+"/minutes/publish", c.body)
		wantStatus(t, "publish with "+name, got, fiber.StatusBadRequest, c.code)
		if f := decode[problemFields](t, got); f.Field != c.field {
			t.Errorf("publish with %s: %+v", name, f)
		}
	}
	wantStatus(t, "publish none", e.send("leader", fiber.MethodPost, m+"/minutes/publish", version(0)), fiber.StatusConflict, workspace.CodeMinutesEmpty)
	wantStatus(t, "write nothing", e.send("leader", fiber.MethodPut, m+"/minutes", body(0, " ")), fiber.StatusOK, "")
	wantStatus(t, "publish nothing", e.send("leader", fiber.MethodPost, m+"/minutes/publish", version(1)), fiber.StatusConflict, workspace.CodeMinutesEmpty)

	const writers = 6
	statuses := make([]int, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		as := []string{"leader", "yk", "admin"}[i%3]
		token := e.token(as)
		go func() {
			defer wg.Done()
			d := &delegationEnv{t: t, app: e.app}
			statuses[i] = d.send(token, fiber.MethodPut, m+"/minutes", body(1, fmt.Sprintf("yazan %d", i))).status
		}()
	}
	wg.Wait()
	written := 0
	for i, status := range statuses {
		switch status {
		case fiber.StatusOK:
			written++
		case fiber.StatusConflict:
		default:
			t.Errorf("writer %d: %d", i, status)
		}
	}
	if got := e.minutes("leader", m); written != 1 || got.Version != 2 {
		t.Fatalf("%d of %d writers wrote, version %d", written, writers, got.Version)
	}
	// Published minutes still change, and stay published.
	// The correction shows, with who made it; a write that changes nothing is
	// none.
	e.publish("leader", m)
	published := e.minutes("member", m)
	if published.Version != 3 || published.CorrectedAt != nil || published.CorrectedBy != nil {
		t.Fatalf("published: %+v", published)
	}
	wantStatus(t, "write the same", e.send("leader", fiber.MethodPut, m+"/minutes", body(3, published.Notes)), fiber.StatusOK, "")
	if got := e.minutes("member", m); got.Version != 4 || got.CorrectedAt != nil || got.CorrectedBy != nil {
		t.Fatalf("the same text is a correction: %+v", got)
	}
	e.now = e.now.Add(time.Hour)
	wantStatus(t, "correct them", e.send("yk", fiber.MethodPut, m+"/minutes", body(4, "Düzeltildi\x00")), fiber.StatusOK, "")
	if got := e.minutes("member", m); got.Notes != "Düzeltildi" || got.State != "published" || got.Author.FirstName != "leader" ||
		got.CorrectedAt == nil || !got.CorrectedAt.Equal(e.now) || got.CorrectedBy == nil || got.CorrectedBy.FirstName != "yk" {
		t.Fatalf("corrected: %+v", got)
	}
}

// The participants are the attendance's: names for managers and Privileged
// readers, counts for a member.
func TestWorkspaceMinutesParticipants(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	m := e.held("leader", "Haftalık")
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, m+"/open", ""), fiber.StatusOK, "")
	for who, status := range map[string]string{"member": "present", "cvMember": "late", "nlpMember": "excused"} {
		wantStatus(t, "mark "+who, e.send("leader", fiber.MethodPut, m+"/attendance/"+e.people[who].String(), `{"status":"`+status+`"}`), fiber.StatusOK, "")
	}
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, m+"/close", ""), fiber.StatusOK, "")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, m+"/minutes", `{"version":0,"notes":"not","decisions":[]}`), fiber.StatusOK, "")
	e.publish("leader", m)
	for _, as := range []string{"leader", "yk", "dk"} {
		got := e.minutes(as, m).Participants
		if len(got.People) != 2 || got.People[0].FirstName != "cvMember" || got.People[0].Status != "late" || got.People[1].FirstName != "member" {
			t.Errorf("%s reads %+v", as, got.People)
		}
	}
	for _, as := range []string{"member", "cvLeader"} {
		raw := e.send(as, fiber.MethodGet, m+"/minutes", "")
		got := decode[minutesAnswer](t, raw).Participants
		if got.People != nil || got.Counts["present"] != 1 || got.Counts["late"] != 1 || got.Counts["excused"] != 1 {
			t.Errorf("%s reads %s", as, raw.body)
		}
		if strings.Contains(string(raw.body), e.people["cvMember"].String()) {
			t.Errorf("%s reads who came: %s", as, raw.body)
		}
	}
}

// An action item is a published task of its person in one step, linked to
// its meeting.
func TestWorkspaceMinutesActionItem(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	m := e.held("cvLeader", "CV toplantısı", e.ids[airlab+"/CV"])
	item := func(who, due string) string {
		return `{"title":"Sunucu kiralama fiyatı al","description":"En az üç teklif","userId":"` + e.people[who].String() + `","dueAt":"` + due + `"}`
	}
	const due = "2026-12-08T20:59:00Z"
	count := func() (n int) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM team_tasks`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, c := range map[string]struct{ body, field string }{
		"no title": {`{"userId":"` + e.people["cvMember"].String() + `","dueAt":"` + due + `","title":" "}`, "title"},
		"no one":   {`{"title":"x","dueAt":"` + due + `"}`, "userId"},
		"no due":   {`{"title":"x","userId":"` + e.people["cvMember"].String() + `"}`, "dueAt"},
	} {
		got := e.send("cvLeader", fiber.MethodPost, m+"/minutes/action-items", c.body)
		wantStatus(t, name, got, fiber.StatusBadRequest, workspace.CodeFieldRequired)
		if f := decode[problemFields](t, got); f.Field != c.field {
			t.Errorf("%s: %+v", name, f)
		}
	}
	wantStatus(t, "past", e.send("cvLeader", fiber.MethodPost, m+"/minutes/action-items", item("cvMember", "2026-12-01T09:00:00Z")),
		fiber.StatusConflict, workspace.CodeTaskDuePassed)
	for _, who := range []string{"nlpMember", "member", "outsider"} {
		wantStatus(t, "for "+who, e.send("cvLeader", fiber.MethodPost, m+"/minutes/action-items", item(who, due)), fiber.StatusBadRequest, workspace.CodePeopleInvalid)
	}
	// An account being erased is still in its Groups.
	users := user.NewPostgresStore(e.pool)
	if _, err := users.RequestDeletion(context.Background(), e.people["cvLeader"], nil); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "for an account being erased", e.send("leader", fiber.MethodPost, m+"/minutes/action-items", item("cvLeader", due)),
		fiber.StatusBadRequest, workspace.CodePeopleInvalid)
	if n := count(); n != 0 {
		t.Fatalf("%d tasks from refused action items", n)
	}

	created := e.send("leader", fiber.MethodPost, m+"/minutes/action-items", item("cvMember", due))
	wantStatus(t, "an action item", created, fiber.StatusCreated, "")
	type withSource struct {
		taskAnswer
		SourceMeeting *struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"sourceMeeting"`
	}
	task := decode[withSource](t, created)
	if task.Status != "published" || task.SubmissionType != "none" || task.Counts["total"] != 1 || len(task.People) != 1 || task.SeasonID == nil ||
		len(task.Scope) != 1 || task.SourceMeeting == nil || !strings.HasSuffix(m, task.SourceMeeting.ID) || task.SourceMeeting.Title != "CV toplantısı" {
		t.Fatalf("created %s", created.body)
	}
	route := e.ws(airlab) + "/tasks/" + task.ID
	listed := e.send("cvMember", fiber.MethodGet, e.ws(airlab)+"/tasks", "")
	wantStatus(t, "the person's tasks", listed, fiber.StatusOK, "")
	if got := decode[[]withSource](t, listed); len(got) != 1 || got[0].SourceMeeting == nil || got[0].SourceMeeting.Title != "CV toplantısı" || got[0].Mine == nil {
		t.Fatalf("listed %s", listed.body)
	}
	wantStatus(t, "nlpMember reads the task", e.send("nlpMember", fiber.MethodGet, route, ""), fiber.StatusNotFound, "")
	wantStatus(t, "Tamamladım", e.send("cvMember", fiber.MethodPost, route+"/submission", `{}`), fiber.StatusCreated, "")

	wantStatus(t, "write", e.send("leader", fiber.MethodPut, m+"/minutes", `{"version":0,"notes":"not","decisions":[]}`), fiber.StatusOK, "")
	e.publish("leader", m)
	if got := e.minutes("cvMember", m).ActionItems; len(got) != 1 || got[0].TaskID != task.ID || got[0].Assignee.FirstName != "cvMember" {
		t.Fatalf("action items %+v", got)
	}
	e.now = e.now.Add(workspace.TaskNoticeDelay)
	wantStatus(t, "archive", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusOK, "")
	if got := e.minutes("cvMember", m).ActionItems; len(got) != 1 || got[0].TaskID != task.ID || !got[0].Archived {
		t.Fatalf("published minutes lose an archived action item: %+v", got)
	}
}

// An action item archived before the publication is not in the minutes.
func TestWorkspaceMinutesLeaveOutAnActionItemArchivedBefore(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	m := e.held("leader", "Haftalık")
	made := e.send("leader", fiber.MethodPost, m+"/minutes/action-items", e.actionItem("member"))
	wantStatus(t, "an action item", made, fiber.StatusCreated, "")
	wantStatus(t, "archive it", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/tasks/"+decode[taskAnswer](t, made).ID+"/archive", ""), fiber.StatusOK, "")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, m+"/minutes", minutesText(0, "not")), fiber.StatusOK, "")
	for _, step := range []string{"draft", "published"} {
		if got := e.minutes("leader", m); got.State != step || got.ActionItems == nil || len(got.ActionItems) != 0 {
			t.Fatalf("%s: %+v", step, got)
		}
		if step == "draft" {
			e.now = e.now.Add(time.Minute)
			e.publish("leader", m)
		}
	}
}

// An action item opened by mistake on published minutes and archived before
// its person is told shows to nobody; once they were told it stays, archived.
func TestWorkspaceMinutesLeaveOutAnActionItemTakenBackAtOnce(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	m := e.held("leader", "Haftalık")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, m+"/minutes", minutesText(0, "not")), fiber.StatusOK, "")
	e.publish("leader", m)
	for _, c := range []struct {
		after time.Duration
		shown int
	}{{workspace.TaskNoticeDelay - time.Second, 0}, {workspace.TaskNoticeDelay, 1}} {
		made := e.send("leader", fiber.MethodPost, m+"/minutes/action-items", e.actionItem("member"))
		wantStatus(t, "an action item", made, fiber.StatusCreated, "")
		e.now = e.now.Add(c.after)
		wantStatus(t, "archive it", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/tasks/"+decode[taskAnswer](t, made).ID+"/archive", ""), fiber.StatusOK, "")
		for _, who := range []string{"leader", "member"} {
			if got := e.minutes(who, m).ActionItems; len(got) != c.shown || (c.shown == 1 && !got[0].Archived) {
				t.Fatalf("archived after %s, %s reads %+v", c.after, who, got)
			}
		}
	}
}

func (e *workspaceEnv) actionItem(who string) string {
	return `{"title":"Fiyat al","userId":"` + e.people[who].String() + `","dueAt":"2026-12-08T20:59:00Z"}`
}

// Nobody publishes a text they have not read, and nothing written on a draft
// goes public by itself: a publication names the version it read and raises
// it.
func TestWorkspaceMinutesPublishTheVersionRead(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")

	// yk reads version 1, leader writes 2: yk's publication is refused.
	first := e.held("leader", "Birinci")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, first+"/minutes", minutesText(0, "ilk taslak")), fiber.StatusOK, "")
	read := e.minutes("yk", first).Version
	wantStatus(t, "write on", e.send("leader", fiber.MethodPut, first+"/minutes", minutesText(1, "yk görmedi")), fiber.StatusOK, "")
	wantStatus(t, "publish the older", e.send("yk", fiber.MethodPost, first+"/minutes/publish", version(read)), fiber.StatusConflict, workspace.CodeMinutesChanged)
	wantStatus(t, "member reads", e.send("member", fiber.MethodGet, first+"/minutes", ""), fiber.StatusNotFound, workspace.CodeMinutesNotPublished)
	e.publish("yk", first)
	if got := e.minutes("member", first); got.Notes != "yk görmedi" || got.Version != 3 {
		t.Fatalf("published: %+v", got)
	}

	// leader edits the draft of version 1 while yk publishes it: the save is
	// refused, and the scope reads what was published.
	second := e.held("leader", "İkinci")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, second+"/minutes", minutesText(0, "yayımlanan")), fiber.StatusOK, "")
	draft := e.minutes("leader", second).Version
	e.publish("yk", second)
	wantStatus(t, "save on the draft", e.send("leader", fiber.MethodPut, second+"/minutes", minutesText(draft, "iç not")), fiber.StatusConflict, workspace.CodeMinutesChanged)
	if got := e.minutes("member", second); got.Notes != "yayımlanan" || got.CorrectedAt != nil {
		t.Fatalf("the draft note is public: %+v", got)
	}

	// Sent at once, one of the two wins.
	third := e.held("leader", "Üçüncü")
	wantStatus(t, "write", e.send("leader", fiber.MethodPut, third+"/minutes", minutesText(0, "taslak")), fiber.StatusOK, "")
	statuses := make([]int, 2)
	var wg sync.WaitGroup
	for i, c := range [][3]string{{e.token("leader"), fiber.MethodPut, "/minutes"}, {e.token("yk"), fiber.MethodPost, "/minutes/publish"}} {
		body := []string{minutesText(1, "iç not"), version(1)}[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := &delegationEnv{t: t, app: e.app}
			statuses[i] = d.send(c[0], c[1], third+c[2], body).status
		}()
	}
	wg.Wait()
	want, state := "iç not", "draft"
	if statuses[1] == fiber.StatusOK {
		want, state = "taslak", "published"
	}
	if got := e.minutes("leader", third); statuses[0]+statuses[1] != fiber.StatusOK+fiber.StatusConflict || got.Notes != want || got.State != state {
		t.Fatalf("answers %v, minutes %+v", statuses, got)
	}
}

// sendKeyed is send with an Idempotency-Key.
func (e *workspaceEnv) sendKeyed(token, route, body, key string) rawResponse {
	e.t.Helper()
	req := httptest.NewRequest(fiber.MethodPost, route, strings.NewReader(body))
	req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Error(err)
		return rawResponse{}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Error(err)
	}
	return rawResponse{status: resp.StatusCode, body: raw}
}

// A request repeated with its Idempotency-Key makes one action item and one
// notice, sent at once too; another key, person or meeting makes its own.
func TestWorkspaceMinutesActionItemOnce(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	m := e.held("leader", "Haftalık")
	items := m + "/minutes/action-items"
	leader, yk := e.token("leader"), e.token("yk")
	const requests = 5
	ids := make([]string, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := e.sendKeyed(leader, items, e.actionItem("member"), "bir")
			if got.status != fiber.StatusCreated {
				t.Errorf("request %d: %d %s", i, got.status, got.body)
				return
			}
			var task struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(got.body, &task); err != nil {
				t.Error(err)
			}
			ids[i] = task.ID
		}()
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
	slices.Sort(ids)
	if ids[0] == "" || ids[0] != ids[requests-1] || len(e.minutes("leader", m).ActionItems) != 1 {
		t.Fatalf("one request made %v", ids)
	}
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d notices wait for one action item", n)
	}
	e.told("one action item", e.pass(), "team.task.assigned", "member")

	// Written another way the body is the same, and the answer the first
	// one's; a body that asks for something else is refused, not lost.
	due := `"dueAt":"2026-12-08T20:59:00Z"`
	for _, body := range []string{e.actionItem("member"), strings.Replace(strings.Replace(e.actionItem("member"), due, `"dueAt":"2026-12-08T23:59:00+03:00"`, 1), "Fiyat al", " Fiyat al ", 1)} {
		again := e.sendKeyed(leader, items, body, " bir ")
		wantStatus(t, "again", again, fiber.StatusCreated, "")
		if got := decode[taskAnswer](t, again); got.ID != ids[0] {
			t.Errorf("again made %s", got.ID)
		}
	}
	for name, body := range map[string]string{
		"another person's": e.actionItem("outsider"), "another title": strings.Replace(e.actionItem("member"), "Fiyat al", "Fiyat sor", 1),
		"another due":   strings.Replace(e.actionItem("member"), "20:59", "20:58", 1),
		"a description": strings.Replace(e.actionItem("member"), "{", `{"description":"üç teklif",`, 1), "nothing": `{}`,
	} {
		wantStatus(t, name, e.sendKeyed(leader, items, body, "bir"), fiber.StatusConflict, workspace.CodeIdempotencyConflict)
	}
	e.told("again", e.pass(), "")
	for name, got := range map[string]rawResponse{
		"another key": e.sendKeyed(leader, items, e.actionItem("member"), "iki"), "another person": e.sendKeyed(yk, items, e.actionItem("member"), "bir"),
		"no key": e.send("leader", fiber.MethodPost, items, e.actionItem("member")), "no key again": e.send("leader", fiber.MethodPost, items, e.actionItem("member")),
		"another meeting": e.sendKeyed(leader, e.held("leader", "İkinci")+"/minutes/action-items", e.actionItem("member"), "bir"),
	} {
		wantStatus(t, name, got, fiber.StatusCreated, "")
	}
	if got := e.minutes("leader", m).ActionItems; len(got) != 5 {
		t.Errorf("%d action items, want 5", len(got))
	}
	wantStatus(t, "a long key", e.sendKeyed(leader, items, e.actionItem("member"), strings.Repeat("a", 129)), fiber.StatusBadRequest, "request_key_too_long")
	wantStatus(t, "a member's", e.sendKeyed(e.token("member"), items, e.actionItem("member"), "bir"), fiber.StatusForbidden, "")
}

// The chair is a person of the Team, the writer, or nobody.
func TestWorkspaceMinutesChair(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	m := e.held("cvLeader", "CV toplantısı", e.ids[airlab+"/CV"])
	write := func(as string, version int, chair string) rawResponse {
		return e.send(as, fiber.MethodPut, m+"/minutes", fmt.Sprintf(`{"version":%d,"notes":"not","decisions":[],"chairId":%s}`, version, chair))
	}
	id := func(who string) string { return `"` + e.people[who].String() + `"` }
	outside := write("cvLeader", 0, id("outsider"))
	wantStatus(t, "another Team's member", outside, fiber.StatusBadRequest, workspace.CodePeopleInvalid)
	if f := decode[problemFields](t, outside); f.Field != "chairId" {
		t.Errorf("names %+v", f)
	}
	wantStatus(t, "no id", write("cvLeader", 0, `"x"`), fiber.StatusBadRequest, "invalid_body")
	for i, c := range []struct{ as, chair string }{{"cvLeader", "cvMember"}, {"cvLeader", "leader"}, {"yk", "yk"}, {"cvLeader", "yk"}} {
		wantStatus(t, c.as+" names "+c.chair, write(c.as, i, id(c.chair)), fiber.StatusOK, "")
		if got := e.minutes("cvLeader", m).Chair; got == nil || got.FirstName != c.chair {
			t.Fatalf("chair %+v, want %s", got, c.chair)
		}
	}
	if _, err := user.NewPostgresStore(e.pool).RequestDeletion(context.Background(), e.people["member"], nil); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "an account being erased", write("cvLeader", 4, id("member")), fiber.StatusBadRequest, workspace.CodePeopleInvalid)
	e.publish("cvLeader", m)
	if got := e.minutes("cvMember", m).Chair; got == nil || got.FirstName != "yk" {
		t.Fatalf("a member reads chair %+v", got)
	}
	wantStatus(t, "nobody", e.send("cvLeader", fiber.MethodPut, m+"/minutes", minutesText(5, "not")), fiber.StatusOK, "")
	if got := e.minutes("cvMember", m); got.Chair != nil || got.CorrectedAt == nil {
		t.Fatalf("without a chair: %+v", got)
	}
}

// A row without its person says why: the account is erased, or the record is
// past the time it names a person.
func TestWorkspaceMinutesTellErasedFromRemoved(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	ctx := context.Background()
	m := e.held("leader", "Haftalık")
	made := e.send("leader", fiber.MethodPost, m+"/minutes/action-items", e.actionItem("member"))
	wantStatus(t, "an action item", made, fiber.StatusCreated, "")
	assignments := e.ws(airlab) + "/tasks/" + decode[taskAnswer](t, made).ID + "/assignments"
	wantStatus(t, "open", e.send("leader", fiber.MethodPost, m+"/open", ""), fiber.StatusOK, "")
	wantStatus(t, "mark", e.send("leader", fiber.MethodPut, m+"/attendance/"+e.people["member"].String(), `{"status":"present"}`), fiber.StatusOK, "")
	wantStatus(t, "close", e.send("leader", fiber.MethodPost, m+"/close", ""), fiber.StatusOK, "")
	for _, removed := range []bool{true, false} {
		for _, table := range []string{"team_task_assignments", "team_meeting_attendance"} {
			if _, err := e.pool.Exec(ctx, `UPDATE `+table+` SET user_id = NULL, person_removed_at = CASE WHEN $1 THEN now() END WHERE user_id = $2 OR user_id IS NULL`,
				removed, e.people["member"]); err != nil {
				t.Fatal(err)
			}
		}
		check := func(where string, who personJSON) {
			t.Helper()
			if who.UserID != nil || who.Removed != removed || who.Erased == removed {
				t.Errorf("%s: %+v, want removed %v", where, who, removed)
			}
		}
		got := e.minutes("leader", m)
		if len(got.ActionItems) != 1 || len(got.Participants.People) != 1 {
			t.Fatalf("minutes %+v", got)
		}
		check("the action item", got.ActionItems[0].Assignee)
		check("the participants", got.Participants.People[0])
		for route, body := range map[string][]byte{
			"assignments": e.send("leader", fiber.MethodGet, assignments, "").body, "attendance": e.send("leader", fiber.MethodGet, m+"/attendance", "").body,
		} {
			var lines []personJSON
			if route == "attendance" {
				var list struct {
					Rows []personJSON `json:"rows"`
				}
				if err := json.Unmarshal(body, &list); err != nil {
					t.Fatalf("%s: %v", body, err)
				}
				lines = list.Rows
			} else if err := json.Unmarshal(body, &lines); err != nil {
				t.Fatalf("%s: %v", body, err)
			}
			nameless := 0
			for _, l := range lines {
				if l.UserID == nil {
					nameless++
					check(route, l)
				}
			}
			if nameless != 1 {
				t.Errorf("%s: %d lines without a person: %s", route, nameless, body)
			}
		}
	}
}

// A meeting is reached only through its own Team, and a Team outside the
// pilot has no minutes.
func TestWorkspaceMinutesOfAnotherTeam(t *testing.T) {
	t.Parallel()
	const web = "/UYELER/ARGE/WEBLAB"
	try := func(e *workspaceEnv, meeting string, readers ...string) {
		t.Helper()
		for _, as := range readers {
			for _, c := range [][3]string{
				{fiber.MethodGet, "", ""}, {fiber.MethodPut, "", minutesText(1, "başka ekip")}, {fiber.MethodPost, "/publish", version(1)},
				{fiber.MethodPost, "/action-items", e.actionItem("outsider")},
			} {
				wantStatus(t, as+" "+c[0]+c[1], e.send(as, c[0], meeting+"/minutes"+c[1], c[2]), fiber.StatusNotFound, "")
			}
		}
	}
	on := newWorkspaceEnv(t, "on")
	m := on.held("leader", "Haftalık")
	wantStatus(t, "write", on.send("leader", fiber.MethodPut, m+"/minutes", minutesText(0, "gizli taslak")), fiber.StatusOK, "")
	try(on, on.ws(web)+m[strings.Index(m, "/meetings/"):], "webLeader", "yk", "admin")
	if got := on.minutes("leader", m); got.Notes != "gizli taslak" || got.State != "draft" || len(got.ActionItems) != 0 {
		t.Fatalf("another Team changed them: %+v", got)
	}
	found := on.send("webLeader", fiber.MethodGet, on.ws(web)+"/minutes?q=gizli", "")
	wantStatus(t, "another Team's search", found, fiber.StatusOK, "")
	if got := decode[[]foundJSON](t, found); len(got) != 0 {
		t.Errorf("another Team finds %+v", got)
	}

	pilot := newWorkspaceEnv(t, "pilot")
	try(pilot, pilot.ws(web)+"/meetings/"+uuid.NewString(), "webLeader", "yk")
	wantStatus(t, "outside the pilot", pilot.send("webLeader", fiber.MethodGet, pilot.ws(web)+"/minutes", ""), fiber.StatusNotFound, "")
}

// The search reads titles, agendas, notes and decisions whatever the case
// and the Turkish letters, and finds only what the caller reads.
func TestWorkspaceMinutesSearch(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	write := func(meeting, notes, decision string, publish bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"version": 0, "notes": notes, "decisions": []string{decision}})
		wantStatus(t, "write", e.send("leader", fiber.MethodPut, meeting+"/minutes", string(body)), fiber.StatusOK, "")
		if publish {
			e.publish("leader", meeting)
		}
	}
	write(e.held("leader", "Birinci"), "Giriş\nÇözüm olarak IŞIK sensörü", "%50 bütçe ayrıldı", true)
	write(e.held("leader", "İkinci"), "taslak çözüm", "", false)
	write(e.held("leader", "CV toplantısı", e.ids[airlab+"/CV"]), "çözüm: YOLO", "", true)
	titles := func(as, query string) string {
		t.Helper()
		var out []string
		for _, f := range e.search(as, query) {
			out = append(out, f.Title)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct{ as, query, want string }{
		{"leader", "?q=cozum", "CV toplantısı,İkinci,Birinci"},
		{"yk", "", "CV toplantısı,İkinci,Birinci"},
		{"dk", "?q=cozum", "CV toplantısı,Birinci"},
		{"cvLeader", "?q=cozum", "CV toplantısı,Birinci"},
		{"cvMember", "", "CV toplantısı,Birinci"},
		{"member", "?q=cozum", "Birinci"},
		{"member", "?q=isik", "Birinci"},
		{"member", "?q=taslak", ""},
		{"member", "?q=YOLO", ""},
		{"member", "?q=%2550", "Birinci"},
		{"member", "?q=%25", "Birinci"},
		{"member", "?q=_", ""},
		{"member", "?q=birinci", "Birinci"},
		{"member", "?season=00000000-0000-0000-0000-00000000005e", "Birinci"},
		{"member", "?season=" + uuid.NewString(), ""},
	} {
		if got := titles(c.as, c.query); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.as, c.query, got, c.want)
		}
	}
	if got := e.search("member", "?q=cozum"); len(got) != 1 || got[0].Excerpt != "Çözüm olarak IŞIK sensörü" || got[0].State != "published" {
		t.Errorf("found %+v", got)
	}
	for _, as := range []string{"outsider", "webLeader", "service"} {
		wantStatus(t, as+" searches", e.send(as, fiber.MethodGet, e.ws(airlab)+"/minutes", ""), fiber.StatusForbidden, "")
	}
	for param, query := range map[string]string{"q": "?q=" + strings.Repeat("a", 101), "season": "?season=1"} {
		got := e.send("member", fiber.MethodGet, e.ws(airlab)+"/minutes"+query, "")
		wantStatus(t, "a bad "+param, got, fiber.StatusBadRequest, "invalid_query")
		if f := decode[problemFields](t, got); f.Param != param {
			t.Errorf("%s: %+v", param, f)
		}
	}
}
