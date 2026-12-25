package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// noticeEnv is the workspace with its task notices on, sent to a SkyNotify
// that keeps what it was asked.
type noticeEnv struct {
	*workspaceEnv
	prefs *commpref.Service
	sky   *mail.SkyNotify
	// notices are the worker's own deliverers.
	notices *workspace.TaskNotices
	worker  *mailoutbox.Worker
	sent    []sentNotice
	status  int
	// during runs once while a notice is being sent, before it is taken.
	during func()
}

type sentNotice struct {
	Type       string `json:"type"`
	Recipients []struct {
		Sub      uuid.UUID `json:"sub"`
		Email    string    `json:"email"`
		Name     string    `json:"name"`
		Channels []string  `json:"allowed_channels"`
	} `json:"recipients"`
	Variables map[string]string       `json:"variables"`
	Source    mail.NotificationSource `json:"source"`
	key       string
	raw       string
}

func newNoticeEnv(t *testing.T) *noticeEnv {
	t.Helper()
	e := &noticeEnv{workspaceEnv: newWorkspaceEnv(t, "pilot"), status: http.StatusCreated}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		n := sentNotice{key: r.Header.Get("Idempotency-Key"), raw: string(raw)}
		if err := json.Unmarshal(raw, &n); err != nil {
			t.Errorf("body %s: %v", raw, err)
		}
		if during := e.during; during != nil {
			e.during = nil
			during()
		}
		if e.status < 300 {
			e.sent = append(e.sent, n)
		}
		w.WriteHeader(e.status)
	}))
	t.Cleanup(srv.Close)
	sky := &mail.SkyNotify{BaseURL: srv.URL, Tokens: mail.StaticToken("tok"), HTTP: srv.Client()}
	e.prefs = commpref.NewService(commpref.TestConfig(make([]byte, 32), "https://api.example.test"), commpref.NewMemoryStore(), e.dir, authz.DefaultPrivilegedRoots())
	notices, err := workspace.NewTaskNotices(e.svc, sky, e.prefs)
	if err != nil {
		t.Fatal(err)
	}
	e.notices, e.sky = notices, sky
	e.store.NotifyTasks(true)
	e.worker = mailoutbox.NewWorker(mailoutbox.NewPostgresStore(e.pool), map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindTaskAssigned: notices.Assigned(), mailoutbox.KindTaskReviewed: notices.Reviewed(),
	}, t.Logf)
	return e
}

