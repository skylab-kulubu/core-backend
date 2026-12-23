package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/core-backend/internal/ytu"
)

// invitationPost takes every invitation mail.
type invitationPost struct{ to, declineURLs []string }

func (*invitationPost) TeamInvitationConfigured() bool { return true }
func (p *invitationPost) TeamInvitation(_ context.Context, _, to string, in mail.TeamInvitation) error {
	p.to, p.declineURLs = append(p.to, to), append(p.declineURLs, in.DeclineURL)
	return nil
}

// postgresDeps are e's dependencies over its own directory and decisions,
// with e's people in a PostgreSQL users table and in e.accounts.
func (e *delegationEnv) postgresDeps(delegated bool) (httpx.Deps, *identity.TeamDelegation, authz.Policy) {
	e.t.Helper()
	pool := testpostgres.Start(e.t)
	if err := migrate.Apply(e.t.Context(), pool); err != nil {
		e.t.Fatal(err)
	}
	e.pool, e.rows, e.accounts = pool, user.NewPostgresStore(pool), identity.NewMemoryAccounts()
	for name, id := range e.people {
		if _, _, err := user.NewService(e.rows).Ensure(e.t.Context(), id, user.Profile{Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "Kişi"}); err != nil {
			e.t.Fatal(err)
		}
		e.accounts.PutAccount(identity.AccountUser{ID: id, Email: strings.ToLower(name) + "@example.test", EmailVerified: true, Enabled: true})
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = delegated
	az := authz.NewAuthorizer(policy)
	delegation := identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})
	options := identity.Options{TeamCodes: e.codes, TeamAudit: e.audit, Membership: e.heard, Delegation: delegation}
	deps := memoryDepsDecidedBy(e.dir, options, az)
	deps.Identity = identity.NewServiceWithOptions(identity.AuditedDirectory(e.dir, e.audit, nil), e.users, az, options)
	deps.ParseToken = e.keys.Parse()
	return deps, delegation, policy
}

