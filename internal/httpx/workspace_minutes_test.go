package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	Participants struct {
		Counts map[string]int `json:"counts"`
		People []personJSON   `json:"people"`
	} `json:"participants"`
	ActionItems []struct {
		TaskID   string     `json:"taskId"`
		Title    string     `json:"title"`
		Assignee personJSON `json:"assignee"`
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
		wantStatus(t, as+" publishes", e.send(as, fiber.MethodPost, cv+"/minutes/publish", ""), status, "")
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

	wantStatus(t, "leader publishes", e.send("leader", fiber.MethodPost, cv+"/minutes/publish", ""), fiber.StatusOK, "")
	readers("published", fiber.StatusOK, fiber.StatusOK, "")
	got := e.minutes("cvMember", cv)
	if got.State != "published" || got.PublishedAt == nil || got.Notes != "## Gündem\nVeri kümesi <b>seçildi</b>" ||
		len(got.Decisions) != 1 || got.Decisions[0] != "YOLO ile başlanacak" || got.Author == nil || got.Author.FirstName != "cvLeader" || got.Can["manage"] {
		t.Fatalf("published: %+v", got)
	}
	if got := e.send("cvMember", fiber.MethodGet, cv, ""); !strings.Contains(string(got.body), `"minutesPublishedAt":"`) {
		t.Errorf("the meeting does not say the minutes are out: %s", got.body)
	}
	wantStatus(t, "publish again", e.send("cvLeader", fiber.MethodPost, cv+"/minutes/publish", ""), fiber.StatusConflict, workspace.CodeMinutesPublished)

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
	body := func(version int, notes string) string {
		raw, _ := json.Marshal(map[string]any{"version": version, "notes": notes, "decisions": []string{}})
		return string(raw)
	}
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
	wantStatus(t, "publish none", e.send("leader", fiber.MethodPost, m+"/minutes/publish", ""), fiber.StatusConflict, workspace.CodeMinutesEmpty)
	wantStatus(t, "write nothing", e.send("leader", fiber.MethodPut, m+"/minutes", body(0, " ")), fiber.StatusOK, "")
	wantStatus(t, "publish nothing", e.send("leader", fiber.MethodPost, m+"/minutes/publish", ""), fiber.StatusConflict, workspace.CodeMinutesEmpty)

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
	wantStatus(t, "publish", e.send("leader", fiber.MethodPost, m+"/minutes/publish", ""), fiber.StatusOK, "")
	wantStatus(t, "correct them", e.send("yk", fiber.MethodPut, m+"/minutes", body(2, "Düzeltildi\x00")), fiber.StatusOK, "")
	if got := e.minutes("member", m); got.Notes != "Düzeltildi" || got.State != "published" || got.Author.FirstName != "leader" {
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
	wantStatus(t, "publish", e.send("leader", fiber.MethodPost, m+"/minutes/publish", ""), fiber.StatusOK, "")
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
	wantStatus(t, "publish", e.send("leader", fiber.MethodPost, m+"/minutes/publish", ""), fiber.StatusOK, "")
	if got := e.minutes("cvMember", m).ActionItems; len(got) != 1 || got[0].TaskID != task.ID || got[0].Assignee.FirstName != "cvMember" {
		t.Fatalf("action items %+v", got)
	}
	wantStatus(t, "archive", e.send("leader", fiber.MethodPost, route+"/archive", ""), fiber.StatusOK, "")
	if got := e.minutes("cvMember", m).ActionItems; got == nil || len(got) != 0 {
		t.Fatalf("an archived action item stays: %+v", got)
	}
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
			wantStatus(t, "publish", e.send("leader", fiber.MethodPost, meeting+"/minutes/publish", ""), fiber.StatusOK, "")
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