// pass lets the two minutes pass, sends what is due and answers it.
func (e *noticeEnv) pass() []sentNotice {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE mail_outbox SET next_attempt_at = now() - interval '1 second' WHERE done_at IS NULL`); err != nil {
		e.t.Fatal(err)
	}
	e.delegation.ForgetAll()
	e.sent = nil
	if _, err := e.worker.Pass(context.Background(), 50); err != nil {
		e.t.Fatal(err)
	}
	return e.sent
}

// waiting counts the rows still to be sent.
func (e *noticeEnv) waiting() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// told checks that exactly who got typ, each once.
func (e *noticeEnv) told(step string, got []sentNotice, typ string, who ...string) {
	e.t.Helper()
	var names []string
	for _, n := range got {
		if n.Type != typ || len(n.Recipients) != 1 {
			e.t.Fatalf("%s: %s", step, n.raw)
		}
		for name, id := range e.people {
			if id == n.Recipients[0].Sub {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	slices.Sort(who)
	if !slices.Equal(names, who) {
		e.t.Fatalf("%s: told %v, want %v", step, names, who)
	}
}

func (e *noticeEnv) ok(as, method, route, body string) {
	e.t.Helper()
	if got := e.send(as, method, route, body); got.status >= 300 {
		e.t.Fatalf("%s %s %s: %d %s", as, method, route, got.status, got.body)
	}
}

const noticeTask = `{"title":"Haftalık okuma","dueAt":"2026-12-08T20:59:00Z","submissionType":"none"`

// A published task tells each person it is assigned to once, two minutes
// later, and not its Leader; a draft tells nobody.
func TestWorkspaceTaskNoticeOfAnAssignment(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	route := e.task("leader", noticeTask+`}`)
	if n := e.waiting(); n != 0 {
		t.Fatalf("a draft queued %d", n)
	}
	e.ok("leader", fiber.MethodPost, route+"/publish", "")
	if n, err := e.worker.Pass(t.Context(), 50); err != nil || n != 0 {
		t.Fatalf("%d sent before the two minutes (%v)", n, err)
	}
	var early, late bool
	if err := e.pool.QueryRow(t.Context(), `SELECT bool_or(next_attempt_at < created_at + interval '2 minutes'), bool_or(next_attempt_at > created_at + interval '2 minutes 1 second')
		FROM mail_outbox`).Scan(&early, &late); err != nil || early || late {
		t.Fatalf("due early %v late %v (%v)", early, late, err)
	}
	got := e.pass()
	e.told("publish", got, "team.task.assigned", "member", "cvMember", "nlpMember", "dk")
	id := route[strings.LastIndex(route, "/")+1:]
	keys := map[string]bool{}
	for _, n := range got {
		keys[n.key] = true
		want := map[string]string{"TeamName": "AIRLAB", "TeamId": e.ids[airlab], "TaskTitle": "Haftalık okuma", "TeamTaskId": id, "DueAt": "08.12.2026 23:59"}
		if len(n.Variables) != len(want) {
			t.Fatalf("variables %s", n.raw)
		}
		for k, v := range want {
			if n.Variables[k] != v {
				t.Fatalf("%s = %q, want %q", k, n.Variables[k], v)
			}
		}
		if n.Source != (mail.NotificationSource{Kind: "team_task", Ref: id}) || n.Recipients[0].Email != "" || n.Recipients[0].Name != "" ||
			!slices.Equal(n.Recipients[0].Channels, []string{"email"}) || !strings.HasPrefix(n.key, "core-mail-outbox:task_assigned:") {
			t.Fatalf("notice %s under %s", n.raw, n.key)
		}
	}
	if len(keys) != 4 {
		t.Fatalf("%d keys for 4 people", len(keys))
	}
	e.told("again", e.pass(), "")
}

// The Leader who publishes a task for themself too is told nothing; the
// other Leaders of it are.
func TestWorkspaceTaskNoticeIsNotForThePublisher(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	e.published(noticeTask + `,"people":["` + e.people["leader"].String() + `","` + e.people["cvLeader"].String() + `"]}`)
	e.told("publish", e.pass(), "team.task.assigned", "cvLeader")
}

// Who joins the scope after the publish is told once, whichever opened
// theirs: the job or their own first read of the task.
func TestWorkspaceTaskNoticeOfALaterAssignment(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	route := e.published(noticeTask + `}`)
	e.pass()
	for _, who := range []string{"outsider", "webLeader"} {
		if err := e.dir.AddMember(t.Context(), e.ids[airlab], e.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	e.delegation.ForgetAll()
	e.ok("webLeader", fiber.MethodGet, route, "")
	e.ok("webLeader", fiber.MethodGet, route, "")
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d waiting after the first read, want 1", n)
	}
	e.svc.RunOnce(t.Context())
	e.svc.RunOnce(t.Context())
	e.told("joined", e.pass(), "team.task.assigned", "outsider", "webLeader")
}

// What was undone within the two minutes tells nobody: the state when it is
// sent counts.
func TestWorkspaceTaskNoticeOfAnAssignmentUndone(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	route := e.published(noticeTask + `}`)
	e.ok("leader", fiber.MethodPatch, e.assignmentOf(route, "member"), `{"excused":true}`)
	e.ok("cvMember", fiber.MethodPost, route+"/submission", `{}`)
	if err := e.dir.RemoveMember(t.Context(), e.ids[airlab+"/NLP"], e.people["nlpMember"]); err != nil {
		t.Fatal(err)
	}
	e.told("excused, handed in, left the Team", e.pass(), "team.task.assigned", "dk")
	route = e.published(noticeTask + `}`)
	e.ok("leader", fiber.MethodPost, route+"/archive", "")
	e.told("archived", e.pass(), "")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d rows still wait", n)
	}

	// An account being erased, and SkyNotify not answering: tried again
	// under the same key.
	route = e.published(noticeTask + `,"people":["` + e.people["member"].String() + `","` + e.people["cvMember"].String() + `"]}`)
	if _, err := e.pool.Exec(t.Context(), `UPDATE users SET account_state = 'anonymized' WHERE id = $1`, e.people["member"]); err != nil {
		t.Fatal(err)
	}
	e.status = http.StatusServiceUnavailable
	e.told("no answer", e.pass(), "")
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d wait for SkyNotify, want cvMember's", n)
	}
	e.status = http.StatusCreated
	e.told("tried again", e.pass(), "team.task.assigned", "cvMember")
}

// A review tells the submission's owner what it says after the last change:
// nothing of who reviewed, the score or the comment.
func TestWorkspaceTaskNoticeOfAReview(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	route := e.published(`{"title":"Haftalık okuma","dueAt":"2026-12-08T20:59:00Z","submissionType":"none","maxScore":10}`)
	e.pass()
	review := e.assignmentOf(route, "member") + "/review"
	submit := func() { t.Helper(); e.ok("member", fiber.MethodPost, route+"/submission", `{}`) }
	submit()
	if n := e.waiting(); n != 0 {
		t.Fatalf("a submission queued %d", n)
	}
	// Returned with the person's own later due.
	e.ok("leader", fiber.MethodPost, review, `{"version":1,"decision":"return","comment":"Gizli yorum","score":7,"dueAt":"2026-12-10T20:59:00Z"}`)
	got := e.pass()
	e.told("return", got, "team.task.returned", "member")
	if n := got[0]; n.Variables["DueAt"] != "10.12.2026 23:59" || len(n.Variables) != 5 || strings.Contains(n.raw, "Gizli yorum") ||
		strings.Contains(n.raw, e.people["leader"].String()) || strings.Contains(n.raw, `"7"`) {
		t.Fatalf("notice %s", n.raw)
	}
	// Changed within the two minutes: the last decision, once.
	submit()
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"return","comment":"Eksik"}`)
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"accept","score":9}`)
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d wait after a changed decision, want 1", n)
	}
	e.told("changed", e.pass(), "team.task.reviewed", "member")

	// Changed while the first is being sent: the second goes after it.
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"accept","score":8}`)
	e.during = func() {
		e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"return","comment":"Yeniden"}`)
	}
	e.told("while sending", e.pass(), "team.task.reviewed", "member")
	e.told("the change", e.pass(), "team.task.returned", "member")

	// Changed once a worker holds the first and before it reads: the first
	// must not say the second's words, which would then go twice.
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"accept","score":8}`)
	var row, ref uuid.UUID
	if err := e.pool.QueryRow(t.Context(), `SELECT id, ref_id FROM mail_outbox WHERE done_at IS NULL`).Scan(&row, &ref); err != nil {
		t.Fatal(err)
	}
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"accept","score":10}`)
	e.sent = nil
	if err := e.notices.Reviewed().DeliverMail(t.Context(), ref, mailoutbox.IdempotencyKey(mailoutbox.KindTaskReviewed, row)); !errors.Is(err, mailoutbox.ErrNothingToSend) || len(e.sent) != 0 {
		t.Fatalf("a replaced row: %v, %d sent", err, len(e.sent))
	}
	e.told("its replacement", e.pass(), "team.task.reviewed", "member")

	// Answered before it went; then gone from the Team.
	e.ok("leader", fiber.MethodPost, review, `{"version":2,"decision":"return","comment":"Yine"}`)
	submit()
	e.told("a newer version", e.pass(), "")
	e.ok("leader", fiber.MethodPost, review, `{"version":3,"decision":"accept"}`)
	if err := e.dir.RemoveMember(t.Context(), e.ids[airlab], e.people["member"]); err != nil {
		t.Fatal(err)
	}
	e.told("left the Team", e.pass(), "")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d rows still wait", n)
	}
}

// The person's own review is refused, so it tells nobody.
func TestWorkspaceTaskNoticeOfOnesOwnReview(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	route := e.published(noticeTask + `,"people":["` + e.people["leader"].String() + `"]}`)
	e.ok("leader", fiber.MethodPost, route+"/submission", `{}`)
	wantStatus(t, "own review", e.send("leader", fiber.MethodPost, e.assignmentOf(route, "leader")+"/review", `{"version":1,"decision":"accept"}`), fiber.StatusForbidden, "")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d queued", n)
	}
}

// The Team's work turned off takes the e-mail away and leaves the inbox; the
// News master switch and another Team's switch change nothing.
func TestWorkspaceTaskNoticeFollowsThePreference(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	off := false
	set := func(who string, c commpref.Category) {
		t.Helper()
		if _, err := e.prefs.Update(t.Context(), e.people[who], []commpref.Change{{Channel: commpref.ChannelEmail, Category: c, Enabled: &off}}); err != nil {
			t.Fatal(err)
		}
	}
	set("cvMember", commpref.Team(e.ids[airlab], commpref.KindTeamWork))
	set("nlpMember", commpref.Master())
	e.published(noticeTask + `}`)
	got := e.pass()
	e.told("publish", got, "team.task.assigned", "member", "cvMember", "nlpMember", "dk")
	for _, n := range got {
		want := []string{"email"}
		if n.Recipients[0].Sub == e.people["cvMember"] {
			want = []string{}
		}
		if n.Recipients[0].Channels == nil || !slices.Equal(n.Recipients[0].Channels, want) {
			t.Fatalf("channels %s, want %v", n.raw, want)
		}
	}
}

// Off, nothing is queued, and what is turned on later tells nothing of
// before; a workspace closed meanwhile sends nothing.
func TestWorkspaceTaskNoticesOff(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	e.store.NotifyTasks(false)
	route := e.published(noticeTask + `}`)
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, e.assignmentOf(route, "member")+"/review", `{"version":1,"decision":"accept"}`)
	e.store.NotifyTasks(true)
	e.svc.RunOnce(t.Context())
	e.ok("cvMember", fiber.MethodGet, route, "")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d queued while off", n)
	}

	e.published(noticeTask + `}`)
	closed := e.service("off", "")
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusCreated) }))
	defer srv.Close()
	notices, err := workspace.NewTaskNotices(closed, &mail.SkyNotify{BaseURL: srv.URL, Tokens: mail.StaticToken("tok"), HTTP: srv.Client()}, e.prefs)
	if err != nil {
		t.Fatal(err)
	}
	var ref uuid.UUID
	if err := e.pool.QueryRow(t.Context(), `SELECT ref_id FROM mail_outbox WHERE done_at IS NULL LIMIT 1`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	for _, d := range []mailoutbox.Deliverer{notices.Assigned(), notices.Reviewed()} {
		if err := d.DeliverMail(t.Context(), ref, "k"); !errors.Is(err, mailoutbox.ErrNothingToSend) || calls != 0 {
			t.Fatalf("closed workspace: %v, %d calls", err, calls)
		}
	}
	// Keycloak not answering is no "left the Team": the notice waits.
	down := unreadableWorkspace{e.delegation}
	config, err := workspace.ConfigFromEnv(func(name string) string { return map[string]string{workspace.ModeEnv: "on"}[name] })
	if err != nil {
		t.Fatal(err)
	}
	svc, err := workspace.NewService(workspace.Options{Config: config, Store: e.store, Dir: down, Authz: e.az, Seasons: season.NewPostgresStore(e.pool), Now: func() time.Time { return e.now }})
	if err != nil {
		t.Fatal(err)
	}
	if notices, err = workspace.NewTaskNotices(svc, &mail.SkyNotify{BaseURL: srv.URL, Tokens: mail.StaticToken("tok"), HTTP: srv.Client()}, e.prefs); err != nil {
		t.Fatal(err)
	}
	if err := notices.Assigned().DeliverMail(t.Context(), ref, "k"); err == nil || errors.Is(err, mailoutbox.ErrNothingToSend) || calls != 0 {
		t.Fatalf("Keycloak down: %v, %d calls", err, calls)
	}
}

type unreadableWorkspace struct{ *identity.TeamDelegation }

func (unreadableWorkspace) WorkspaceGroup(context.Context, string) (identity.WorkspaceGroup, error) {
	return identity.WorkspaceGroup{}, context.DeadlineExceeded
}

// passKept is pass with what the directory remembers kept.
func (e *noticeEnv) passKept() []sentNotice {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE mail_outbox SET next_attempt_at = now() - interval '1 second' WHERE done_at IS NULL`); err != nil {
		e.t.Fatal(err)
	}
	e.sent = nil
	if _, err := e.worker.Pass(context.Background(), 50); err != nil {
		e.t.Fatal(err)
	}
	return e.sent
}