// withInvitations serves e with the team invitations on; the lines they log
// go to the buffer.
func (e *delegationEnv) withInvitations(delegated bool, now func() time.Time) (*teaminvite.Service, *invitationPost, *bytes.Buffer) {
	e.t.Helper()
	deps, _, policy := e.postgresDeps(delegated)
	var logs bytes.Buffer
	post := &invitationPost{}
	svc, err := teaminvite.NewService(teaminvite.Config{
		Settings: teaminvite.Settings{Enabled: true, TTL: teaminvite.DefaultTTL, AccountCenterURL: "https://my.test", NoticeURL: "https://site.test/k.pdf"},
		Rules:    teaminvite.Rules{PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups},
		Store:    teaminvite.NewPostgresStore(e.pool), Memberships: deps.Identity, Groups: e.dir,
		People: teammail.DirectoryPeople{Directory: e.dir, Accounts: e.rows}, Accounts: e.rows, Directory: e.accounts, YTUProvider: "OBS", Mail: post, Now: now, Logf: log.New(&logs, "", 0).Printf,
		DeclineKey: teaminvite.DeriveDeclineKey([]byte("a test secret")),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	deps.TeamInvitations = svc
	e.app = httpx.New(deps)
	return svc, post, &logs
}

func (e *delegationEnv) invite(as, path, address string) rawResponse {
	e.t.Helper()
	body, err := json.Marshal(map[string]string{"email": address})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.send(e.token(as), fiber.MethodPost, e.group(path)+"/invitations", string(body))
}

func (r rawResponse) decode(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal(r.body, into); err != nil {
		t.Fatalf("%s: %v", r.body, err)
	}
}

func TestTeamInvitationRoutes(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true})
	for _, g := range []identity.Group{{Name: "DK", Path: "/UYELER/DK"}, {Name: "EDITOR", Path: "/ROLLER/EDITOR"}} {
		g.ID = uuid.NewString()
		e.ids[g.Path] = g.ID
		e.dir.PutGroup(g)
	}
	e.person("dk", "/UYELER/DK")
	now := time.Now()
	svc, post, logs := e.withInvitations(true, func() time.Time { return now })

	const web = "/UYELER/ARGE/WEBLAB"
	for _, tc := range []struct {
		name, as, path string
		status         int
		code           string
	}{
		{"Privileged to a Leader group", "yk", web + "/LIDERLER", 400, "invitation_target"},
		{"Privileged to a Privileged root", "yk", "/UYELER/YK", 400, "invitation_target"},
		{"Privileged to an area", "yk", "/UYELER/ARGE", 400, "invitation_target"},
		{"Privileged to a permission package", "yk", "/ROLLER/EDITOR", 400, "invitation_target"},
		{"a Leader to a Sub-team's Leader group", "webLeader", web + "/FRONT/LIDERLER", 400, "invitation_target"},
		{"Privileged to a protected Team", "yk", web + "/SECURE", 400, "invitation_target"},
		{"a Leader to a protected Team", "webLeader", web + "/SECURE", 403, "protected_group"},
		{"a Leader to another Team", "mobLeader", web, 403, ""},
		{"a Privileged reader", "dk", web, 403, ""},
		{"a member", "member", web, 403, ""},
	} {
		got := e.invite(tc.as, tc.path, "ada@example.org")
		if got.status != tc.status {
			t.Errorf("%s: %d %s, want %d", tc.name, got.status, got.body, tc.status)
		} else if code, _ := got.problem()["code"].(string); tc.code != "" && code != tc.code {
			t.Errorf("%s: code %q, want %q", tc.name, code, tc.code)
		}
	}
	wantStatus(t, "a bad address", e.invite("yk", web, "ada"), 400, "invitation_email")
	wantStatus(t, "no JSON", e.send(e.token("yk"), fiber.MethodPost, e.group(web)+"/invitations", "{"), 400, "invalid_body")
	wantStatus(t, "no token", e.send("", fiber.MethodPost, e.group(web)+"/invitations", `{"email":"ada@example.org"}`), 401, "")

	byLeader := e.invite("webLeader", web, "ada@example.org")
	wantStatus(t, "a Leader to their Team", byLeader, 202, "")
	wantStatus(t, "Privileged to a Sub-team", e.invite("yk", web+"/FRONT", "ada@example.org"), 202, "")

	// An address with an account answers exactly as one without: the same
	// members, the same status and last day.
	var stranger, known map[string]any
	byLeader.decode(t, &stranger)
	e.invite("yk", web, "outsider@example.test").decode(t, &known)
	if stranger["id"] == known["id"] {
		t.Fatal("two addresses, one invitation")
	}
	id, _ := stranger["id"].(string)
	delete(stranger, "id")
	delete(known, "id")
	if !reflect.DeepEqual(stranger, known) || len(stranger) != 2 || stranger["status"] != "pending" {
		t.Fatalf("the answer tells an account apart: %v, %v", stranger, known)
	}

	if err := svc.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(post.to) != 3 {
		t.Fatalf("%d mails", len(post.to))
	}
	list := e.send(e.token("webCoord"), fiber.MethodGet, e.group(web)+"/invitations", "")
	wantStatus(t, "list", list, 200, "")
	var items []teaminvite.Item
	list.decode(t, &items)
	if len(items) != 2 || strings.Contains(string(list.body), "ada@") || !strings.Contains(string(list.body), "a***@example.org") {
		t.Fatalf("list %s", list.body)
	}
	wantStatus(t, "a member lists", e.send(e.token("member"), fiber.MethodGet, e.group(web)+"/invitations", ""), 403, "")

	one := "/v1/invitations/" + id
	wantStatus(t, "another Team's Leader resends", e.send(e.token("mobLeader"), fiber.MethodPost, one+"/resend", ""), 403, "")
	wantStatus(t, "resend at once", e.send(e.token("webLeader"), fiber.MethodPost, one+"/resend", ""), 429, "invitation_rate")
	now = now.Add(24 * time.Hour)
	wantStatus(t, "resend", e.send(e.token("webLeader"), fiber.MethodPost, one+"/resend", ""), 202, "")
	wantStatus(t, "resend again", e.send(e.token("webLeader"), fiber.MethodPost, one+"/resend", ""), 429, "invitation_rate")
	wantStatus(t, "another Team's Leader revokes", e.send(e.token("mobLeader"), fiber.MethodDelete, one, ""), 403, "")
	// The inviter may take it back after losing the Team.
	if err := e.dir.RemoveMember(t.Context(), e.ids[web+"/LIDERLER"], e.people["webLeader"]); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "an ex-Leader resends", e.send(e.token("webLeader"), fiber.MethodPost, one+"/resend", ""), 403, "")
	wantStatus(t, "revoke", e.send(e.token("webLeader"), fiber.MethodDelete, one, ""), 204, "")
	wantStatus(t, "resend a revoked one", e.send(e.token("yk"), fiber.MethodPost, one+"/resend", ""), 409, "invitation_closed")
	wantStatus(t, "a bad id", e.send(e.token("yk"), fiber.MethodDelete, "/v1/invitations/x", ""), 400, "invalid_id")
	wantStatus(t, "no such invitation", e.send(e.token("yk"), fiber.MethodDelete, "/v1/invitations/"+uuid.NewString(), ""), 404, "")

	for _, private := range []string{"@", "outsider", "example", "0.0.0.0"} {
		if strings.Contains(logs.String(), private) {
			t.Errorf("a log line holds %q:\n%s", private, logs)
		}
	}
	if !strings.Contains(logs.String(), "team invitations: denied") {
		t.Error("no refusal was logged")
	}
}

