package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const myRequests = "/v1/users/me/access-requests"

// requestsEnv is a delegationEnv that serves the access requests, WEBLAB and
// MOBILAB publicly listed, at now.
type requestsEnv struct {
	*delegationEnv
	svc        *accessrequest.Service
	delegation *identity.TeamDelegation
	post       *requestPost
	leaders    *leaderReads
	teams      *faultyTeams
	groups     *lostGroups
	logs       bytes.Buffer
	now        time.Time
}

// requestPost keeps the mails sent, by the first part of the address; err is
// what the next one gets instead.
type requestPost struct {
	sent map[string]mail.AccessRequest
	keys []string
	err  error
}

func (*requestPost) AccessRequestConfigured() bool { return true }
func (p *requestPost) AccessRequest(_ context.Context, key, to, _ string, in mail.AccessRequest) error {
	p.keys = append(p.keys, key)
	if err := p.err; err != nil {
		p.err = nil
		return err
	}
	who, _, _ := strings.Cut(to, "@")
	p.sent[who+" "+in.Notice] = in
	return nil
}

// leaderReads is the directory, whose Groups under a Team cannot be read
// while down.
type leaderReads struct {
	identity.Directory
	down bool
}

func (d *leaderReads) Subgroups(ctx context.Context, id string) ([]identity.Group, error) {
	if g, err := d.GetGroup(ctx, id); err != nil || d.down && strings.HasPrefix(g.Path, "/UYELER/ARGE/") {
		return nil, errors.New("down")
	}
	return d.Directory.Subgroups(ctx, id)
}

// lostGroups is the directory, whose Groups of the person lost cannot be read.
type lostGroups struct {
	identity.Directory
	lost uuid.UUID
}

func (d *lostGroups) GroupsForUser(ctx context.Context, id uuid.UUID) ([]identity.Group, error) {
	if id == d.lost {
		return nil, errors.New("down")
	}
	return d.Directory.GroupsForUser(ctx, id)
}

// faultyTeams answers that a Group is gone while lone404, as one failed read
// of Keycloak would, and still knows the Team renamed by its path of before.
type faultyTeams struct {
	*identity.TeamDelegation
	lone404 bool
	renamed string
}

func (f *faultyTeams) RequestTeams(ctx context.Context) (map[string]identity.RequestTeam, error) {
	teams, err := f.TeamDelegation.RequestTeams(ctx)
	if team, ok := teams[f.renamed]; ok {
		teams = maps.Clone(teams)
		team.Group.Path += "-ESKI"
		teams[f.renamed] = team
	}
	return teams, err
}

func (f *faultyTeams) WorkspaceGroupGone(ctx context.Context, id string) (bool, error) {
	if f.lone404 {
		return true, nil
	}
	return f.TeamDelegation.WorkspaceGroupGone(ctx, id)
}

