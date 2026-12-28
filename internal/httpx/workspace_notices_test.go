package httpx_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type noticeAnswer struct {
	ID          string     `json:"id"`
	TeamID      string     `json:"teamId"`
	Body        string     `json:"body"`
	PinnedUntil *time.Time `json:"pinnedUntil"`
	Pinned      bool       `json:"pinned"`
	Scope       []string   `json:"scope"`
	Author      *struct {
		UserID uuid.UUID `json:"userId"`
	} `json:"author"`
	CreatedAt  time.Time       `json:"createdAt"`
	ArchivedAt *time.Time      `json:"archivedAt"`
	Can        map[string]bool `json:"can"`
	Team       struct {
		Code string `json:"code"`
	} `json:"team"`
}

// notice writes a notice in AIRLAB and answers its route.
func (e *workspaceEnv) notice(as, body string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodPost, e.ws(airlab)+"/notices", body)
	wantStatus(e.t, "notice "+body, got, fiber.StatusCreated, "")
	return e.ws(airlab) + "/notices/" + decode[noticeAnswer](e.t, got).ID
}

func noticeBodies(all []noticeAnswer) string {
	var out []string
	for _, n := range all {
		out = append(out, n.Body)
	}
	return strings.Join(out, ",")
}

// noticesAs lists the notices as somebody, by their texts.
func (e *workspaceEnv) noticesAs(as, query string) string {
	e.t.Helper()
	got := e.send(as, fiber.MethodGet, e.ws(airlab)+"/notices"+query, "")
	wantStatus(e.t, as+" lists "+query, got, fiber.StatusOK, "")
	return noticeBodies(decode[[]noticeAnswer](e.t, got))
}