// With team delegation off only a Privileged writer invites; with the
// switch off there is no route.
func TestTeamInvitationsWithoutDelegationAndOff(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{})
	const web = "/UYELER/ARGE/WEBLAB"
	paths := []struct{ method, path string }{
		{fiber.MethodPost, e.group(web) + "/invitations"}, {fiber.MethodGet, e.group(web) + "/invitations"},
		{fiber.MethodGet, "/v1/users/me/invitations"}, {fiber.MethodPost, "/v1/invitations/decline"},
		{fiber.MethodPost, "/v1/users/me/invitations/" + uuid.NewString() + "/accept"}, {fiber.MethodPost, "/v1/users/me/invitations/" + uuid.NewString() + "/decline"},
		{fiber.MethodPost, "/v1/invitations/" + uuid.NewString() + "/resend"}, {fiber.MethodDelete, "/v1/invitations/" + uuid.NewString()},
	}
	for _, r := range paths {
		if got := e.send(e.token("yk"), r.method, r.path, `{"email":"ada@example.org"}`); got.status != 404 {
			t.Errorf("off: %s %s answers %d", r.method, r.path, got.status)
		}
	}
	e.withInvitations(false, time.Now)
	wantStatus(t, "a Leader without delegation", e.invite("webLeader", web, "ada@example.org"), 403, "")
	got := e.invite("yk", web, "ada@example.org")
	wantStatus(t, "Privileged", got, 202, "")
	var receipt teaminvite.Receipt
	got.decode(t, &receipt)
	if h, m, s := receipt.ExpiresAt.Clock(); h != 23 || m != 59 || s != 59 || time.Until(receipt.ExpiresAt) < 13*24*time.Hour {
		t.Fatalf("last day %s", receipt.ExpiresAt)
	}
}