func newRequestsEnv(t *testing.T, delegated bool) *requestsEnv {
	t.Helper()
	e := &requestsEnv{delegationEnv: newDelegationEnv(t, delegationSetup{}), now: time.Now()}
	e.put(identity.Group{Name: "DK", Path: "/UYELER/DK"})
	e.put(identity.Group{Name: "EDITOR", Path: "/ROLLER/EDITOR"})
	listed := map[string]string{"public_listing": "true", "display_name_tr": "Ekip"}
	e.put(identity.Group{Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: listed})
	e.put(identity.Group{Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB", Attributes: listed})
	e.put(identity.Group{Name: "GIZLI", Path: "/UYELER/ARGE/GIZLI"})
	e.person("dk", "/UYELER/DK")
	deps, delegation, policy := e.postgresDeps(delegated)
	e.post, e.leaders = &requestPost{sent: map[string]mail.AccessRequest{}}, &leaderReads{Directory: e.dir}
	e.teams, e.groups = &faultyTeams{TeamDelegation: delegation}, &lostGroups{Directory: e.dir}
	svc, err := accessrequest.NewService(accessrequest.Config{Enabled: true, Store: accessrequest.NewPostgresStore(e.pool),
		Memberships: deps.Identity, Teams: e.teams, Groups: e.groups, Accounts: e.rows,
		Mail: accessrequest.MailConfig{Mailer: e.post, People: teammail.DirectoryPeople{Directory: e.dir, Accounts: e.rows}, Directory: e.leaders,
			LeadersDecide: delegated, LeaderSubgroups: policy.LeaderSubgroups, PrivilegedRoots: policy.PrivilegedRoots,
			PanelURL: "https://panel.test", AccountCenterURL: "https://my.test"},
		Now: func() time.Time { return e.now }, Logf: log.New(&e.logs, "", 0).Printf})
	if err != nil {
		t.Fatal(err)
	}
	deps.AccessRequests = svc
	e.app, e.svc, e.delegation = httpx.New(deps), svc, delegation
	return e
}

// join adds people who are in no Group, with their rows.
func (e *requestsEnv) join(names ...string) {
	e.t.Helper()
	for _, name := range names {
		id := e.person(name, "")
		if _, _, err := user.NewService(e.rows).Ensure(e.t.Context(), id, user.Profile{Email: name + "@example.test", FirstName: name, LastName: "Kişi"}); err != nil {
			e.t.Fatal(err)
		}
	}
}

// put puts g in the directory, under the id its path already has.
func (e *requestsEnv) put(g identity.Group) {
	if e.ids[g.Path] == "" {
		e.ids[g.Path] = uuid.NewString()
	}
	g.ID = e.ids[g.Path]
	e.dir.PutGroup(g)
}

func (e *requestsEnv) ask(who, path, why string) rawResponse {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{"groupId": e.ids[path], "justification": why})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.send(e.token(who), fiber.MethodPost, myRequests, string(body))
}

func (e *requestsEnv) asked(who, path, why string) string {
	e.t.Helper()
	got := e.ask(who, path, why)
	wantStatus(e.t, who+" asks for "+path, got, 201, "")
	var out accessrequest.Mine
	got.decode(e.t, &out)
	return out.ID.String()
}

func (e *requestsEnv) decide(as, id, what string) rawResponse {
	e.t.Helper()
	return e.send(e.token(as), fiber.MethodPost, "/v1/access-requests/"+id+"/"+what, "")
}

// list is what as may see, by the request's id.
func (e *requestsEnv) list(as string) map[string]accessrequest.Item {
	e.t.Helper()
	got := e.send(e.token(as), fiber.MethodGet, "/v1/access-requests?status=pending", "")
	wantStatus(e.t, as+" lists", got, 200, "")
	var items []accessrequest.Item
	got.decode(e.t, &items)
	out := map[string]accessrequest.Item{}
	for _, i := range items {
		out[i.ID.String()] = i
	}
	return out
}

// row checks the request's row: its state, and that a justification is there
// only while it waits.
func (e *requestsEnv) row(id string, want accessrequest.Status, by string) {
	e.t.Helper()
	var status accessrequest.Status
	var kept bool
	var decided *uuid.UUID
	if err := e.pool.QueryRow(e.t.Context(), `SELECT status, justification IS NOT NULL, decided_by FROM access_requests WHERE id = $1`, id).Scan(&status, &kept, &decided); err != nil {
		e.t.Fatal(err)
	}
	if status != want || kept && want != accessrequest.StatusPending || (decided != nil) != (by != "") || by != "" && *decided != e.people[by] {
		e.t.Errorf("row %s, justification kept %t, by %v; want %s by %q", status, kept, decided, want, by)
	}
}

func TestAccessRequestDecisions(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, front = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/FRONT"

	for name, path := range map[string]string{
		"a Leader group": web + "/LIDERLER", "a Privileged root": "/UYELER/YK", "an area": "/UYELER/ARGE", "a permission package": "/ROLLER/EDITOR",
		"a protected Team": web + "/SECURE", "a Team that is not listed": "/UYELER/ARGE/GIZLI", "no Group": "/none",
	} {
		wantStatus(t, name, e.ask("newcomer", path, ""), 400, "access_request_target")
	}
	wantStatus(t, "a long justification", e.ask("newcomer", web, strings.Repeat("ğ", 501)), 400, "access_request_justification")
	wantStatus(t, "a control character", e.ask("newcomer", web, "a\x00b"), 400, "access_request_justification")
	wantStatus(t, "no JSON", e.send(e.token("newcomer"), fiber.MethodPost, myRequests, "{"), 400, "invalid_body")
	wantStatus(t, "a member", e.ask("frontMember", web, ""), 409, "access_request_member")
	wantStatus(t, "a Leader over it", e.ask("webLeader", front, ""), 409, "access_request_member")

	why := strings.Repeat("ğ", 500)
	id := e.asked("newcomer", web, why)
	wantStatus(t, "a second open one", e.ask("newcomer", web, ""), 409, "access_request_open")

	// Who sees it, and whether they may decide.
	for as, decides := range map[string]bool{"webLeader": true, "webCoord": true, "yk": true, "dk": false} {
		item, ok := e.list(as)[id]
		if !ok || item.CanDecide != decides || item.Justification != why || item.TeamName != "WEBLAB · Ekip" ||
			item.Requester != (accessrequest.Requester{Name: "newcomer Kişi", Email: "n***@example.test"}) {
			t.Errorf("%s sees %+v, %t", as, item, ok)
		}
	}
	for _, as := range []string{"mobLeader", "frontLeader", "member", "newcomer"} {
		if got := e.list(as); len(got) != 0 {
			t.Errorf("%s sees %v", as, got)
		}
	}
	wantStatus(t, "another status", e.send(e.token("yk"), fiber.MethodGet, "/v1/access-requests?status=denied", ""), 400, "invalid_query")
	for _, as := range []string{"mobLeader", "frontLeader", "member", "dk", "newcomer"} {
		wantStatus(t, as+" approves", e.decide(as, id, "approve"), 403, "")
		wantStatus(t, as+" denies", e.decide(as, id, "deny"), 403, "")
	}
	e.row(id, accessrequest.StatusPending, "")
	pending := func(as string) any {
		return e.send(e.token(as), fiber.MethodGet, "/v1/users/me/capabilities", "").problem()["pendingAccessRequests"]
	}
	if leader, reader := pending("webLeader"), pending("dk"); leader != 1.0 || reader != 0.0 {
		t.Errorf("pendingAccessRequests: leader %v, reader %v", leader, reader)
	}

	// Two at once: one write, in the approver's name.
	audited, told := len(e.audit.Rows()), len(e.heard.all())
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			if got := e.decide("webLeader", id, "approve"); got.status != 200 {
				t.Errorf("approve: %d %s", got.status, got.body)
			}
		})
	}
	both.Wait()
	rows := e.audit.Rows()[audited:]
	if !e.directlyIn("newcomer", web) || len(rows) != 1 || rows[0].Action != teamaudit.ActionMemberAdd || rows[0].Via != teamaudit.ViaAccessRequest ||
		rows[0].Outcome != teamaudit.OutcomeOK || rows[0].Actor.ID != e.people["webLeader"] || rows[0].Actor.Basis != teamaudit.BasisLeader || rows[0].TargetUserID != e.people["newcomer"] {
		t.Fatalf("audit %+v", rows)
	}
	if changes := e.heard.all()[told:]; len(changes) != 1 || !changes[0].Added || changes[0].UserID != e.people["newcomer"] {
		t.Fatalf("the membership mail is not asked for: %+v", changes)
	}
	e.row(id, accessrequest.StatusApproved, "webLeader")
	wantStatus(t, "deny an approved one", e.decide("yk", id, "deny"), 409, "access_request_closed")
	wantStatus(t, "cancel an approved one", e.send(e.token("newcomer"), fiber.MethodDelete, myRequests+"/"+id, ""), 409, "access_request_closed")
	if n := pending("webLeader"); n != 0.0 {
		t.Errorf("pendingAccessRequests after the decision: %v", n)
	}

	// Already in the Team by then: approved, nothing written.
	id = e.asked("outsider", front, "")
	if err := e.dir.AddMember(t.Context(), e.ids[front], e.people["outsider"]); err != nil {
		t.Fatal(err)
	}
	audited = len(e.audit.Rows())
	e.teams.lone404 = true
	wantStatus(t, "approve a member", e.decide("yk", id, "approve"), 200, "")
	e.teams.lone404 = false
	e.row(id, accessrequest.StatusApproved, "yk")
	if n := len(e.audit.Rows()) - audited; n != 0 {
		t.Errorf("%d writes for a member", n)
	}

	// Joined another way: the request is over the next time somebody reads
	// it, and a denial comes too late.
	for who, read := range map[string]func(id string){
		"exLeader": func(id string) {
			wantStatus(t, "deny one who joined", e.decide("yk", id, "deny"), 409, "access_request_closed")
		},
		"frontMember": func(id string) {
			if _, there := e.list("yk")[id]; there {
				t.Error("one who joined still waits")
			}
		},
		"yk": func(string) {
			if got := e.send(e.token("yk"), fiber.MethodGet, myRequests, ""); !strings.Contains(string(got.body), `"approved"`) {
				t.Errorf("one's own after joining: %s", got.body)
			}
		},
	} {
		id := e.asked(who, "/UYELER/ARGE/MOBILAB", "neden")
		if err := e.dir.AddMember(t.Context(), e.ids["/UYELER/ARGE/MOBILAB"], e.people[who]); err != nil {
			t.Fatal(err)
		}
		read(id)
		e.row(id, accessrequest.StatusApproved, "")
	}

	// Nobody decides their own.
	id = e.asked("yk", web, "")
	wantStatus(t, "one's own", e.decide("yk", id, "approve"), 403, "access_request_own")
	if item := e.list("yk")[id]; item.CanDecide {
		t.Error("one's own may be decided")
	}

	// What stands in a Leader's way for the person's sake: the request waits,
	// and no denied row is written.
	e.join("crowded")
	for i := range identity.DefaultDelegatedGroupLimit {
		g := identity.Group{ID: uuid.NewString(), Name: "R" + uuid.NewString(), Path: "/ROLLER/R" + string(rune('A'+i))}
		e.dir.PutGroup(g)
		if err := e.dir.AddMember(t.Context(), g.ID, e.people["crowded"]); err != nil {
			t.Fatal(err)
		}
	}
	id = e.asked("crowded", web, "")
	audited = len(e.audit.Rows())
	wantStatus(t, "a person in too many Groups", e.decide("webLeader", id, "approve"), 409, "group_limit")
	e.row(id, accessrequest.StatusPending, "")
	if n := len(e.audit.Rows()) - audited; n != 0 {
		t.Errorf("%d rows for a refusal", n)
	}

	for _, private := range []string{"@", "newcomer", "ğ"} {
		if strings.Contains(e.logs.String(), private) {
			t.Errorf("a log line holds %q:\n%s", private, e.logs.String())
		}
	}
	for _, line := range []string{`{result="created"} 7`, `{result="approved"} 5`, `{result="already_open"} 1`, `{result="target_refused"} 7`} {
		if !strings.Contains(e.svc.Prometheus(), "skylab_access_requests_total"+line) {
			t.Errorf("no %s in\n%s", line, e.svc.Prometheus())
		}
	}
}

