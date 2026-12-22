package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// invitationPost takes every invitation mail.
type invitationPost struct{ to []string }

func (*invitationPost) TeamInvitationConfigured() bool { return true }
func (p *invitationPost) TeamInvitation(_ context.Context, _, to string, _ mail.TeamInvitation) error {
	p.to = append(p.to, to)
	return nil
}

// withInvitations serves e with the team invitations on, over e's own
// directory and decisions; the lines they log go to the buffer.
func (e *delegationEnv) withInvitations(delegated bool, now func() time.Time) (*teaminvite.Service, *invitationPost, *bytes.Buffer) {
	e.t.Helper()
	pool := testpostgres.Start(e.t)
	if err := migrate.Apply(e.t.Context(), pool); err != nil {
		e.t.Fatal(err)
	}
	accounts := user.NewPostgresStore(pool)
	for name, id := range e.people {
		if _, _, err := user.NewService(accounts).Ensure(e.t.Context(), id, user.Profile{Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "Kişi"}); err != nil {
			e.t.Fatal(err)
		}
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = delegated
	az := authz.NewAuthorizer(policy)
	options := identity.Options{TeamCodes: e.codes, TeamAudit: e.audit,
		Delegation: identity.NewTeamDelegation(policy, e.dir, e.dir, identity.TeamDelegationOptions{})}
	deps := memoryDepsDecidedBy(e.dir, options, az)
	deps.Identity = identity.NewServiceWithOptions(identity.AuditedDirectory(e.dir, e.audit, nil), e.users, az, options)
	deps.ParseToken = e.keys.Parse()
	var logs bytes.Buffer
	post := &invitationPost{}
	svc, err := teaminvite.NewService(teaminvite.Config{
		Settings: teaminvite.Settings{Enabled: true, TTL: teaminvite.DefaultTTL, AccountCenterURL: "https://my.test", NoticeURL: "https://site.test/k.pdf"},
		Rules:    teaminvite.Rules{PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups},
		Store:    teaminvite.NewPostgresStore(pool), Memberships: deps.Identity, Groups: e.dir,
		People: teammail.DirectoryPeople{Directory: e.dir, Accounts: accounts}, Accounts: accounts, Mail: post, Now: now, Logf: log.New(&logs, "", 0).Printf,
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