// Who writes and who reads a notice: the managers of its scope write, the
// people of its scope and the Privileged readers read.
func TestWorkspaceNoticesWho(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	path, cv := e.ws(airlab)+"/notices", e.ids[airlab+"/CV"]
	const no, ok, made = fiber.StatusForbidden, fiber.StatusOK, fiber.StatusCreated
	for _, c := range []struct {
		as              string
		whole, sub, get int
	}{
		{"leader", made, made, ok}, {"yk", made, made, ok}, {"admin", made, made, ok}, {"cvLeader", no, made, ok},
		{"member", no, no, ok}, {"cvMember", no, no, ok}, {"dk", no, no, ok}, {"webLeader", no, no, no}, {"outsider", no, no, no}, {"service", no, no, no},
	} {
		for what, call := range map[string]struct {
			method, body string
			want         int
		}{
			"whole": {fiber.MethodPost, `{"body":"x"}`, c.whole}, "CV's": {fiber.MethodPost, `{"body":"x","scope":["` + cv + `"]}`, c.sub}, "list": {fiber.MethodGet, "", c.get},
		} {
			code := ""
			if call.want == no {
				code = "workspace_forbidden"
			}
			wantStatus(t, c.as+" "+what, e.send(c.as, call.method, path, call.body), call.want, code)
		}
	}
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM team_notices`); err != nil {
		t.Fatal(err)
	}

	whole := e.notice("leader", `{"body":"herkese"}`)
	e.now = e.now.Add(time.Minute)
	sub := e.notice("cvLeader", `{"body":"CV'ye","scope":["`+cv+`"]}`)
	for as, want := range map[string]string{
		"leader": "CV'ye,herkese", "yk": "CV'ye,herkese", "dk": "CV'ye,herkese", "cvLeader": "CV'ye,herkese", "cvMember": "CV'ye,herkese",
		"member": "herkese", "nlpMember": "herkese",
	} {
		if got := e.noticesAs(as, ""); got != want {
			t.Errorf("%s reads %q, want %q", as, got, want)
		}
	}
	for _, c := range []struct {
		as, route string
		status    int
		code      string
	}{
		{"member", whole, no, "workspace_forbidden"}, {"cvLeader", whole, no, "workspace_forbidden"}, {"dk", whole, no, "workspace_forbidden"},
		{"member", sub, fiber.StatusNotFound, "workspace_not_found"}, {"outsider", sub, no, "workspace_forbidden"},
		{"leader", e.ws(airlab) + "/notices/" + uuid.NewString(), fiber.StatusNotFound, "workspace_not_found"},
		{"leader", e.ws(airlab) + "/notices/x", fiber.StatusNotFound, "workspace_not_found"},
		{"leader", e.ws(weblab) + "/notices/" + sub[strings.LastIndex(sub, "/")+1:], fiber.StatusNotFound, "workspace_not_found"},
	} {
		wantStatus(t, c.as+" patches "+c.route, e.send(c.as, fiber.MethodPatch, c.route, `{"body":"y"}`), c.status, c.code)
		wantStatus(t, c.as+" archives "+c.route, e.send(c.as, fiber.MethodDelete, c.route, ""), c.status, c.code)
	}
	// A Sub-team's Leader does not widen their notice to the Team.
	wantStatus(t, "widened", e.send("cvLeader", fiber.MethodPatch, sub, `{"scope":[]}`), no, "workspace_forbidden")
	wantStatus(t, "narrowed", e.send("leader", fiber.MethodPatch, whole, `{"scope":["`+e.ids[airlab+"/NLP"]+`"]}`), ok, "")
	if got := e.noticesAs("member", ""); got != "" {
		t.Errorf("a member outside the new scope reads %q", got)
	}
}

// A notice's rules, its pin, its archive and "İşlerim".
func TestWorkspaceNotices(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	path := e.ws(airlab) + "/notices"
	for what, c := range map[string]struct{ body, code string }{
		"no text":          {`{}`, "field_required"},
		"an empty text":    {`{"body":" \n "}`, "field_required"},
		"a long text":      {`{"body":"` + strings.Repeat("ş", workspace.MaxNotice+1) + `"}`, "field_too_long"},
		"a past pin":       {`{"body":"x","pinnedUntil":"2026-12-01T09:00:00Z"}`, "field_invalid"},
		"a far pin":        {`{"body":"x","pinnedUntil":"2028-01-01T09:00:00Z"}`, "field_invalid"},
		"born archived":    {`{"body":"x","archived":true}`, "field_invalid"},
		"another Team":     {`{"body":"x","scope":["` + e.ids[weblab] + `"]}`, "scope_invalid"},
		"an unknown field": {`{"body":"x","title":"y"}`, "invalid_body"},
	} {
		wantStatus(t, what, e.send("leader", fiber.MethodPost, path, c.body), fiber.StatusBadRequest, c.code)
	}
	wantStatus(t, "another archived", e.send("leader", fiber.MethodGet, path+"?archived=1", ""), fiber.StatusBadRequest, "invalid_query")

	first := e.notice("leader", `{"body":"  `+strings.Repeat("ş", workspace.MaxNotice-1)+`1 "}`)
	wantStatus(t, "shorter", e.send("leader", fiber.MethodPatch, first, `{"body":"bir"}`), fiber.StatusOK, "")
	e.now = e.now.Add(time.Hour)
	e.notice("leader", `{"body":"iki"}`)
	e.now = e.now.Add(time.Hour)
	pinned := decode[noticeAnswer](t, e.send("leader", fiber.MethodPatch, first, `{"pinnedUntil":"2026-12-03T09:00:00Z"}`))
	if !pinned.Pinned || pinned.PinnedUntil == nil || pinned.Body != "bir" || pinned.TeamID != e.ids[airlab] || len(pinned.Scope) != 0 ||
		pinned.Author == nil || pinned.Author.UserID != e.people["leader"] || !pinned.Can["edit"] || !pinned.CreatedAt.Equal(workspaceNow) {
		t.Errorf("pinned %+v", pinned)
	}
	work := func(as string) []noticeAnswer {
		t.Helper()
		got := e.send(as, fiber.MethodGet, "/v1/users/me/work", "")
		wantStatus(t, as+"'s work", got, fiber.StatusOK, "")
		return decode[struct {
			Notices []noticeAnswer `json:"notices"`
		}](t, got).Notices
	}
	if got := e.noticesAs("member", ""); got != "bir,iki" {
		t.Errorf("pinned first: %q", got)
	}
	if got := work("member"); noticeBodies(got) != "bir,iki" || got[0].Team.Code != "AIRLAB" || got[0].Can["edit"] {
		t.Errorf("work %+v", got)
	}
	if got := work("outsider"); got == nil || len(got) != 0 {
		t.Errorf("outsider's work %+v", got)
	}
	// The pin ends on its own.
	e.now = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	if got := e.noticesAs("member", ""); got != "iki,bir" {
		t.Errorf("the pin is over: %q", got)
	}
	// Two weeks on, only a pinned one stays in "İşlerim"; the list has both.
	e.now = workspaceNow.Add(workspace.WorkNoticeWindow + 2*time.Hour)
	if got := work("member"); len(got) != 0 {
		t.Errorf("two weeks on %+v", got)
	}
	wantStatus(t, "pinned again", e.send("leader", fiber.MethodPatch, first, `{"pinnedUntil":"2026-12-30T09:00:00Z"}`), fiber.StatusOK, "")
	if got := noticeBodies(work("member")); got != "bir" {
		t.Errorf("pinned again %q", got)
	}
	unpinned := decode[noticeAnswer](t, e.send("leader", fiber.MethodPatch, first, `{"pinnedUntil":null}`))
	if unpinned.Pinned || unpinned.PinnedUntil != nil {
		t.Errorf("unpinned %+v", unpinned)
	}

	// Archived: gone from the lists, its managers' to read and bring back.
	for range 2 {
		wantStatus(t, "archive", e.send("leader", fiber.MethodDelete, first, ""), fiber.StatusNoContent, "")
	}
	if got := e.noticesAs("leader", ""); got != "iki" {
		t.Errorf("after the archive %q", got)
	}
	for as, want := range map[string]string{"leader": "bir", "dk": "bir", "member": "", "cvLeader": ""} {
		if got := e.noticesAs(as, "?archived=true"); got != want {
			t.Errorf("%s's archive %q, want %q", as, got, want)
		}
	}
	wantStatus(t, "a member's archived one", e.send("member", fiber.MethodPatch, first, `{"archived":false}`), fiber.StatusNotFound, "workspace_not_found")
	wantStatus(t, "an archived one", e.send("leader", fiber.MethodPatch, first, `{"body":"x"}`), fiber.StatusConflict, "notice_archived")
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, first, `{"archived":false}`), fiber.StatusOK, "")
	if got := e.noticesAs("member", ""); got != "iki,bir" {
		t.Errorf("back %q", got)
	}

	// Who wrote it is nobody once their account is being erased.
	if _, err := e.pool.Exec(context.Background(), `UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now(), updated_at = now() WHERE id = $1`, e.people["leader"]); err != nil {
		t.Fatal(err)
	}
	if list := decode[[]noticeAnswer](t, e.send("dk", fiber.MethodGet, path, "")); len(list) != 2 || list[0].Author != nil || list[0].Body == "" {
		t.Errorf("after the erasure began %+v", list)
	}
	// No Team audit row tells of a notice.
	if rows := e.audit.Rows(); len(rows) != 0 {
		t.Errorf("audit rows %+v", rows)
	}
}

// A Team keeps at most 500 notices, archived ones aside; ten at most reach
// "İşlerim", a hundred the list.
func TestWorkspaceNoticesBounds(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO team_notices (id, team_group_id, body, created_at, archived_at)
		SELECT gen_random_uuid(), $1, 'n', $2, CASE WHEN n > $3 THEN $2::timestamptz END FROM generate_series(1, $3 + 1) n`,
		e.ids[airlab], e.now, workspace.MaxNotices); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "one more", e.send("leader", fiber.MethodPost, e.ws(airlab)+"/notices", `{"body":"x"}`), fiber.StatusConflict, "too_many_notices")
	archived := decode[[]noticeAnswer](t, e.send("leader", fiber.MethodGet, e.ws(airlab)+"/notices?archived=true", ""))
	if len(archived) != 1 {
		t.Fatalf("archived %+v", archived)
	}
	back := e.ws(airlab) + "/notices/" + archived[0].ID
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, back, `{"archived":false}`), fiber.StatusConflict, "too_many_notices")
	if got := decode[[]noticeAnswer](t, e.send("member", fiber.MethodGet, e.ws(airlab)+"/notices", "")); len(got) != 100 {
		t.Errorf("%d listed", len(got))
	}
	got := decode[struct {
		Notices []noticeAnswer `json:"notices"`
	}](t, e.send("member", fiber.MethodGet, "/v1/users/me/work", ""))
	if len(got.Notices) != workspace.WorkNoticeLimit {
		t.Errorf("%d in the work", len(got.Notices))
	}
}

