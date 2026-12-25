package httpx_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type courseAnswer struct {
	ID        string          `json:"id"`
	Title     string          `json:"title"`
	Scope     []string        `json:"scope"`
	Completed int             `json:"completed"`
	Can       map[string]bool `json:"can"`
	Modules   []struct {
		ID         string  `json:"id"`
		Position   int     `json:"position"`
		Title      string  `json:"title"`
		StartsOn   *string `json:"startsOn"`
		Completion string  `json:"completion"`
		Mine       *struct {
			CompletedAt time.Time `json:"completedAt"`
			Source      string    `json:"source"`
		} `json:"mine"`
		ArchivedAt *time.Time `json:"archivedAt"`
	} `json:"modules"`
}

// order is the modules' titles by position, a completed one with its source.
func (a courseAnswer) order() string {
	var out []string
	for i, m := range a.Modules {
		title := m.Title
		if m.Position != i+1 && m.ArchivedAt == nil {
			title = fmt.Sprintf("%s@%d", title, m.Position)
		}
		if m.Mine != nil {
			title += ":" + m.Mine.Source
		}
		out = append(out, title)
	}
	return strings.Join(out, " ")
}

// course opens a course with its modules as the Team's Leader.
func (e *workspaceEnv) course(body string, modules ...string) courseAnswer {
	e.t.Helper()
	got := e.send("leader", fiber.MethodPost, e.ws(airlab)+"/courses", body)
	wantStatus(e.t, "a course", got, fiber.StatusCreated, "")
	a := decode[courseAnswer](e.t, got)
	for _, m := range modules {
		got = e.send("leader", fiber.MethodPost, e.ws(airlab)+"/courses/"+a.ID+"/modules", m)
		wantStatus(e.t, "a module", got, fiber.StatusCreated, "")
		a = decode[courseAnswer](e.t, got)
	}
	return a
}

// courses are what as reads, by title.
func (e *workspaceEnv) courses(as, query string) map[string]courseAnswer {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/courses"+query, "")
	wantStatus(e.t, as+" lists the courses", got, fiber.StatusOK, "")
	out := map[string]courseAnswer{}
	for _, c := range decode[[]courseAnswer](e.t, got) {
		out[c.Title] = c
	}
	return out
}

func titles[T any](in map[string]T) string {
	return strings.Join(slices.Sorted(maps.Keys(in)), ",")
}

// Who reads, writes and completes a course: its scope's managers write, its
// people read it and complete a module for themselves, DK reads, everyone
// else has nothing of it; another Team's ids lead nowhere.
func TestWorkspaceCoursesAuthorization(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv, nlp := e.ids[airlab+"/CV"], e.ids[airlab+"/NLP"]
	courses := e.ws(airlab) + "/courses"
	const ok, made, bad, no, gone = fiber.StatusOK, fiber.StatusCreated, fiber.StatusBadRequest, fiber.StatusForbidden, fiber.StatusNotFound
	for as, want := range map[string][2]int{
		"leader": {made, made}, "yk": {made, made}, "admin": {made, made}, "cvLeader": {no, made}, "member": {no, no}, "cvMember": {no, no},
		"dk": {no, no}, "webLeader": {no, no}, "outsider": {no, no}, "service": {no, no},
	} {
		wantStatus(t, as+" opens the Team's", e.send(as, fiber.MethodPost, courses, `{"title":"Python"}`), want[0], "")
		wantStatus(t, as+" opens CV's", e.send(as, fiber.MethodPost, courses, `{"title":"CNN","scope":["`+cv+`"]}`), want[1], "")
	}
	wantStatus(t, "another Team as scope", e.send("leader", fiber.MethodPost, courses, `{"title":"x","scope":["`+e.ids["/UYELER/ARGE/WEBLAB"]+`"]}`), bad, workspace.CodeScopeInvalid)

	course := e.course(`{"title":"CV yolu","scope":["`+cv+`"]}`, `{"title":"Modül"}`)
	route, module := courses+"/"+course.ID, e.ws(airlab)+"/modules/"+course.Modules[0].ID
	for _, c := range []struct {
		as                                      string
		patch, add, move, complete, matrix, cvs int
		codeComplete                            string
		reads                                   bool
	}{
		{as: "leader", patch: ok, add: made, move: ok, complete: no, codeComplete: workspace.CodeNotInScope, matrix: ok, cvs: ok, reads: true},
		{as: "yk", patch: ok, add: made, move: ok, complete: no, codeComplete: workspace.CodeNotInScope, matrix: ok, cvs: ok, reads: true},
		{as: "cvLeader", patch: ok, add: made, move: ok, complete: ok, matrix: ok, cvs: ok, reads: true},
		{as: "cvMember", patch: no, add: no, move: no, complete: ok, matrix: no, cvs: no, reads: true},
		{as: "dk", patch: no, add: no, move: no, complete: no, codeComplete: workspace.CodeNotInScope, matrix: ok, cvs: ok, reads: true},
		{as: "nlpMember", patch: gone, add: gone, move: gone, complete: gone, matrix: gone, cvs: gone},
		{as: "member", patch: gone, add: gone, move: gone, complete: gone, matrix: gone, cvs: gone},
		{as: "webLeader", patch: no, add: no, move: no, complete: no, matrix: no, cvs: no},
		{as: "outsider", patch: no, add: no, move: no, complete: no, matrix: no, cvs: no},
		{as: "service", patch: no, add: no, move: no, complete: no, matrix: no, cvs: no},
	} {
		wantStatus(t, c.as+" patches", e.send(c.as, fiber.MethodPatch, route, `{"summary":"x"}`), c.patch, "")
		wantStatus(t, c.as+" adds a module", e.send(c.as, fiber.MethodPost, route+"/modules", `{"title":"Ek"}`), c.add, "")
		wantStatus(t, c.as+" moves a module", e.send(c.as, fiber.MethodPatch, module, `{"position":1}`), c.move, "")
		wantStatus(t, c.as+" completes", e.send(c.as, fiber.MethodPut, module+"/progress", ""), c.complete, c.codeComplete)
		wantStatus(t, c.as+" reads the matrix", e.send(c.as, fiber.MethodGet, route+"/progress", ""), c.matrix, "")
		wantStatus(t, c.as+" reads CV's matrix", e.send(c.as, fiber.MethodGet, route+"/progress?scope="+cv, ""), c.cvs, "")
		if c.reads {
			if _, found := e.courses(c.as, "")["CV yolu"]; !found {
				t.Errorf("%s does not read the course", c.as)
			}
		}
	}
	if _, found := e.courses("nlpMember", "?archived=true")["CV yolu"]; found {
		t.Error("nlpMember reads CV's course")
	}
	// A Sub-team's Leader does not widen their course to the whole Team.
	wantStatus(t, "cvLeader widens", e.send("cvLeader", fiber.MethodPatch, route, `{"scope":[]}`), no, "")
	wantStatus(t, "another Sub-team's matrix", e.send("leader", fiber.MethodGet, route+"/progress?scope="+nlp, ""), bad, workspace.CodeScopeInvalid)
	wantStatus(t, "a scope of no id", e.send("leader", fiber.MethodGet, route+"/progress?scope=x", ""), bad, "invalid_query")

	// The ids of AIRLAB's records under WEBLAB, which the pilot does not
	// open, and with both open.
	all := newWorkspaceEnv(t, "on")
	theirs := all.course(`{"title":"AIRLAB yolu"}`, `{"title":"Modül"}`)
	web := all.ws("/UYELER/ARGE/WEBLAB")
	resource := all.resource("leader", `{"kind":"link","title":"x","url":"https://x.test"}`)
	for _, as := range []string{"webLeader", "yk", "dk"} {
		for _, r := range []struct{ method, path, body string }{
			{fiber.MethodPatch, "/courses/" + theirs.ID, `{"title":"X"}`}, {fiber.MethodPost, "/courses/" + theirs.ID + "/modules", `{"title":"X"}`},
			{fiber.MethodGet, "/courses/" + theirs.ID + "/progress", ""}, {fiber.MethodPatch, "/modules/" + theirs.Modules[0].ID, `{"title":"X"}`},
			{fiber.MethodPut, "/modules/" + theirs.Modules[0].ID + "/progress", ""}, {fiber.MethodDelete, "/modules/" + theirs.Modules[0].ID + "/progress", ""},
			{fiber.MethodGet, "/resources/" + resource, ""}, {fiber.MethodPatch, "/resources/" + resource, `{"title":"X"}`},
			{fiber.MethodDelete, "/resources/" + resource, ""}, {fiber.MethodPost, "/resources/" + resource + "/link", ""},
		} {
			wantStatus(t, as+" "+r.method+" "+r.path+" in WEBLAB", all.send(as, r.method, web+r.path, r.body), gone, "")
		}
	}
	wantStatus(t, "AIRLAB's module in WEBLAB's resource", all.send("webLeader", fiber.MethodPost, web+"/resources",
		`{"kind":"link","title":"x","url":"https://x.test","moduleId":"`+theirs.Modules[0].ID+`"}`), bad, workspace.CodeModuleInvalid)
	wantStatus(t, "AIRLAB's module in WEBLAB's task", all.send("webLeader", fiber.MethodPost, web+"/tasks",
		`{"title":"x","dueAt":"2026-12-08T20:59:00Z","submissionType":"none","moduleId":"`+theirs.Modules[0].ID+`"}`), bad, workspace.CodeModuleInvalid)
}