func TestAccessRequestLimitsAndEndings(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, front, mob = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/FRONT", "/UYELER/ARGE/MOBILAB"
	const back, edge = web + "/BACK", web + "/EDGE"
	e.put(identity.Group{Name: "BACK", Path: back})
	e.put(identity.Group{Name: "EDGE", Path: edge})
	targets := func(who string) map[string]accessrequest.Target {
		t.Helper()
		got := e.send(e.token(who), fiber.MethodGet, "/v1/access-requests/targets", "")
		wantStatus(t, "targets", got, 200, "")
		var list []accessrequest.Target
		got.decode(t, &list)
		out := map[string]accessrequest.Target{}
		for _, target := range list {
			out[target.Path] = target
		}
		return out
	}
	status := func(who, id string) accessrequest.Mine {
		t.Helper()
		got := e.send(e.token(who), fiber.MethodGet, myRequests, "")
		wantStatus(t, "my requests", got, 200, "")
		var list []accessrequest.Mine
		got.decode(t, &list)
		i := slices.IndexFunc(list, func(m accessrequest.Mine) bool { return m.ID.String() == id })
		if i < 0 {
			t.Fatalf("not in %s", got.body)
		}
		return list[i]
	}

	id := e.asked("newcomer", web, "neden")
	mine := status("newcomer", id)
	if day := e.now.In(mine.ExpiresAt.Location()).AddDate(0, 0, 14); mine.Justification != "neden" || mine.Status != accessrequest.StatusPending ||
		mine.ExpiresAt.Format(time.DateTime) != day.Format(time.DateOnly)+" 23:59:59" {
		t.Fatalf("my request %+v", mine)
	}
	got := targets("newcomer")
	if want := []string{mob, web, back, edge, front}; !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
		t.Fatalf("targets %v", got)
	}
	if got[web].State != accessrequest.TargetPending || got[mob].State != accessrequest.TargetRequestable || targets("webLeader")[front].State != accessrequest.TargetMember {
		t.Errorf("states %+v", got)
	}

	// Taking it back is the person's alone, and gives its place back.
	one := myRequests + "/" + id
	wantStatus(t, "another cancels", e.send(e.token("yk"), fiber.MethodDelete, one, ""), 404, "")
	for range 2 {
		wantStatus(t, "cancel", e.send(e.token("newcomer"), fiber.MethodDelete, one, ""), 204, "")
	}
	e.row(id, accessrequest.StatusCancelled, "")
	wantStatus(t, "approve a cancelled one", e.decide("yk", id, "approve"), 409, "access_request_closed")

	// Three wait at once, five a day.
	denied := e.asked("newcomer", web, "neden")
	e.asked("newcomer", front, "")
	e.asked("newcomer", mob, "")
	wantStatus(t, "a fourth open one", e.ask("newcomer", back, ""), 429, "access_request_limit")
	wantStatus(t, "deny", e.decide("webLeader", denied, "deny"), 200, "")
	wantStatus(t, "deny again", e.decide("webLeader", denied, "deny"), 200, "")
	e.row(denied, accessrequest.StatusDenied, "webLeader")
	e.asked("newcomer", back, "")
	wantStatus(t, "a denied Team", e.ask("newcomer", web, ""), 429, "access_request_cooldown")
	if target := targets("newcomer")[web]; target.State != accessrequest.TargetRequestable || target.RequestableFrom == nil || target.RequestableFrom.Sub(e.now).Round(time.Hour) != 30*24*time.Hour {
		t.Errorf("a denied target %+v", target)
	}
	wantStatus(t, "cancel", e.send(e.token("newcomer"), fiber.MethodDelete, myRequests+"/"+e.idOf("newcomer", mob), ""), 204, "")
	wantStatus(t, "a sixth in a day", e.ask("newcomer", edge, ""), 429, "access_request_rate")

	// Past its last day a request is over before the job has run, and the
	// job empties it.
	late := e.idOf("newcomer", front)
	if _, err := e.pool.Exec(t.Context(), `UPDATE access_requests SET justification = 'neden' WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(15 * 24 * time.Hour)
	if got := status("newcomer", late); got.Status != accessrequest.StatusExpired || got.Justification != "" {
		t.Errorf("past its day: %+v", got)
	}
	wantStatus(t, "approve an expired one", e.decide("yk", late, "approve"), 409, "access_request_closed")
	if len(e.list("yk")) != 0 {
		t.Error("an expired one waits")
	}
	again := e.asked("newcomer", front, "")
	e.row(late, accessrequest.StatusExpired, "")
	wantStatus(t, "a denied Team after 15 days", e.ask("newcomer", web, ""), 429, "access_request_cooldown")
	id = e.asked("outsider", mob, "neden")
	e.now = e.now.Add(16 * 24 * time.Hour)
	e.svc.Sweep(t.Context())
	e.row(again, accessrequest.StatusExpired, "")
	e.row(id, accessrequest.StatusExpired, "")

	// A denied Team takes it again after 30 days; a Team protected meanwhile,
	// or gone, ends what waits for it.
	id = e.asked("newcomer", web, "neden")
	gone := e.asked("newcomer", edge, "neden")
	if err := e.dir.SetGroupClientRoles(t.Context(), e.ids[web], []identity.ClientRole{{ClientID: "core", Role: authz.RoleEventManage}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "approve for a protected Team", e.decide("webLeader", id, "approve"), 410, "access_request_void")
	e.row(id, accessrequest.StatusVoid, "")
	if err := e.dir.DeleteGroup(t.Context(), e.ids[edge]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	if got := status("newcomer", gone); got.Status != accessrequest.StatusVoid || got.TeamName != "EDGE" || got.Justification != "" {
		t.Errorf("a deleted Team: %+v", got)
	}
	e.row(gone, accessrequest.StatusVoid, "")
	if got := targets("newcomer"); len(got) != 1 {
		t.Errorf("targets under a protected Team: %v", got)
	}
}

// idOf is the request of who that waits for the Group at path.
func (e *requestsEnv) idOf(who, path string) string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(e.t.Context(), `SELECT id::text FROM access_requests WHERE requester_id = $1 AND group_id = $2 AND status = 'pending'`, e.people[who], e.ids[path]).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// With team delegation off only a Privileged writer decides; with the switch
// off there is no route and no capabilities field.
func TestAccessRequestsWithoutDelegationAndOff(t *testing.T) {
	off := newDelegationEnv(t, delegationSetup{on: true})
	for _, r := range []struct{ method, path string }{
		{fiber.MethodGet, "/v1/access-requests/targets"}, {fiber.MethodPost, myRequests}, {fiber.MethodGet, myRequests}, {fiber.MethodDelete, myRequests + "/" + uuid.NewString()},
		{fiber.MethodGet, "/v1/access-requests"}, {fiber.MethodPost, "/v1/access-requests/" + uuid.NewString() + "/approve"}, {fiber.MethodPost, "/v1/access-requests/" + uuid.NewString() + "/deny"},
	} {
		if got := off.send(off.token("yk"), r.method, r.path, `{}`); got.status != 404 {
			t.Errorf("off: %s %s answers %d", r.method, r.path, got.status)
		}
	}
	if _, there := off.send(off.token("yk"), fiber.MethodGet, "/v1/users/me/capabilities", "").problem()["pendingAccessRequests"]; there {
		t.Error("off: capabilities answer pendingAccessRequests")
	}

	e := newRequestsEnv(t, false)
	id := e.asked("newcomer", "/UYELER/ARGE/WEBLAB", "")
	e.wantMails("without delegation", e.mails(0), "yk new")
	if len(e.list("webLeader")) != 0 {
		t.Error("a Leader sees requests without delegation")
	}
	wantStatus(t, "a Leader without delegation", e.decide("webLeader", id, "approve"), 403, "")
	wantStatus(t, "no such request", e.decide("yk", uuid.NewString(), "approve"), 404, "")
	wantStatus(t, "a bad id", e.decide("yk", "x", "approve"), 400, "invalid_id")
	wantStatus(t, "Privileged", e.decide("yk", id, "approve"), 200, "")
}

// mails runs the worker after wait and answers what it sent, "who notice" by
// "who notice".
func (e *requestsEnv) mails(wait time.Duration) map[string]mail.AccessRequest {
	e.t.Helper()
	e.now = e.now.Add(wait)
	e.post.sent = map[string]mail.AccessRequest{}
	if err := e.svc.Pass(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	return e.post.sent
}

func (e *requestsEnv) wantMails(what string, got map[string]mail.AccessRequest, want ...string) {
	e.t.Helper()
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
		e.t.Errorf("%s: mails %v, want %v", what, keys, want)
	}
}

// Who learns of a request, and when.
func TestAccessRequestMails(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, mob = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/MOBILAB"
	e.put(identity.Group{Name: "BACK", Path: web + "/BACK"})
	e.put(identity.Group{Name: "BOSLAB", Path: "/UYELER/ARGE/BOSLAB", Attributes: map[string]string{"public_listing": "true"}})
	// Here every approver was last written to long ago; TestAccessRequestDigest
	// has the 24 hours.
	mails := func(wait time.Duration) map[string]mail.AccessRequest {
		t.Helper()
		if _, err := e.pool.Exec(t.Context(), `DELETE FROM access_request_approvers`); err != nil {
			t.Fatal(err)
		}
		return e.mails(wait)
	}

	// The Team's own Leaders, at once and only once. The justification is
	// not in the mail.
	asked := e.now
	id := e.asked("newcomer", web, "neden")
	day := asked.In(time.FixedZone("Istanbul", 3*60*60)).AddDate(0, 0, 14).Format("02.01.2006")
	got := mails(0)
	e.wantMails("a Team's own Leaders", got, "webleader new", "webcoord new")
	if want := (mail.AccessRequest{Notice: "new", RequesterName: "newcomer Kişi", TeamName: "WEBLAB · Ekip", RequestsURL: "https://panel.test/my-teams/requests", ExpiresAt: day, Waiting: 1}); got["webleader new"] != want {
		t.Errorf("new: %+v, want %+v", got["webleader new"], want)
	}
	e.wantMails("again", mails(time.Hour))

	// Nobody leads the Sub-team: the Leaders above it. Nobody leads the
	// Team, or its Leader's account is closed: the board.
	e.asked("newcomer", web+"/BACK", "")
	e.wantMails("the Leaders above", mails(0), "webleader new", "webcoord new")
	e.asked("outsider", "/UYELER/ARGE/BOSLAB", "")
	e.wantMails("the board", mails(0), "yk new")
	if err := e.dir.DisableUser(t.Context(), e.people["mobLeader"]); err != nil {
		t.Fatal(err)
	}
	e.asked("outsider", mob, "")
	e.wantMails("a closed Leader", mails(0), "yk new")

	// The Leaders cannot be read: tried again, then the board.
	e.leaders.down = true
	late := e.asked("exLeader", web, "")
	for range 3 {
		e.wantMails("unread Leaders", mails(time.Hour))
	}
	e.wantMails("unread Leaders for the fourth time", mails(time.Hour), "yk new")
	e.leaders.down = false

	// A failed send is tried again under the same key; a refused one is not.
	e.asked("exLeader", mob, "")
	e.post.err, e.post.keys = &mail.SendError{Status: 503}, nil
	e.wantMails("a failed one", mails(0))
	e.wantMails("tried again", mails(time.Hour), "yk new")
	if len(e.post.keys) != 2 || e.post.keys[0] != e.post.keys[1] {
		t.Errorf("keys %v", e.post.keys)
	}
	cancelled := e.asked("frontMember", mob, "")
	e.post.err = &mail.SendError{Status: 422}
	e.wantMails("a refused one", mails(0))
	e.wantMails("a refused one again", mails(time.Hour))

	// Over before its mail went: none.
	wantStatus(t, "cancel", e.send(e.token("frontMember"), fiber.MethodDelete, myRequests+"/"+cancelled, ""), 204, "")
	cancelled = e.asked("frontMember", mob, "")
	wantStatus(t, "cancel", e.send(e.token("frontMember"), fiber.MethodDelete, myRequests+"/"+cancelled, ""), 204, "")
	e.wantMails("a cancelled one", mails(0))

	// Joined another way before the mail went: none, and none about a denial.
	joined := e.asked("member", mob, "")
	refused := e.asked("webCoord", mob, "")
	wantStatus(t, "deny", e.decide("yk", refused, "deny"), 200, "")
	for _, who := range []string{"member", "webCoord"} {
		if err := e.dir.AddMember(t.Context(), e.ids[mob], e.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	e.wantMails("those who joined", mails(0))
	e.row(joined, accessrequest.StatusApproved, "")

	// The person learns of a denial, not who denied it.
	wantStatus(t, "deny", e.decide("webLeader", late, "deny"), 200, "")
	got = mails(0)
	e.wantMails("a denial", got, "exleader denied")
	if want := (mail.AccessRequest{Notice: "denied", TeamName: "WEBLAB · Ekip", RequestsURL: "https://my.test/permissions"}); got["exleader denied"] != want {
		t.Errorf("denied: %+v", got["exleader denied"])
	}

	// On the seventh day one reminder for what still waits; past the last
	// day the person learns of it.
	if _, err := e.pool.Exec(t.Context(), `DELETE FROM access_requests WHERE id <> $1`, id); err != nil {
		t.Fatal(err)
	}
	e.now = asked.Add(accessrequest.ReminderAfter - time.Minute)
	e.svc.Sweep(t.Context())
	e.wantMails("before the seventh day", mails(0))
	e.now = asked.Add(accessrequest.ReminderAfter)
	for range 2 {
		e.svc.Sweep(t.Context())
	}
	got = mails(0)
	e.wantMails("the seventh day", got, "webleader reminder", "webcoord reminder")
	if got["webcoord reminder"].ExpiresAt != day {
		t.Errorf("reminder: %+v", got["webcoord reminder"])
	}
	e.now = e.now.Add(24 * time.Hour)
	e.svc.Sweep(t.Context())
	e.wantMails("the eighth day", mails(0))
	e.now = asked.Add(15 * 24 * time.Hour)
	e.svc.Sweep(t.Context())
	e.row(id, accessrequest.StatusExpired, "")
	e.wantMails("the last day", mails(0), "newcomer expired")

	// Given up on after 72 hours.
	e.asked("newcomer", web, "")
	e.now = e.now.Add(73 * time.Hour)
	e.svc.Sweep(t.Context())
	e.wantMails("an old one", mails(0))
	var queued int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM access_request_mails`).Scan(&queued); err != nil || queued != 0 {
		t.Errorf("%d mails left: %v", queued, err)
	}

	metrics := e.svc.Prometheus()
	for _, line := range []string{
		`mails_total{result="rejected"} 1`, `mails_total{result="failed"} 4`, `mails_total{result="expired"} 1`, `mails_total{result="skipped_closed"} 4`,
		`approvers_total{to="leaders"} 2`, `approvers_total{to="leaders_above"} 1`, `approvers_total{to="board"} 4`, `approvers_total{to="board_leaders_unread"} 1`, `approvers_total{to="none"} 0`,
	} {
		if !strings.Contains(metrics, "skylab_access_request_"+line+"\n") {
			t.Errorf("no %s in\n%s", line, metrics)
		}
	}
	for _, private := range []string{"@", "newcomer", "ğ", "neden"} {
		if strings.Contains(e.logs.String(), private) {
			t.Errorf("a log line holds %q:\n%s", private, e.logs.String())
		}
	}
}