// A change decided before somebody else narrowed the scope or archived the
// notice is decided again.
func TestWorkspaceNoticeChangedMeanwhile(t *testing.T) {
	t.Parallel()
	e := newWorkspaceEnv(t, "pilot")
	cv, nlp := e.ids[airlab+"/CV"], e.ids[airlab+"/NLP"]
	route := e.notice("leader", `{"body":"CV'ye","scope":["`+cv+`"]}`)
	id := route[strings.LastIndex(route, "/")+1:]
	edit := func() rawResponse { return e.send("cvLeader", fiber.MethodPatch, route, `{"body":"yeni"}`) }
	got := e.during(edit, `UPDATE team_notices SET archived_at = now() WHERE id = '`+id+`'`)
	wantStatus(t, "archived meanwhile", got, fiber.StatusConflict, "notice_archived")
	wantStatus(t, "back", e.send("leader", fiber.MethodPatch, route, `{"archived":false}`), fiber.StatusOK, "")
	got = e.during(edit, `UPDATE team_notices SET updated_at = now() WHERE id = '`+id+`'; UPDATE team_notice_scope SET group_id = '`+nlp+`' WHERE notice_id = '`+id+`'`)
	wantStatus(t, "moved meanwhile", got, fiber.StatusNotFound, "workspace_not_found")
	if got := e.noticesAs("nlpMember", ""); got != "CV'ye" {
		t.Errorf("after both %q", got)
	}
}