// The invited person's side, over the real decisions: who sees and joins
// what, in whose name, and what ends an invitation.
func TestJoiningATeamByInvitation(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true})
	e.person("crowded", "")
	now := time.Now()
	svc, _, logs := e.withInvitations(true, func() time.Time { return now })
	const web, front, mine = "/UYELER/ARGE/WEBLAB", "/UYELER/ARGE/WEBLAB/FRONT", "/v1/users/me/invitations"
	send := func(as, path, address string) string {
		t.Helper()
		got := e.invite(as, path, address)
		wantStatus(t, "invite "+address, got, 202, "")
		var r teaminvite.Receipt
		got.decode(t, &r)
		return r.ID.String()
	}
	answer := func(who, id, what string) rawResponse {
		return e.send(e.token(who), fiber.MethodPost, mine+"/"+id+"/"+what, "")
	}
	status := func(what, id string, want teaminvite.Status) {
		t.Helper()
		got, err := teaminvite.NewPostgresStore(e.pool).Get(t.Context(), uuid.MustParse(id))
		if err != nil || got.Status != want || want != teaminvite.StatusPending && got.Email != "" {
			t.Errorf("%s: row %s, address kept %t (%v), want %s", what, got.Status, got.Email != "", err, want)
		}
	}

	// A person who registered with the address the mail went to.
	first := send("webLeader", web, "Newcomer@Example.test")
	list := e.send(e.token("newcomer"), fiber.MethodGet, mine, "")
	wantStatus(t, "my invitations", list, 200, "")
	var waiting []teaminvite.Waiting
	list.decode(t, &waiting)
	if len(waiting) != 1 || waiting[0].ID.String() != first || waiting[0].TeamName == "" || waiting[0].InviterName == "" || strings.Contains(string(list.body), "@") {
		t.Fatalf("my invitations: %s", list.body)
	}
	wantStatus(t, "another's invitation, join", answer("outsider", first, "accept"), 404, "")
	wantStatus(t, "another's invitation, decline", answer("outsider", first, "decline"), 404, "")
	if got := e.send(e.token("outsider"), fiber.MethodGet, mine, ""); string(got.body) != "[]" {
		t.Errorf("another's list: %s", got.body)
	}
	wantStatus(t, "no such invitation", answer("newcomer", uuid.NewString(), "accept"), 404, "")
	wantStatus(t, "a bad id", answer("newcomer", "x", "accept"), 400, "invalid_id")

	audited, told := len(e.audit.Rows()), len(e.heard.all())
	joined := answer("newcomer", first, "accept")
	wantStatus(t, "join", joined, 200, "")
	if !e.directlyIn("newcomer", web) || !strings.Contains(string(joined.body), `"status":"accepted"`) {
		t.Fatalf("not a member: %s", joined.body)
	}
	rows := e.audit.Rows()[audited:]
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionMemberAdd || rows[0].Via != teamaudit.ViaInvitation || rows[0].Outcome != teamaudit.OutcomeOK ||
		rows[0].Actor.ID != e.people["webLeader"] || rows[0].Actor.Basis != teamaudit.BasisLeader || rows[0].TargetUserID != e.people["newcomer"] {
		t.Fatalf("audit %+v", rows)
	}
	if changes := e.heard.all()[told:]; len(changes) != 1 || !changes[0].Added || changes[0].UserID != e.people["newcomer"] {
		t.Fatalf("the membership mail is not asked for: %+v", changes)
	}
	status("joined", first, teaminvite.StatusAccepted)
	wantStatus(t, "join again", answer("newcomer", first, "accept"), 200, "")
	wantStatus(t, "decline a joined one", answer("newcomer", first, "decline"), 404, "")

	// Already in the Team: the invitation ends, nothing is written.
	again := send("yk", web, "newcomer@example.test")
	wantStatus(t, "join while in the Team", answer("newcomer", again, "accept"), 200, "")
	status("already in", again, teaminvite.StatusAccepted)
	if n := len(e.audit.Rows()) - audited; n != 1 {
		t.Fatalf("%d membership writes, want the first alone", n)
	}

	// The School e-mail of a YTÜ account, and of one that is not.
	school := send("yk", front, "yildiz@std.yildiz.edu.tr")
	outsider := identity.AccountUser{ID: e.people["outsider"], Email: "outsider@example.test", Enabled: true,
		Attributes: map[string][]string{"schoolEmail": {"yildiz@std.yildiz.edu.tr"}, "personalEmail": {"kisisel@example.test"}, "personalEmailVerifiedAt": {"2026-12-01T10:00:00Z"}}}
	e.accounts.PutAccount(outsider)
	// Core's own flag stays when the link is taken off the account.
	if _, err := e.rows.SetYTUProfile(t.Context(), outsider.ID, ytu.Profile{University: "YTÜ", Faculty: "F", Department: "D"}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a school address without the YTÜ link", answer("outsider", school, "accept"), 404, "")
	e.accounts.PutLinks(outsider.ID, identity.LinkedIdentity{Provider: "OBS"})
	wantStatus(t, "a YTÜ account", answer("outsider", school, "accept"), 200, "")

	// Not proven: the Primary e-mail before its mail.
	unproven := send("yk", web, "outsider@example.test")
	wantStatus(t, "an unproven address", answer("outsider", unproven, "accept"), 404, "")
	if got := e.send(e.token("outsider"), fiber.MethodGet, mine, ""); string(got.body) != "[]" {
		t.Errorf("an unproven address lists %s", got.body)
	}
	// Proven by its stamp: the Personal e-mail, the Primary one or not.
	personal := send("yk", web, "kisisel@example.test")
	if got := e.send(e.token("outsider"), fiber.MethodGet, mine, ""); !strings.Contains(string(got.body), personal) {
		t.Errorf("the Personal e-mail lists %s", got.body)
	}
	wantStatus(t, "the Personal e-mail", answer("outsider", personal, "accept"), 200, "")

	// The inviter lost the Team meanwhile.
	lost := send("frontLeader", front, "exleader@example.test")
	if err := e.dir.RemoveMember(t.Context(), e.ids[front+"/LIDERLER"], e.people["frontLeader"]); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "an ex-Leader's invitation", answer("exLeader", lost, "accept"), 410, "invitation_void")
	status("an ex-Leader's", lost, teaminvite.StatusVoid)
	if e.directlyIn("exLeader", front) {
		t.Fatal("joined by an ex-Leader's invitation")
	}
	wantStatus(t, "an ended one again", answer("exLeader", lost, "accept"), 404, "")

	// In as many Groups as a Leader's add may leave a person in: the person
	// may try again, at no cost to the Leader, and joins once there is room.
	crowded := send("webLeader", web, "crowded@example.test")
	var extra string
	for i := range identity.DefaultDelegatedGroupLimit {
		extra = uuid.NewString()
		e.dir.PutGroup(identity.Group{ID: extra, Name: fmt.Sprintf("EK%d", i), Path: fmt.Sprintf("/UYELER/ARGE/EK%d", i)})
		if err := e.dir.AddMember(t.Context(), extra, e.people["crowded"]); err != nil {
			t.Fatal(err)
		}
	}
	audited = len(e.audit.Rows())
	for range identity.DefaultDelegatedWrites + 1 {
		wantStatus(t, "in too many Groups", answer("crowded", crowded, "accept"), 409, identity.CodeGroupLimit)
	}
	if n := len(e.audit.Rows()) - audited; n != 0 {
		t.Errorf("%d rows for the refused tries", n)
	}
	if err := e.dir.RemoveMember(t.Context(), extra, e.people["crowded"]); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "in one Group fewer", answer("crowded", crowded, "accept"), 200, "")

	// The Team became protected meanwhile, for a Privileged inviter too.
	shut := send("yk", front, "crowded@example.test")
	if err := e.dir.SetGroupClientRoles(t.Context(), e.ids[front], []identity.ClientRole{{ClientID: identity.KeycloakAdminClient, Role: "view-users"}}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a Team protected since", answer("crowded", shut, "accept"), 410, "invitation_void")
	status("a Team protected since", shut, teaminvite.StatusVoid)
	if err := e.dir.SetGroupClientRoles(t.Context(), e.ids[front], nil); err != nil {
		t.Fatal(err)
	}

	declined := send("yk", web, "exleader@example.test")
	wantStatus(t, "decline", answer("exLeader", declined, "decline"), 204, "")
	status("declined", declined, teaminvite.StatusDeclined)

	late := send("yk", front, "exleader@example.test")
	now = now.Add(16 * 24 * time.Hour)
	wantStatus(t, "join after the last day", answer("exLeader", late, "accept"), 410, "invitation_expired")
	wantStatus(t, "decline after the last day", answer("exLeader", late, "decline"), 410, "invitation_expired")
	if e.directlyIn("exLeader", front) {
		t.Fatal("joined after the last day")
	}

	metrics := svc.Prometheus()
	for _, line := range []string{`{result="accepted"} 5`, `{result="declined"} 1`, `{result="void"} 2`, `{result="expired"} 2`} {
		if !strings.Contains(metrics, "skylab_invitation_decisions_total"+line+"\n") {
			t.Errorf("no %s in\n%s", line, metrics)
		}
	}
	if strings.Contains(logs.String(), "@") {
		t.Errorf("a log line holds an address:\n%s", logs)
	}
}