// The path: modules in order, moved, archived and brought back; what a body
// breaks; an archived course takes nothing.
func TestWorkspaceCourseModules(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	course := e.course(`{"title":" Derin öğrenme ","summary":"**Haftalık**"}`, `{"title":"A"}`, `{"title":"B","startsOn":"2026-12-07"}`, `{"title":"C","position":1}`)
	wantEqual(t, "the order", course.Title+": "+course.order(), "Derin öğrenme: C A B")
	id := map[string]string{}
	for _, m := range course.Modules {
		id[m.Title] = m.ID
	}
	route := e.ws(airlab) + "/courses/" + course.ID
	patch := func(module, body string) courseAnswer {
		t.Helper()
		got := e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/modules/"+id[module], body)
		wantStatus(t, "patch "+module+" "+body, got, fiber.StatusOK, "")
		return decode[courseAnswer](t, got)
	}
	wantEqual(t, "C last", patch("C", `{"position":99}`).order(), "A B C")
	wantEqual(t, "C second", patch("C", `{"position":2}`).order(), "A C B")
	wantEqual(t, "A archived", patch("A", `{"archived":true}`).order(), "C B")
	wantStatus(t, "an archived one changes", e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/modules/"+id["A"], `{"title":"x"}`), fiber.StatusConflict, workspace.CodeModuleArchived)
	wantStatus(t, "an archived one completes", e.send("leader", fiber.MethodPut, e.ws(airlab)+"/modules/"+id["A"]+"/progress", ""), fiber.StatusConflict, workspace.CodeModuleArchived)
	wantStatus(t, "an archived one to a member", e.send("member", fiber.MethodPut, e.ws(airlab)+"/modules/"+id["A"]+"/progress", ""), fiber.StatusNotFound, "")
	wantEqual(t, "with the archived ones", e.courses("leader", "?archived=true")["Derin öğrenme"].order(), "C B A")
	wantEqual(t, "a member's", e.courses("member", "?archived=true")["Derin öğrenme"].order(), "C B")
	wantEqual(t, "A back", patch("A", `{"archived":false,"position":3}`).order(), "C B A")
	if b := patch("B", `{"startsOn":null,"title":"B2"}`).Modules[1]; b.StartsOn != nil || b.Title != "B2" {
		t.Errorf("B %+v", b)
	}

	long := strings.Repeat("ş", 121)
	for body, code := range map[string]string{
		`{}`: workspace.CodeFieldRequired, `{"title":"` + long + `"}`: workspace.CodeFieldTooLong, `{"title":"x","startsOn":"7.12.2026"}`: workspace.CodeFieldInvalid,
		`{"title":"x","completion":"import"}`: workspace.CodeFieldInvalid, `{"title":"x","position":0}`: workspace.CodeFieldInvalid,
		`{"title":"x","position":2147483648}`: workspace.CodeFieldInvalid, `{"title":"x","startsOn":"0000-01-01"}`: workspace.CodeFieldInvalid,
		`{"title":"x","archived":true}`: workspace.CodeFieldInvalid, `{"title":"x","week":1}`: "invalid_body",
	} {
		wantStatus(t, body, e.send("leader", fiber.MethodPost, route+"/modules", body), fiber.StatusBadRequest, code)
	}
	wantStatus(t, "a course without a title", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/courses", `{"title":" "}`), fiber.StatusBadRequest, workspace.CodeFieldRequired)

	if _, err := e.pool.Exec(context.Background(), `INSERT INTO team_course_modules (id, course_id, position, title)
		SELECT gen_random_uuid(), $1, 10 + n, 'x' FROM generate_series(1, 97) n`, course.ID); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the 101st module", e.send("leader", fiber.MethodPost, route+"/modules", `{"title":"x"}`), fiber.StatusConflict, workspace.CodeTooManyModules)

	wantStatus(t, "archive the course", e.send("leader", fiber.MethodPatch, route, `{"archived":true}`), fiber.StatusOK, "")
	for name, got := range map[string]rawResponse{
		"title":    e.send("leader", fiber.MethodPatch, route, `{"title":"x"}`),
		"module":   e.send("leader", fiber.MethodPost, route+"/modules", `{"title":"x"}`),
		"move":     e.send("leader", fiber.MethodPatch, e.ws(airlab)+"/modules/"+id["C"], `{"position":2}`),
		"complete": e.send("leader", fiber.MethodPut, e.ws(airlab)+"/modules/"+id["C"]+"/progress", ""),
	} {
		wantStatus(t, "an archived course: "+name, got, fiber.StatusConflict, workspace.CodeCourseArchived)
	}
	wantStatus(t, "an archived course to a member", e.send("member", fiber.MethodPut, e.ws(airlab)+"/modules/"+id["C"]+"/progress", ""), fiber.StatusNotFound, "")
	wantEqual(t, "the list without it", titles(e.courses("leader", "")), "")
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, route, `{"archived":false}`), fiber.StatusOK, "")
	wantEqual(t, "the list with it", titles(e.courses("member", "")), "Derin öğrenme")
}