// A Team moved in Keycloak while the directory still remembers its old path
// is nobody who left: the assignment and the review are told all the same.
func TestWorkspaceTaskNoticeOfATeamThatMoved(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	area, err := e.dir.CreateSubgroup(t.Context(), e.ids["/UYELER"], "ORGANIZASYON", nil)
	if err != nil {
		t.Fatal(err)
	}
	moved := func(parent string) {
		t.Helper()
		e.delegation.ForgetAll()
		if _, err := e.delegation.WorkspaceGroup(t.Context(), e.ids[airlab]); err != nil {
			t.Fatal(err)
		}
		if _, err := e.dir.MoveGroup(t.Context(), e.ids[airlab], parent); err != nil {
			t.Fatal(err)
		}
	}
	route := e.published(noticeTask + `}`)
	moved(area.ID)
	e.told("moved, assigned", e.passKept(), "team.task.assigned", "member", "cvMember", "nlpMember", "dk")

	e.ok("cvMember", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review", `{"version":1,"decision":"accept"}`)
	moved(e.ids["/UYELER/ARGE"])
	e.told("moved, reviewed", e.passKept(), "team.task.reviewed", "cvMember")
	if n := e.waiting(); n != 0 {
		t.Fatalf("%d rows still wait", n)
	}
}

// While a review's notice waits: a returned task archived, or its person
// excused, is told to nobody, an accepted one archived still is, and Keycloak
// not answering keeps the notice.
func TestWorkspaceTaskNoticeOfAReviewWhileItWaits(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	reviewed := func(who, decision string) string {
		t.Helper()
		route := e.published(noticeTask + `,"people":["` + e.people[who].String() + `"]}`)
		e.pass()
		e.ok(who, fiber.MethodPost, route+"/submission", `{}`)
		e.ok("leader", fiber.MethodPost, e.assignmentOf(route, who)+"/review", `{"version":1,"decision":"`+decision+`","comment":"Not"}`)
		if n := e.waiting(); n != 1 {
			t.Fatalf("%d wait after the review, want 1", n)
		}
		return route
	}
	e.ok("leader", fiber.MethodPost, reviewed("member", "return")+"/archive", "")
	e.told("returned, archived", e.pass(), "")

	e.ok("leader", fiber.MethodPost, reviewed("member", "accept")+"/archive", "")
	e.told("accepted, archived", e.pass(), "team.task.reviewed", "member")

	e.ok("leader", fiber.MethodPatch, e.assignmentOf(reviewed("cvMember", "return"), "cvMember"), `{"excused":true}`)
	e.told("returned, excused", e.pass(), "")

	reviewed("cvMember", "accept")
	worker := e.worker
	e.worker = e.workerOver(unreadableMemberships{e.delegation}, "on", "")
	e.told("Keycloak down", e.pass(), "")
	if n := e.waiting(); n != 1 {
		t.Fatalf("%d wait for Keycloak, want 1", n)
	}
	e.worker = worker
	e.told("Keycloak back", e.pass(), "team.task.reviewed", "cvMember")
}

type unreadableMemberships struct{ *identity.TeamDelegation }

func (unreadableMemberships) WorkspaceMemberships(context.Context, uuid.UUID) ([]identity.Group, error) {
	return nil, context.DeadlineExceeded
}

// workerOver is e's worker reading the Teams from dir, in mode.
func (e *noticeEnv) workerOver(dir workspace.Directory, mode, pilot string) *mailoutbox.Worker {
	e.t.Helper()
	config, err := workspace.ConfigFromEnv(func(name string) string {
		return map[string]string{workspace.ModeEnv: mode, workspace.PilotTeamsEnv: pilot}[name]
	})
	if err != nil {
		e.t.Fatal(err)
	}
	svc, err := workspace.NewService(workspace.Options{Config: config, Store: e.store, Dir: dir, Authz: e.az,
		Seasons: season.NewPostgresStore(e.pool), Now: func() time.Time { return e.now }})
	if err != nil {
		e.t.Fatal(err)
	}
	notices, err := workspace.NewTaskNotices(svc, e.sky, e.prefs)
	if err != nil {
		e.t.Fatal(err)
	}
	return mailoutbox.NewWorker(mailoutbox.NewPostgresStore(e.pool), map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindTaskAssigned: notices.Assigned(), mailoutbox.KindTaskReviewed: notices.Reviewed(),
	}, e.t.Logf)
}