// The mail's decline link: no sign-in, one answer whatever the key.
func TestDecliningATeamInvitationByLink(t *testing.T) {
	e := newDelegationEnv(t, delegationSetup{on: true})
	now := time.Now()
	svc, post, logs := e.withInvitations(true, func() time.Time { return now })
	got := e.invite("yk", "/UYELER/ARGE/WEBLAB", "ada@example.org")
	var r teaminvite.Receipt
	got.decode(t, &r)
	if err := svc.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, key, _ := strings.Cut(post.declineURLs[0], "#t=")
	left := func() teaminvite.Status {
		t.Helper()
		i, err := teaminvite.NewPostgresStore(e.pool).Get(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return i.Status
	}
	decline := func(body string) rawResponse {
		return e.send("", fiber.MethodPost, handlers.TeamInvitationDeclinePath, body)
	}
	for _, body := range []string{"", "{", `{"token":""}`, `{"token":"x"}`, `{"token":"` + strings.Repeat("A", 43) + `"}`} {
		if got := decline(body); got.status != 204 || len(got.body) != 0 {
			t.Errorf("%q: %d %s", body, got.status, got.body)
		}
	}
	if s := left(); s != teaminvite.StatusPending {
		t.Fatalf("a wrong key made it %s", s)
	}
	for range 2 {
		if got := decline(`{"token":"` + key + `"}`); got.status != 204 || len(got.body) != 0 {
			t.Errorf("the key: %d %s", got.status, got.body)
		}
	}
	if s := left(); s != teaminvite.StatusDeclined {
		t.Fatalf("the key left it %s", s)
	}
	for range handlers.TeamInvitationDeclinesPerClientMinute - 7 {
		decline(`{"token":"x"}`)
	}
	wantStatus(t, "over the minute's budget", decline(`{"token":"x"}`), 429, "rate_limited")
	if metrics := svc.Prometheus(); !strings.Contains(metrics, `skylab_invitation_decisions_total{result="declined"} 1`+"\n") {
		t.Errorf("metrics\n%s", metrics)
	}
	for _, private := range []string{key, "ada", "0.0.0.0"} {
		if strings.Contains(logs.String(), private) {
			t.Errorf("a log line holds %q:\n%s", private, logs)
		}
	}
}