type matrixAnswer struct {
	Scope   *struct{ ID string } `json:"scope"`
	Modules []struct {
		ID        string   `json:"id"`
		Title     string   `json:"title"`
		Completed int      `json:"completed"`
		Total     int      `json:"total"`
		Rate      *float64 `json:"rate"`
		Others    int      `json:"others"`
	} `json:"modules"`
	People []struct {
		FirstName string `json:"firstName"`
		Expected  bool   `json:"expected"`
		Former    bool   `json:"former"`
		Completed int    `json:"completed"`
		Total     int    `json:"total"`
		Modules   map[string]struct {
			Source string `json:"source"`
		} `json:"modules"`
	} `json:"people"`
}

func (a matrixAnswer) lines() string {
	var out []string
	for _, m := range a.Modules {
		out = append(out, fmt.Sprintf("%s %d/%d %s +%d", m.Title, m.Completed, m.Total, share(m.Rate), m.Others))
	}
	for _, p := range a.People {
		line := fmt.Sprintf("%s expected=%v former=%v %d/%d", p.FirstName, p.Expected, p.Former, p.Completed, p.Total)
		for _, m := range a.Modules {
			if d, ok := p.Modules[m.ID]; ok {
				line += " " + m.Title + ":" + d.Source
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// Progress: by hand for oneself, taken back; by the linked task's
// acceptance, gone when it is returned, excused or linked elsewhere; the
// managers' matrix and the report count it.
func TestWorkspaceModuleProgress(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	course := e.course(`{"title":"Yol"}`, `{"title":"El"}`, `{"title":"Görev","completion":"task"}`, `{"title":"Sonra","startsOn":"2027-01-10"}`)
	hand, byTask := e.ws(airlab)+"/modules/"+course.Modules[0].ID+"/progress", e.ws(airlab)+"/modules/"+course.Modules[1].ID+"/progress"
	mine := func(who string) string {
		t.Helper()
		return e.courses(who, "")["Yol"].order()
	}
	complete := func(who, route string, method string, status int, code string) {
		t.Helper()
		wantStatus(t, who+" "+method, e.send(who, method, route, ""), status, code)
	}
	complete("member", hand, fiber.MethodPut, fiber.StatusOK, "")
	complete("member", hand, fiber.MethodPut, fiber.StatusOK, "")
	wantEqual(t, "member's", mine("member"), "El:manual Görev Sonra")
	wantEqual(t, "another's is not shown", mine("cvMember"), "El Görev Sonra")
	complete("member", hand, fiber.MethodDelete, fiber.StatusNoContent, "")
	complete("member", hand, fiber.MethodDelete, fiber.StatusNoContent, "")
	wantEqual(t, "taken back", mine("member"), "El Görev Sonra")
	complete("member", hand, fiber.MethodPut, fiber.StatusOK, "")
	complete("leader", hand, fiber.MethodPut, fiber.StatusOK, "")
	complete("member", byTask, fiber.MethodPut, fiber.StatusConflict, workspace.CodeModuleByTask)
	complete("member", byTask, fiber.MethodDelete, fiber.StatusConflict, workspace.CodeModuleByTask)

	// The task's acceptance completes the module; its other fates undo it.
	task := e.published(`{"title":"Ödev","dueAt":"2026-12-08T20:59:00Z","submissionType":"text","moduleId":"` + course.Modules[1].ID + `"}`)
	submit := func(who, route string) {
		t.Helper()
		wantStatus(t, who+" submits", e.send(who, fiber.MethodPost, route+"/submission", `{"text":"bitti"}`), fiber.StatusCreated, "")
	}
	review := func(who, route, decision string) {
		t.Helper()
		wantStatus(t, decision+" "+who, e.send("leader", fiber.MethodPost, e.assignmentOf(route, who)+"/review", `{"version":1,"decision":"`+decision+`"}`), fiber.StatusOK, "")
	}
	submit("member", task)
	wantEqual(t, "submitted alone completes nothing", mine("member"), "El:manual Görev Sonra")
	review("member", task, "accept")
	wantEqual(t, "accepted", mine("member"), "El:manual Görev:task Sonra")
	review("member", task, "return")
	wantEqual(t, "returned after all", mine("member"), "El:manual Görev Sonra")
	review("member", task, "accept")
	wantStatus(t, "excused", e.send("leader", fiber.MethodPatch, e.assignmentOf(task, "member"), `{"excused":true}`), fiber.StatusOK, "")
	wantEqual(t, "excused", mine("member"), "El:manual Görev Sonra")
	submit("cvMember", task)
	review("cvMember", task, "accept")
	unlink := func(module string) {
		t.Helper()
		wantStatus(t, "the published task's module", e.send("leader", fiber.MethodPatch, task, `{"moduleId":`+module+`}`), fiber.StatusOK, "")
	}
	unlink("null")
	wantEqual(t, "unlinked", mine("cvMember"), "El Görev Sonra")
	unlink(`"` + course.Modules[1].ID + `"`)
	wantEqual(t, "linked again", mine("cvMember"), "El Görev:task Sonra")
	// A second linked task: one accepted is enough.
	second := e.published(`{"title":"Ek ödev","dueAt":"2026-12-09T20:59:00Z","submissionType":"text","moduleId":"` + course.Modules[1].ID + `"}`)
	submit("cvMember", second)
	review("cvMember", second, "return")
	wantEqual(t, "one of two accepted", mine("cvMember"), "El Görev:task Sonra")
	wantStatus(t, "a member links a task", e.send("member", fiber.MethodPatch, task, `{"moduleId":null}`), fiber.StatusForbidden, "")
	wantStatus(t, "no such module", e.send("leader", fiber.MethodPatch, task, `{"moduleId":"`+uuid.NewString()+`"}`), fiber.StatusBadRequest, workspace.CodeModuleInvalid)

	// How it completes changed: what was given stays, and a module that
	// completes by task from now on counts who was accepted before.
	module := e.ws(airlab) + "/modules/" + course.Modules[1].ID
	wantStatus(t, "by hand", e.send("leader", fiber.MethodPatch, module, `{"completion":"manual"}`), fiber.StatusOK, "")
	submit("nlpMember", task)
	review("nlpMember", task, "accept")
	wantEqual(t, "a manual module keeps", mine("cvMember")+" | "+mine("nlpMember"), "El Görev:task Sonra | El Görev Sonra")
	complete("cvMember", byTask, fiber.MethodDelete, fiber.StatusConflict, workspace.CodeModuleByTask)
	// What a task gave goes with its acceptance, though the module completes
	// by hand now; accepted again, it is not given.
	review("cvMember", task, "return")
	wantEqual(t, "returned in a manual module", mine("cvMember"), "El Görev Sonra")
	review("cvMember", task, "accept")
	wantEqual(t, "accepted in a manual module", mine("cvMember"), "El Görev Sonra")
	wantStatus(t, "by task again", e.send("leader", fiber.MethodPatch, module, `{"completion":"task"}`), fiber.StatusOK, "")
	wantEqual(t, "accepted before", mine("nlpMember")+" | "+mine("cvMember"), "El Görev:task Sonra | El Görev:task Sonra")

	matrix := func(as, query string) string {
		t.Helper()
		got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/courses/"+course.ID+"/progress"+query, "")
		wantStatus(t, as+"'s matrix"+query, got, fiber.StatusOK, "")
		return decode[matrixAnswer](t, got).lines()
	}
	wantEqual(t, "the matrix", matrix("leader", ""), strings.Join([]string{
		"El 1/4 250 +1", "Görev 2/4 500 +0", "Sonra 0/4 0 +0",
		"cvMember expected=true former=false 1/3 Görev:task", "dk expected=true former=false 0/3", "leader expected=false former=false 0/0 El:manual",
		"member expected=true former=false 1/3 El:manual", "nlpMember expected=true former=false 1/3 Görev:task",
	}, "\n"))
	wantEqual(t, "CV's", matrix("cvLeader", "?scope="+e.ids[airlab+"/CV"]), strings.Join([]string{
		"El 0/1 0 +0", "Görev 1/1 1000 +0", "Sonra 0/1 0 +0", "cvMember expected=true former=false 1/3 Görev:task",
	}, "\n"))
	wantStatus(t, "the whole Team's to CV's Leader", e.send("cvLeader", fiber.MethodGet, e.ws(airlab)+"/courses/"+course.ID+"/progress", ""), fiber.StatusForbidden, "")

	// The report: the two modules begun by now, of the four expected; a
	// mark of one's own makes a member active.
	type tally struct {
		Completed int      `json:"completed"`
		Total     int      `json:"total"`
		Rate      *float64 `json:"rate"`
	}
	report := decode[struct {
		Learning struct {
			tally
			Modules []struct {
				Title string `json:"title"`
				tally
			} `json:"modules"`
		} `json:"learning"`
		People []struct {
			FirstName string `json:"firstName"`
			Active    bool   `json:"active"`
			Learning  tally  `json:"learning"`
		} `json:"people"`
	}](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/report", ""))
	lines := []string{fmt.Sprintf("%d/%d %s", report.Learning.Completed, report.Learning.Total, share(report.Learning.Rate))}
	for _, m := range report.Learning.Modules {
		lines = append(lines, fmt.Sprintf("%s %d/%d", m.Title, m.Completed, m.Total))
	}
	for _, p := range report.People {
		lines = append(lines, fmt.Sprintf("%s active=%v %d/%d", p.FirstName, p.Active, p.Learning.Completed, p.Learning.Total))
	}
	wantEqual(t, "the report", strings.Join(lines, "\n"), strings.Join([]string{
		"3/8 375", "El 1/4", "Görev 2/4", "cvLeader active=false 0/0", "cvMember active=true 1/2", "dk active=false 0/2",
		"leader active=true 0/0", "member active=true 1/2", "nlpMember active=true 1/2",
	}, "\n"))
	card := decode[struct {
		Learning struct {
			tally
			Modules []struct {
				Title    string `json:"title"`
				Expected bool   `json:"expected"`
				Done     *struct {
					Source string `json:"source"`
				} `json:"done"`
			} `json:"modules"`
		} `json:"learning"`
	}](t, e.send("cvMember", fiber.MethodGet, e.ws(airlab)+"/members/"+e.people["cvMember"].String()+"/progress", ""))
	if l := card.Learning; l.Completed != 1 || l.Total != 2 || len(l.Modules) != 2 || l.Modules[0].Done != nil || l.Modules[1].Done == nil || l.Modules[1].Done.Source != "task" {
		t.Errorf("cvMember's card %+v", l)
	}

	// Who left keeps their row, apart; an account being erased has none.
	if err := e.dir.RemoveMember(context.Background(), e.ids[airlab+"/CV"], e.people["cvMember"]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	if _, err := e.pool.Exec(context.Background(), `UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now(), updated_at = now() WHERE id = $1`, e.people["nlpMember"]); err != nil {
		t.Fatal(err)
	}
	wantEqual(t, "after they left", matrix("leader", ""), strings.Join([]string{
		"El 1/2 500 +1", "Görev 0/2 0 +2", "Sonra 0/2 0 +0",
		"dk expected=true former=false 0/3", "leader expected=false former=false 0/0 El:manual",
		"member expected=true former=false 1/3 El:manual", "cvMember expected=false former=true 0/0 Görev:task",
	}, "\n"))
}

type resourceAnswer struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Title       string   `json:"title"`
	URL         string   `json:"url"`
	Note        *string  `json:"note"`
	Excerpt     string   `json:"excerpt"`
	Tags        []string `json:"tags"`
	ModuleID    *string  `json:"moduleId"`
	SeasonID    *string  `json:"seasonId"`
	FileRemoved bool     `json:"fileRemoved"`
	File        *struct {
		MediaID string `json:"mediaId"`
		Name    string `json:"name"`
		Type    string `json:"type"`
		Scan    string `json:"scan"`
	} `json:"file"`
	AddedBy struct {
		UserID    *string `json:"userId"`
		FirstName string  `json:"firstName"`
		Erased    bool    `json:"erased"`
	} `json:"addedBy"`
	ArchivedAt *time.Time      `json:"archivedAt"`
	Can        map[string]bool `json:"can"`
}

// resource adds a resource as as and answers its id.
func (e *workspaceEnv) resource(as, body string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/resources", body)
	wantStatus(e.t, as+" adds "+body, got, fiber.StatusCreated, "")
	return decode[resourceAnswer](e.t, got).ID
}

// found are the titles of what as finds, the newest first.
func (e *workspaceEnv) found(as, query string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/resources"+query, "")
	wantStatus(e.t, as+" finds "+query, got, fiber.StatusOK, "")
	var out []string
	for _, r := range decode[[]resourceAnswer](e.t, got) {
		if r.Note != nil {
			e.t.Errorf("%s: the list has the whole note", r.Title)
		}
		out = append(out, r.Title)
	}
	return strings.Join(out, ",")
}

// Who adds to the library: its managers, and its members in their own scope
// while the Team's setting is on; who added one changes theirs, a manager
// all; the archive brings back.
func TestWorkspaceResourcesAuthorization(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv, nlp := e.ids[airlab+"/CV"], e.ids[airlab+"/NLP"]
	route := e.ws(airlab) + "/resources"
	const link = `{"kind":"link","title":"Makale","url":"https://example.org/a","scope":[%s]}`
	const ok, made, no, gone = fiber.StatusOK, fiber.StatusCreated, fiber.StatusForbidden, fiber.StatusNotFound
	add := func(when string, want map[string][3]int, code string) {
		t.Helper()
		for as, w := range want {
			for i, scope := range []string{"", `"` + cv + `"`, `"` + cv + `","` + nlp + `"`} {
				c := code
				if w[i] == made {
					c = ""
				}
				wantStatus(t, fmt.Sprintf("%s: %s adds to %d", when, as, i), e.send(as, fiber.MethodPost, route, fmt.Sprintf(link, scope)), w[i], c)
			}
		}
	}
	// cvMember is in CV but not in NLP: not in both of the third.
	add("open", map[string][3]int{
		"leader": {made, made, made}, "yk": {made, made, made}, "cvLeader": {made, made, no}, "member": {made, no, no}, "cvMember": {made, made, no},
		"nlpMember": {made, no, no}, "outsider": {no, no, no}, "webLeader": {no, no, no}, "service": {no, no, no},
	}, "")
	theirs := route + "/" + e.resource("cvMember", fmt.Sprintf(link, `"`+cv+`"`))
	for _, c := range []struct {
		as         string
		get, patch int
	}{{"cvMember", ok, ok}, {"cvLeader", ok, ok}, {"leader", ok, ok}, {"yk", ok, ok}, {"dk", ok, no}, {"member", gone, gone}, {"nlpMember", gone, gone}, {"outsider", no, no}, {"service", no, no}} {
		got := e.send(c.as, fiber.MethodGet, theirs, "")
		wantStatus(t, c.as+" reads", got, c.get, "")
		if c.get == ok {
			if a := decode[resourceAnswer](t, got); a.Can["edit"] != (c.patch == ok) || a.AddedBy.FirstName != "cvMember" || a.SeasonID == nil {
				t.Errorf("%s reads %s", c.as, got.body)
			}
		}
		wantStatus(t, c.as+" changes", e.send(c.as, fiber.MethodPatch, theirs, `{"title":"Makale 2"}`), c.patch, "")
	}
	whole := route + "/" + e.resource("leader", fmt.Sprintf(link, ""))
	wantStatus(t, "another's", e.send("cvMember", fiber.MethodPatch, whole, `{"title":"x"}`), no, "")
	wantStatus(t, "another's archive", e.send("cvMember", fiber.MethodDelete, whole, ""), no, "")
	wantStatus(t, "to a Sub-team not theirs", e.send("cvMember", fiber.MethodPatch, theirs, `{"scope":["`+nlp+`"]}`), no, "")

	// The archive: gone for its readers, there for who may bring it back.
	wantStatus(t, "archive", e.send("cvMember", fiber.MethodDelete, theirs, ""), fiber.StatusNoContent, "")
	wantStatus(t, "archive again", e.send("cvMember", fiber.MethodDelete, theirs, ""), fiber.StatusNoContent, "")
	if strings.Contains(e.found("cvMember", ""), "Makale 2") || !strings.Contains(e.found("cvMember", "?archived=true"), "Makale 2") || strings.Contains(e.found("member", "?archived=true"), "Makale 2") {
		t.Error("the archived one is listed wrong")
	}
	wantStatus(t, "an archived one changes", e.send("cvMember", fiber.MethodPatch, theirs, `{"title":"x"}`), fiber.StatusConflict, workspace.CodeResourceArchived)
	wantStatus(t, "their own back", e.send("cvMember", fiber.MethodPatch, theirs, `{"archived":false}`), ok, "")
	// What a Leader archived its member neither sees nor brings back.
	wantStatus(t, "a Leader archives", e.send("cvLeader", fiber.MethodDelete, theirs, ""), fiber.StatusNoContent, "")
	wantStatus(t, "the member reads it", e.send("cvMember", fiber.MethodGet, theirs, ""), gone, "")
	wantStatus(t, "the member brings it back", e.send("cvMember", fiber.MethodPatch, theirs, `{"archived":false}`), gone, "")
	if strings.Contains(e.found("cvMember", "?archived=true"), "Makale 2") || !strings.Contains(e.found("cvLeader", "?archived=true"), "Makale 2") {
		t.Error("the one a Leader archived is listed wrong")
	}
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, theirs, `{"archived":false}`), ok, "")

	// The setting off: the managers alone, for what is there too.
	settings := "/v1/groups/" + e.ids[airlab] + "/settings"
	wantStatus(t, "a member closes it", e.send("member", fiber.MethodPut, settings, `{"memberResources":false}`), no, "")
	got := e.send("leader", fiber.MethodPut, settings, `{"memberResources":false}`)
	wantStatus(t, "close", got, ok, "")
	if !strings.Contains(string(got.body), `"memberResources":false`) || !strings.Contains(string(e.send("member", fiber.MethodGet, e.ws(airlab), "").body), `"memberResources":false`) {
		t.Fatalf("settings %s", got.body)
	}
	add("closed, managers", map[string][3]int{"leader": {made, made, made}, "yk": {made, made, made}}, "")
	wantStatus(t, "closed: a Sub-team's Leader in theirs", e.send("cvLeader", fiber.MethodPost, route, fmt.Sprintf(link, `"`+cv+`"`)), made, "")
	for _, as := range []string{"member", "cvMember", "cvLeader"} {
		wantStatus(t, "closed: "+as, e.send(as, fiber.MethodPost, route, fmt.Sprintf(link, "")), no, workspace.CodeResourcesClosed)
	}
	wantStatus(t, "closed: their own", e.send("cvMember", fiber.MethodPatch, theirs, `{"title":"x"}`), no, workspace.CodeResourcesClosed)
	wantStatus(t, "closed: read", e.send("cvMember", fiber.MethodGet, theirs, ""), ok, "")
}

// The library's content: a link, a note and their search; what a body
// breaks; the limits.
func TestWorkspaceResources(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	route := e.ws(airlab) + "/resources"
	course := e.course(`{"title":"Yol"}`, `{"title":"M"}`)
	module := course.Modules[0].ID
	e.resource("leader", `{"kind":"link","title":"ResNet makalesi","url":"https://example.org/resnet","tags":["#CNN","cnn","Görüntü İşleme"],"moduleId":"`+module+`"}`)
	e.now = e.now.Add(time.Minute)
	note := e.resource("member", `{"kind":"note","title":"Kurulum","note":"`+strings.Repeat("a", 299)+` IŞIK"}`)
	wantEqual(t, "all", e.found("member", ""), "Kurulum,ResNet makalesi")
	for query, want := range map[string]string{
		"?q=isik": "Kurulum", "?q=RESNET": "ResNet makalesi", "?q=GORUNTU": "ResNet makalesi", "?tag=cnn": "ResNet makalesi", "?tag=goruntu%20isleme": "ResNet makalesi",
		"?tag=goruntu": "", "?kind=note": "Kurulum", "?module=" + module: "ResNet makalesi", "?kind=file": "", "?q=yok": "",
	} {
		wantEqual(t, query, e.found("member", query), want)
	}
	for query, param := range map[string]string{"?kind=x": "kind", "?module=x": "module", "?q=" + strings.Repeat("a", 101): "q",
		"?q=%00": "q", "?q=a%FF": "q", "?tag=%00": "tag"} {
		if got := e.send("member", fiber.MethodGet, route+query, ""); got.status != 400 || !strings.Contains(string(got.body), `"param":"`+param+`"`) {
			t.Errorf("%s: %d %s", query, got.status, got.body)
		}
	}
	got := decode[resourceAnswer](t, e.send("cvMember", fiber.MethodGet, route+"/"+note, ""))
	if got.Note == nil || len(*got.Note) != 305 || !strings.HasSuffix(got.Excerpt, "…") || got.AddedBy.FirstName != "member" {
		t.Errorf("the note %+v", got)
	}

	const bad = fiber.StatusBadRequest
	for body, code := range map[string]string{
		`{"title":"x"}`: workspace.CodeFieldRequired, `{"kind":"video","title":"x"}`: workspace.CodeFieldInvalid,
		`{"kind":"link","title":"x"}`: workspace.CodeFieldRequired, `{"kind":"link","title":"x","url":"javascript:alert(1)"}`: workspace.CodeFieldInvalid,
		`{"kind":"link","title":"x","url":"https://x.test","note":"y"}`: workspace.CodeFieldInvalid, `{"kind":"note","title":"x"}`: workspace.CodeFieldRequired,
		`{"kind":"note","title":"x","note":"` + strings.Repeat("ü", 10001) + `"}`: workspace.CodeFieldTooLong, `{"kind":"file","title":"x"}`: workspace.CodeFieldRequired,
		`{"kind":"link","title":"x","url":"https://x.test","mediaId":"` + uuid.NewString() + `"}`:       workspace.CodeFieldInvalid,
		`{"kind":"note","title":"x","note":"y","tags":[" "]}`:                                           workspace.CodeFieldInvalid,
		`{"kind":"note","title":"x","note":"y","tags":["1","2","3","4","5","6","7","8","9","10","11"]}`: workspace.CodeFieldInvalid,
		`{"kind":"note","title":"x","note":"y","moduleId":"` + uuid.NewString() + `"}`:                  workspace.CodeModuleInvalid,
		`{"kind":"note","title":"x","note":"y","scope":["` + e.ids["/UYELER/ARGE/WEBLAB"] + `"]}`:       workspace.CodeScopeInvalid,
	} {
		wantStatus(t, body[:min(len(body), 90)], e.send("leader", fiber.MethodPost, route, body), bad, code)
	}
	wantStatus(t, "another kind", e.send("leader", fiber.MethodPatch, route+"/"+note, `{"kind":"link"}`), bad, workspace.CodeFieldInvalid)
	changed := decode[resourceAnswer](t, e.send("member", fiber.MethodPatch, route+"/"+note, `{"note":"kısa","tags":["kurulum"],"moduleId":"`+module+`"}`))
	if changed.Note == nil || *changed.Note != "kısa" || changed.ModuleID == nil || len(changed.Tags) != 1 {
		t.Errorf("changed %+v", changed)
	}
	if changed = decode[resourceAnswer](t, e.send("member", fiber.MethodPatch, route+"/"+note, `{"moduleId":null}`)); changed.ModuleID != nil || *changed.Note != "kısa" {
		t.Errorf("unlinked %+v", changed)
	}

	fill := func(n int, by string) {
		t.Helper()
		if _, err := e.pool.Exec(context.Background(), `INSERT INTO team_resources (id, team_group_id, kind, title, url, created_by)
			SELECT gen_random_uuid(), $1, 'link', 'x', 'https://x.test', $2 FROM generate_series(1, $3::int)`, e.ids[airlab], e.people[by], n); err != nil {
			t.Fatal(err)
		}
	}
	one := `{"kind":"link","title":"x","url":"https://x.test"}`
	fill(99, "member")
	wantStatus(t, "a member's 101st", e.send("member", fiber.MethodPost, route, one), fiber.StatusConflict, workspace.CodeTooManyOwnResources)
	wantStatus(t, "another's", e.send("cvMember", fiber.MethodPost, route, one), fiber.StatusCreated, "")
	// The archive makes room, and bringing one back takes it again.
	back := func(as string, status int, code string) {
		t.Helper()
		wantStatus(t, as+" brings one back", e.send(as, fiber.MethodPatch, route+"/"+note, `{"archived":false}`), status, code)
	}
	wantStatus(t, "archive one", e.send("member", fiber.MethodDelete, route+"/"+note, ""), fiber.StatusNoContent, "")
	wantStatus(t, "another in its place", e.send("member", fiber.MethodPost, route, one), fiber.StatusCreated, "")
	back("member", fiber.StatusConflict, workspace.CodeTooManyOwnResources)
	back("leader", fiber.StatusOK, "")
	fill(397, "leader")
	wantStatus(t, "the Team's 501st", e.send("leader", fiber.MethodPost, route, one), fiber.StatusConflict, workspace.CodeTooManyResources)
}

// during writes sql in a transaction, starts change, commits once change
// waits for it, and answers what change got: a change decided before
// somebody else's write and written after it.
func (e *workspaceEnv) during(change func() rawResponse, sql string, args ...any) rawResponse {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, one := range strings.Split(sql, ";") {
		if _, err := tx.Exec(ctx, one, args...); err != nil {
			e.t.Fatalf("%s: %v", one, err)
		}
	}
	got := make(chan rawResponse, 1)
	go func() { got <- change() }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting bool
		if err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			e.t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			e.t.Fatal("the change never waited")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
	return <-got
}

// Two writes at once: a change keeps what somebody else wrote to the fields
// it leaves out, a narrowed scope and an emptied note above all; one the
// caller may not make any more is refused; an acceptance sees that its
// module completes by task from now on.
func TestWorkspaceLearningWritesAtOnce(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv := e.ids[airlab+"/CV"]
	patch := func(as, path, body string) func() rawResponse {
		return func() rawResponse { return e.send(as, fiber.MethodPatch, e.ws(airlab)+path, body) }
	}
	course := e.course(`{"title":"Yol","summary":"eski"}`, `{"title":"M","summary":"eski"}`)
	module := course.Modules[0].ID
	got := e.during(patch("leader", "/courses/"+course.ID, `{"title":"Yol 2"}`),
		`UPDATE team_courses SET summary = 'yeni' WHERE id = $1;INSERT INTO team_course_scope (course_id, group_id) VALUES ($1, '`+cv+`')`, course.ID)
	wantStatus(t, "a course", got, fiber.StatusOK, "")
	if a := decode[courseAnswer](t, got); a.Title != "Yol 2" || len(a.Scope) != 1 || !strings.Contains(string(got.body), `"summary":"yeni"`) {
		t.Errorf("the course %s", got.body)
	}
	got = e.during(patch("leader", "/modules/"+module, `{"title":"M 2"}`), `UPDATE team_course_modules SET summary = 'yeni', starts_on = '2026-12-07' WHERE id = $1`, module)
	wantStatus(t, "a module", got, fiber.StatusOK, "")
	if m := decode[courseAnswer](t, got).Modules[0]; m.Title != "M 2" || m.StartsOn == nil || *m.StartsOn != "2026-12-07" {
		t.Errorf("the module %s", got.body)
	}

	note := e.resource("member", `{"kind":"note","title":"Not","note":"eski"}`)
	got = e.during(patch("member", "/resources/"+note, `{"title":"Not 2"}`), `UPDATE team_resources SET note = 'yeni', tags = '{cnn}' WHERE id = $1`, note)
	wantStatus(t, "a resource", got, fiber.StatusOK, "")
	if r := decode[resourceAnswer](t, got); r.Title != "Not 2" || r.Note == nil || *r.Note != "yeni" || len(r.Tags) != 1 {
		t.Errorf("the resource %s", got.body)
	}
	// Narrowed to CV meanwhile, it is not the member's to read any more.
	got = e.during(patch("member", "/resources/"+note, `{"title":"Not 3"}`),
		`UPDATE team_resources SET title = 'CV notu' WHERE id = $1;INSERT INTO team_resource_scope (resource_id, group_id) VALUES ($1, '`+cv+`')`, note)
	wantStatus(t, "a narrowed one", got, fiber.StatusNotFound, "")
	wantEqual(t, "the narrowed one", e.found("leader", "?kind=note")+"|"+e.found("nlpMember", "?kind=note"), "CV notu|")

	path := e.course(`{"title":"Ödevli"}`, `{"title":"Görev"}`)
	task := e.published(`{"title":"Ödev","dueAt":"2026-12-08T20:59:00Z","submissionType":"text","moduleId":"` + path.Modules[0].ID + `"}`)
	wantStatus(t, "submit", e.send("member", fiber.MethodPost, task+"/submission", `{"text":"bitti"}`), fiber.StatusCreated, "")
	own := e.assignmentOf(task, "member")
	got = e.during(func() rawResponse {
		return e.send("leader", fiber.MethodPost, own+"/review", `{"version":1,"decision":"accept"}`)
	}, `UPDATE team_course_modules SET completion = 'task' WHERE id = $1`, path.Modules[0].ID)
	wantStatus(t, "accept", got, fiber.StatusOK, "")
	wantEqual(t, "accepted while it turned to task", e.courses("member", "")["Ödevli"].order(), "Görev:task")
}

// office is an Office package of the main part and its content type.
func officeFile(t *testing.T, part, contentType string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, body := range map[string]string{
		"[Content_Types].xml": `<Types><Override PartName="/` + part + `" ContentType="` + contentType + `"/></Types>`, part: "<x/>",
	} {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

const pptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation"

// Files: the caller's own team_resource upload, linked once; a read link for
// who reads the resource, once the scan is clean; a presentation is one.
func TestWorkspaceResourceFiles(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv := e.ids[airlab+"/CV"]
	route := e.ws(airlab) + "/resources"
	slides := officeFile(t, "ppt/presentation.xml", pptx+".main+xml")
	upload := func(as string) string {
		t.Helper()
		got := e.uploadPurpose(as, media.PurposeTeamResource, "sunum.pptx", slides)
		wantStatus(t, as+" uploads", got, fiber.StatusCreated, "")
		return decode[struct {
			ID string `json:"id"`
		}](t, got).ID
	}
	file := func(id string) string {
		return `{"kind":"file","title":"Sunum","mediaId":"` + id + `","scope":["` + cv + `"]}`
	}
	mine := upload("cvMember")
	for name, id := range map[string]string{"another's": upload("cvLeader"), "none": uuid.NewString(), "a task's file": e.uploaded("cvMember")} {
		wantStatus(t, name, e.send("cvMember", fiber.MethodPost, route, file(id)), fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid)
	}
	resource := route + "/" + e.resource("cvMember", file(mine))
	wantStatus(t, "linked twice", e.send("cvMember", fiber.MethodPost, route, file(mine)), fiber.StatusUnprocessableEntity, workspace.CodeFileInvalid)
	wantStatus(t, "another file", e.send("cvMember", fiber.MethodPatch, resource, `{"mediaId":"`+upload("cvMember")+`"}`), fiber.StatusBadRequest, workspace.CodeFieldInvalid)
	wantStatus(t, "a link while scanning", e.send("cvMember", fiber.MethodPost, resource+"/link", ""), fiber.StatusConflict, "media_scanning")
	e.scanClean()
	for as, status := range map[string]int{"cvMember": 201, "cvLeader": 201, "leader": 201, "dk": 201, "nlpMember": 404, "member": 404, "outsider": 403} {
		wantStatus(t, as+"'s link", e.send(as, fiber.MethodPost, resource+"/link", ""), status, "")
	}
	if a := decode[resourceAnswer](t, e.send("cvLeader", fiber.MethodGet, resource, "")); a.File == nil || a.File.Type != pptx || a.File.Scan != workspace.ScanClean || a.File.Name != "sunum.pptx" {
		t.Errorf("the file %+v", a.File)
	}
	// The same slides in a submission stay the ZIP they always were.
	got := e.uploadFile("cvMember", "sunum.pptx", slides)
	wantStatus(t, "slides for a task", got, fiber.StatusCreated, "")
	if !strings.Contains(string(got.body), "application/zip") {
		t.Errorf("slides for a task: %s", got.body)
	}
	wantStatus(t, "a web page", e.uploadPurpose("cvMember", media.PurposeTeamResource, "x.html", []byte("<html></html>")), fiber.StatusUnsupportedMediaType, "")

	// Without its file (the retention sweep) the resource stays.
	if _, err := e.pool.Exec(context.Background(), `UPDATE team_resources SET media_id = NULL, file_removed_at = now()`); err != nil {
		t.Fatal(err)
	}
	if a := decode[resourceAnswer](t, e.send("cvMember", fiber.MethodGet, resource, "")); a.File != nil || !a.FileRemoved {
		t.Errorf("without the file %+v", a)
	}
	wantStatus(t, "a link to no file", e.send("cvMember", fiber.MethodPost, resource+"/link", ""), fiber.StatusNotFound, "")
	off := newWorkspaceEnv(t, "")
	wantStatus(t, "an upload with the workspace off", off.uploadPurpose("member", media.PurposeTeamResource, "sunum.pptx", slides), fiber.StatusForbidden, "purpose_forbidden")
}

// Off, or for a Team the pilot does not name, the routes are 404.
func TestWorkspaceLearningSwitch(t *testing.T) {
	t.Parallel()
	for mode, path := range map[string]string{"": airlab, "pilot": "/UYELER/ARGE/WEBLAB"} {
		e := newWorkspaceEnv(t, mode)
		id := "/" + uuid.NewString()
		for _, r := range [][3]string{
			{fiber.MethodGet, "/courses", ""}, {fiber.MethodPost, "/courses", `{"title":"x"}`}, {fiber.MethodPatch, "/courses" + id, `{"title":"x"}`},
			{fiber.MethodPost, "/courses" + id + "/modules", `{"title":"x"}`}, {fiber.MethodGet, "/courses" + id + "/progress", ""},
			{fiber.MethodPatch, "/modules" + id, `{"title":"x"}`}, {fiber.MethodPut, "/modules" + id + "/progress", ""}, {fiber.MethodDelete, "/modules" + id + "/progress", ""},
			{fiber.MethodGet, "/resources", ""}, {fiber.MethodPost, "/resources", `{"kind":"note","title":"x","note":"y"}`}, {fiber.MethodGet, "/resources" + id, ""},
			{fiber.MethodPatch, "/resources" + id, `{"title":"x"}`}, {fiber.MethodDelete, "/resources" + id, ""}, {fiber.MethodPost, "/resources" + id + "/link", ""},
		} {
			wantStatus(t, mode+" "+r[0]+" "+r[1], e.send("admin", r[0], e.ws(path)+r[1], r[2]), fiber.StatusNotFound, "")
		}
	}
}