// An approver has one mail in 24 hours, about all that still waits then.
func TestAccessRequestDigest(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, mob, empty, guarded = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/MOBILAB", "/UYELER/ARGE/BOSLAB", "/UYELER/ARGE/KORULAB"
	e.put(identity.Group{Name: "BOSLAB", Path: empty, Attributes: map[string]string{"public_listing": "true"}})
	e.put(identity.Group{Name: "KORULAB", Path: guarded, Attributes: map[string]string{"public_listing": "true"}})
	e.join("joiner")
	cancel := func(who, id string) {
		t.Helper()
		wantStatus(t, "cancel", e.send(e.token(who), fiber.MethodDelete, myRequests+"/"+id, ""), 204, "")
	}
	count := func(what string, got map[string]mail.AccessRequest, key string, waiting int, requester string) {
		t.Helper()
		if got[key].Waiting != waiting || got[key].RequesterName != requester+" Kişi" {
			t.Errorf("%s: %s %+v, want %d and %s", what, key, got[key], waiting, requester)
		}
	}

	// The first at once. The next ones wait, however often they are taken
	// back and sent again, and go together a day after it.
	first := e.asked("newcomer", web, "")
	e.wantMails("the first", e.mails(0), "webleader new", "webcoord new")
	cancel("newcomer", first)
	cancel("newcomer", e.asked("newcomer", web, ""))
	e.asked("newcomer", web, "")
	e.wantMails("the same person again", e.mails(time.Hour))
	e.asked("outsider", web, "")
	e.asked("exLeader", web, "")
	closed := e.asked("joiner", web, "")
	e.wantMails("others", e.mails(time.Hour))
	if err := e.dir.AddMember(t.Context(), e.ids[web], e.people["joiner"]); err != nil {
		t.Fatal(err)
	}
	e.wantMails("within the day", e.mails(21*time.Hour))
	got := e.mails(time.Hour)
	e.wantMails("a day after the first", got, "webleader new", "webcoord new")
	count("a day after the first", got, "webleader new", 3, "newcomer")
	e.row(closed, accessrequest.StatusApproved, "")
	e.wantMails("again", e.mails(time.Hour))

	// Nothing waits any more when the day is over: no mail, and the next
	// request has one at once.
	late := e.asked("dk", web, "")
	e.wantMails("a late one", e.mails(0))
	cancel("dk", late)
	e.wantMails("nothing waits", e.mails(24*time.Hour))
	e.asked("dk", web, "")
	got = e.mails(0)
	e.wantMails("the next one", got, "webleader new", "webcoord new")
	count("the next one", got, "webcoord new", 4, "newcomer")

	// The board is written to the same way, about the Team nobody leads. A
	// failed mail is tried again under its key, and tells of what came since
	// too: that has no mail of its own any more.
	e.asked("newcomer", empty, "")
	e.now = e.now.Add(time.Minute)
	e.asked("outsider", empty, "")
	e.post.err, e.post.keys = &mail.SendError{Status: 503}, nil
	e.wantMails("a failed one", e.mails(0))
	e.asked("exLeader", empty, "")
	got = e.mails(time.Hour)
	e.wantMails("tried again", got, "yk new")
	count("tried again", got, "yk new", 3, "newcomer")
	if len(e.post.keys) != 2 || e.post.keys[0] != e.post.keys[1] {
		t.Errorf("keys %v", e.post.keys)
	}
	e.wantMails("within the board's day", e.mails(22*time.Hour))
	e.wantMails("the board's next day", e.mails(2*time.Hour))

	// One reminder for all that waits.
	e.now = e.now.Add(accessrequest.ReminderAfter)
	e.svc.Sweep(t.Context())
	got = e.mails(0)
	e.wantMails("the reminders", got, "webleader reminder", "webcoord reminder", "yk reminder")
	count("the reminders", got, "webleader reminder", 4, "newcomer")
	count("the reminders", got, "yk reminder", 3, "newcomer")
	var turns int
	e.now = e.now.Add(24 * time.Hour)
	e.svc.Sweep(t.Context())
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM access_request_approvers`).Scan(&turns); err != nil || turns != 0 {
		t.Errorf("%d turns kept past their day: %v", turns, err)
	}

	// Those whose day has passed are told to ask again, unless the Team
	// takes no request any more.
	if err := e.dir.DeleteGroup(t.Context(), e.ids[empty]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	e.asked("newcomer", mob, "")
	e.asked("outsider", guarded, "")
	e.now = e.now.Add(15 * 24 * time.Hour)
	e.svc.Sweep(t.Context())
	if err := e.dir.SetGroupClientRoles(t.Context(), e.ids[guarded], []identity.ClientRole{{ClientID: "core", Role: authz.RoleEventManage}}); err != nil {
		t.Fatal(err)
	}
	e.put(identity.Group{Name: "WEBLAB", Path: web, Attributes: map[string]string{"public_listing": "false"}})
	e.delegation.ForgetAll()
	e.wantMails("expired", e.mails(0), "newcomer expired")
}

// What happens to an approver's mail between the request and the send.
func TestAccessRequestMailWaits(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, leaders, empty = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/LIDERLER", "/UYELER/ARGE/BOSLAB"
	e.put(identity.Group{Name: "BOSLAB", Path: empty, Attributes: map[string]string{"public_listing": "true"}})
	e.join("second", "third", "fourth", "fifth", "sixth", "seventh")

	// One who leads no more has no mail, and whoever leads now has it; one
	// who had their own is not written to twice.
	e.asked("newcomer", web, "")
	e.wantMails("the first", e.mails(0), "webleader new", "webcoord new")
	e.asked("second", web, "")
	e.wantMails("the second", e.mails(time.Hour))
	if err := e.dir.RemoveMember(t.Context(), e.ids[leaders], e.people["webLeader"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.AddMember(t.Context(), e.ids[leaders], e.people["exLeader"]); err != nil {
		t.Fatal(err)
	}
	got := e.mails(23 * time.Hour)
	e.wantMails("a change of Leader", got, "exleader new", "webcoord new")
	if got["exleader new"].Waiting != 2 || got["webcoord new"].Waiting != 2 {
		t.Errorf("a change of Leader: %+v", got)
	}
	e.wantMails("a day after it", e.mails(25*time.Hour))
	if !strings.Contains(e.svc.Prometheus(), `mails_total{result="moved"} 1`) {
		t.Error("the moved mail is not counted")
	}

	// A worker that stopped while it sent: its mail goes under its own key,
	// and what came since brings no second one.
	e.asked("newcomer", empty, "")
	e.wantMails("the board", e.mails(0), "yk new")
	e.asked("third", empty, "")
	e.wantMails("the third", e.mails(time.Hour))
	e.now = e.now.Add(23 * time.Hour)
	stopped, err := accessrequest.NewPostgresStore(e.pool).ClaimMail(t.Context(), e.now, 2*time.Minute)
	if err != nil || stopped == nil || len(stopped.Rows) != 1 {
		t.Fatalf("claimed %+v: %v", stopped, err)
	}
	e.asked("fourth", empty, "")
	e.post.keys = nil
	e.wantMails("while it is held", e.mails(time.Minute))
	// One whose Groups cannot be read is left out of the count and holds
	// nothing up.
	e.groups.lost = e.people["newcomer"]
	got = e.mails(2 * time.Minute)
	e.wantMails("after the stop", got, "yk new")
	if got["yk new"].Waiting != 2 || got["yk new"].RequesterName != "third Kişi" {
		t.Errorf("after the stop: %+v", got["yk new"])
	}
	e.groups.lost = uuid.Nil
	if key := "core:access-request:" + stopped.Rows[0].ID.String() + ":v1"; !slices.Equal(e.post.keys, []string{key}) {
		t.Errorf("after the stop: keys %v, want %s", e.post.keys, key)
	}
	e.wantMails("the day after the stop", e.mails(25*time.Hour))

	// The 72 hours start when the mail could go.
	e.asked("fifth", web, "")
	e.wantMails("the fifth", e.mails(0), "exleader new", "webcoord new")
	e.asked("sixth", web, "")
	e.wantMails("the sixth", e.mails(time.Hour))
	e.now = e.now.Add(90 * time.Hour)
	e.svc.Sweep(t.Context())
	e.wantMails("after a long stop", e.mails(0), "exleader new", "webcoord new")

	// Both stop leading, and one leads again before the approvers are read:
	// they had no mail, so they have it now.
	e.asked("seventh", web, "")
	e.wantMails("the seventh", e.mails(time.Hour))
	const coordinators = web + "/KOORDINATORLER"
	for path, who := range map[string]string{leaders: "exLeader", coordinators: "webCoord"} {
		if err := e.dir.RemoveMember(t.Context(), e.ids[path], e.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	e.leaders.down = true
	e.wantMails("nobody leads", e.mails(24*time.Hour))
	e.leaders.down = false
	if err := e.dir.AddMember(t.Context(), e.ids[leaders], e.people["exLeader"]); err != nil {
		t.Fatal(err)
	}
	e.wantMails("one leads again", e.mails(time.Hour), "exleader new")
}

// A row that finds no one to go to does not go round and round.
func TestAccessRequestMailRounds(t *testing.T) {
	e := newRequestsEnv(t, true)
	const web, board, empty = "/UYELER/ARGE/WEBLAB", "/UYELER/YK", "/UYELER/ARGE/BOSLAB"
	e.put(identity.Group{Name: "BOSLAB", Path: empty, Attributes: map[string]string{"public_listing": "true"}})
	e.put(identity.Group{Name: "LIDERLER", Path: empty + "/LIDERLER"})
	e.join("closed", "closing", "late")
	for _, who := range []string{"closed", "closing"} {
		if err := e.dir.AddMember(t.Context(), e.ids[board], e.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	disable := func(who string) {
		t.Helper()
		if err := e.dir.DisableUser(t.Context(), e.people[who]); err != nil {
			t.Fatal(err)
		}
	}
	// counted checks counters, each a number of steps the worker took.
	counted := func(what string, lines ...string) {
		t.Helper()
		metrics := e.svc.Prometheus()
		for _, line := range lines {
			if !strings.Contains(metrics, "skylab_access_request_"+line+"\n") {
				t.Errorf("%s: no %s in\n%s", what, line, metrics)
			}
		}
	}

	// A closed account of the board is never written to; one closed while its
	// mail waited moves on once, and the others are not told twice.
	disable("closed")
	e.asked("newcomer", empty, "")
	e.wantMails("the board", e.mails(0), "yk new", "closing new")
	e.asked("outsider", empty, "")
	e.wantMails("the second", e.mails(time.Hour))
	disable("closing")
	e.wantMails("one closed since", e.mails(23*time.Hour), "yk new")
	counted("one closed since", `mails_total{result="skipped_inactive"} 1`, `mails_total{result="moved"} 0`, `approvers_total{to="board"} 3`)
	disable("yk")
	e.asked("exLeader", empty, "")
	e.wantMails("a board nobody reads", e.mails(25*time.Hour))
	counted("a board nobody reads", `mails_total{result="skipped_inactive"} 1`, `approvers_total{to="board"} 3`, `approvers_total{to="none"} 1`)
	var left int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM access_request_mails`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d mails left: %v", left, err)
	}

	// rows are the mails of the one request that waits; none could go only
	// after now, or its 72 hours would start again.
	rows := func(what string, want int) {
		t.Helper()
		var n, ahead int
		if err := e.pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE occurred_at > $1) FROM access_request_mails`, e.now).Scan(&n, &ahead); err != nil {
			t.Fatal(err)
		}
		if n != want || ahead != 0 {
			t.Errorf("%s: %d mails, %d ahead of now, want %d and 0", what, n, ahead, want)
		}
	}

	// A Team renamed in Keycloak: until core reads the Teams again its two
	// Leaders are found and may not decide. Each moves its row twice at most in
	// a pass, the rows do not grow in number, and the 72 hours end them.
	e.asked("newcomer", web, "")
	e.wantMails("the Leaders", e.mails(0), "webleader new", "webcoord new")
	asked := e.now
	e.asked("outsider", web, "")
	e.wantMails("the next", e.mails(0))
	e.teams.renamed = e.ids[web]
	moves := func() int {
		t.Helper()
		_, after, _ := strings.Cut(e.svc.Prometheus(), `skylab_access_request_mails_total{result="moved"} `)
		line, _, _ := strings.Cut(after, "\n")
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// webCoord's turn comes an hour after webLeader's.
	if _, err := e.pool.Exec(t.Context(), `UPDATE access_request_approvers SET quiet_until = quiet_until + interval '1 hour' WHERE recipient_id = $1`, e.people["webCoord"]); err != nil {
		t.Fatal(err)
	}
	before := moves()
	for i, want := range []int{2, 2, 1, 1} {
		what := fmt.Sprintf("renamed, pass %d", i+1)
		if e.now = e.now.Add(time.Hour); i == 0 {
			e.now = asked.Add(24 * time.Hour)
		}
		if i == 1 {
			// Another worker looks for the approvers in webLeader's place, and
			// stops: webCoord's row does not join that search, but is one with
			// it in the pass after.
			held, err := accessrequest.NewPostgresStore(e.pool).ClaimMail(t.Context(), e.now, time.Minute)
			if err != nil || held == nil || held.RecipientID != nil {
				t.Fatalf("%s: held %+v, %v", what, held, err)
			}
		}
		e.wantMails(what, e.mails(0))
		rows(what, want)
		after := moves()
		if after == before || after > before+4 {
			t.Errorf("%s: %d moves, want 1 to 4", what, after-before)
		}
		before = after
	}
	e.now = asked.Add((25 + 73) * time.Hour)
	e.svc.Sweep(t.Context())
	e.wantMails("given up", e.mails(0))
	counted("given up", `mails_total{result="expired"} 1`)
	rows("given up", 0)

	// A Leader's mail tells of the Team they still lead, and what it does not
	// tell of moves: back to them here, for after their 24 hours.
	e.teams.renamed = ""
	if err := e.dir.AddMember(t.Context(), e.ids[empty+"/LIDERLER"], e.people["webCoord"]); err != nil {
		t.Fatal(err)
	}
	if err := e.dir.RemoveMember(t.Context(), e.ids[web+"/LIDERLER"], e.people["webLeader"]); err != nil {
		t.Fatal(err)
	}
	e.asked("late", web, "")
	e.asked("late", empty, "")
	e.teams.renamed = e.ids[web]
	e.wantMails("one of two", e.mails(0), "webcoord new")
	rows("one of two", 1)
}