// With TEAM_NOTICES off, every notice route is 404, "İşlerim" has none and
// the capabilities say so; the workspace itself stays open.
func TestWorkspaceNoticesOff(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"off", "on"} {
		e := newWorkspaceEnvNotices(t, "pilot", mode)
		if _, err := e.pool.Exec(context.Background(), `INSERT INTO team_notices (id, team_group_id, body, created_at) VALUES ($1, $2, 'eski', $3)`,
			uuid.New(), e.ids[airlab], e.now); err != nil {
			t.Fatal(err)
		}
		caps := e.send("member", fiber.MethodGet, "/v1/users/me/capabilities", "")
		work := e.send("member", fiber.MethodGet, "/v1/users/me/work", "")
		wantStatus(t, mode+" work", work, fiber.StatusOK, "")
		on := mode == "on"
		if got := strings.Contains(string(caps.body), `"teamNotices":true`); got != on {
			t.Errorf("%s: capabilities %s", mode, caps.body)
		}
		if got := strings.Contains(string(work.body), `"notices":[]`); got == on {
			t.Errorf("%s: work %s", mode, work.body)
		}
		if on {
			continue
		}
		route := e.ws(airlab) + "/notices"
		for method, target := range map[string]string{fiber.MethodGet: route, fiber.MethodPost: route,
			fiber.MethodPatch: route + "/" + uuid.NewString(), fiber.MethodDelete: route + "/" + uuid.NewString()} {
			body := ""
			if method == fiber.MethodPost || method == fiber.MethodPatch {
				body = `{"body":"x"}`
			}
			wantStatus(t, method, e.send("leader", method, target, body), fiber.StatusNotFound, "workspace_not_found")
		}
	}
}