// changingTree is a directory whose tree changes while it is read.
type changingTree struct {
	*identity.TeamDelegation
	// lost is a Group whose ancestors disagree with its path.
	lost string
	// before runs before each read of a person's Groups.
	before func()
	forgot *int
}

func (d changingTree) WorkspaceGroup(ctx context.Context, id string) (identity.WorkspaceGroup, error) {
	if id == d.lost {
		return identity.WorkspaceGroup{}, identity.ErrNotFound
	}
	return d.TeamDelegation.WorkspaceGroup(ctx, id)
}

func (d changingTree) WorkspaceMemberships(ctx context.Context, person uuid.UUID) ([]identity.Group, error) {
	if d.before != nil {
		d.before()
	}
	return d.TeamDelegation.WorkspaceMemberships(ctx, person)
}

func (d changingTree) ForgetAll() {
	if d.forgot != nil {
		*d.forgot++
	}
	d.TeamDelegation.ForgetAll()
}

// A tree changing under the read is no answer either: the notice waits, and
// goes once Keycloak agrees with itself.
func TestWorkspaceTaskNoticeWhileTheTreeChanges(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	settled := e.worker
	waits := func(when string, dir changingTree) {
		t.Helper()
		e.worker = e.workerOver(dir, "on", "")
		e.told(when, e.pass(), "")
		if n := e.waiting(); n != 1 {
			t.Fatalf("%s: %d wait, want 1", when, n)
		}
		e.worker = settled
	}
	route := e.published(noticeTask + `,"scope":["` + e.ids[airlab+"/CV"] + `"],"people":["` + e.people["cvMember"].String() + `"]}`)
	waits("the scope's Group, assigned", changingTree{TeamDelegation: e.delegation, lost: e.ids[airlab+"/CV"]})
	waits("the Team, assigned", changingTree{TeamDelegation: e.delegation, lost: e.ids[airlab]})
	e.told("assigned", e.pass(), "team.task.assigned", "cvMember")

	e.ok("cvMember", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, e.assignmentOf(route, "cvMember")+"/review", `{"version":1,"decision":"accept"}`)
	waits("the Team, reviewed", changingTree{TeamDelegation: e.delegation, lost: e.ids[airlab]})
	area, err := e.dir.CreateSubgroup(t.Context(), e.ids["/UYELER"], "ORGANIZASYON", nil)
	if err != nil {
		t.Fatal(err)
	}
	parents := []string{area.ID, e.ids["/UYELER/ARGE"]}
	waits("the Team moved between two reads, twice", changingTree{TeamDelegation: e.delegation, before: func() {
		if len(parents) == 0 {
			t.Error("read a third time")
			return
		}
		if _, err := e.dir.MoveGroup(t.Context(), e.ids[airlab], parents[0]); err != nil {
			t.Error(err)
		}
		parents = parents[1:]
	}})
	e.told("reviewed", e.pass(), "team.task.reviewed", "cvMember")
}

// A workspace the switch keeps closed is settled at once: Keycloak is not
// asked again for it, and nothing the directory keeps is dropped.
func TestWorkspaceTaskNoticeOfAClosedWorkspace(t *testing.T) {
	t.Parallel()
	e := newNoticeEnv(t)
	open := e.worker
	route := e.published(noticeTask + `,"people":["` + e.people["member"].String() + `"]}`)
	closed := func(when, mode, pilot string) {
		t.Helper()
		forgot := 0
		e.worker = e.workerOver(changingTree{TeamDelegation: e.delegation, forgot: &forgot}, mode, pilot)
		e.told(when, e.pass(), "")
		if n := e.waiting(); n != 0 || forgot != 0 {
			t.Fatalf("%s: %d wait, the directory forgot %d times", when, n, forgot)
		}
		e.worker = open
	}
	closed("assigned, not a pilot", "pilot", "GAMELAB")
	e.ok("member", fiber.MethodPost, route+"/submission", `{}`)
	e.ok("leader", fiber.MethodPost, e.assignmentOf(route, "member")+"/review", `{"version":1,"decision":"accept"}`)
	closed("reviewed, off", "off", "")
}
