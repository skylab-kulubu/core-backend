package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// auditedApp is the identity routes over dir with the Team audit record in
// front of its writes, as main wires them.
func auditedApp(t *testing.T, ident authn.Identity, dir *identity.Memory, audit teamaudit.Writer) *fiber.App {
	t.Helper()
	return auditedAppWith(t, ident, dir, audit, identity.Options{})
}

// auditedAppWith is auditedApp with the service's options: main's Team code
// ledger, for one.
func auditedAppWith(t *testing.T, ident authn.Identity, dir interface {
	identity.Directory
	identity.KeycloakAdminGroups
}, audit teamaudit.Writer, options identity.Options) *fiber.App {
	t.Helper()
	options.TeamAudit, options.AdminGroups = audit, dir
	svc := identity.NewServiceWithOptions(identity.AuditedDirectory(dir, audit, t.Logf), user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()), options)
	h := NewIdentityHandler(svc)
	app := fiber.New()
	app.Use(obs.NewHTTP(obs.HTTPOptions{Logger: slog.New(slog.DiscardHandler)}).Middleware())
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, ident)
		return c.Next()
	})
	app.Post("/v1/groups", h.CreateGroup)
	app.Patch("/v1/groups/:groupId", h.UpdateGroup)
	app.Delete("/v1/groups/:groupId", h.DeleteGroup)
	app.Post("/v1/groups/:groupId/members", h.AddMember)
	app.Delete("/v1/groups/:groupId/members/:userId", h.RemoveMember)
	app.Put("/v1/groups/:groupId/client-roles", h.SetGroupClientRoles)
	app.Post("/v1/users/:id/client-roles", h.AddUserExtraRole)
	app.Delete("/v1/users/:id/client-roles", h.RemoveUserExtraRole)
	return app
}

type auditFixture struct {
	dir                 *identity.Memory
	uyeler, weblab, agc identity.Group
	// leaders is WEBLAB's Leader group: the role mapping write's target
	// (a top Team's Leader group takes roles).
	leaders               identity.Group
	member, sub, newcomer uuid.UUID
	// service is a client's service account: who takes a role directly.
	service uuid.UUID
}

// auditTree is /UYELER/ARGE/WEBLAB with a sub-team AGC; member sits in
// WEBLAB, sub in AGC.
func auditTree() auditFixture {
	f := auditFixture{dir: identity.NewMemory()}
	f.uyeler = identity.Group{ID: uuid.NewString(), Name: "UYELER", Path: "/UYELER"}
	arge := identity.Group{ID: uuid.NewString(), Name: "ARGE", Path: "/UYELER/ARGE"}
	f.weblab = identity.Group{ID: uuid.NewString(), Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB",
		Attributes: map[string]string{"display_name_tr": "Web", "public_listing": "true", "note": "x"}}
	f.agc = identity.Group{ID: uuid.NewString(), Name: "AGC", Path: "/UYELER/ARGE/WEBLAB/AGC"}
	f.leaders = identity.Group{ID: uuid.NewString(), Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"}
	for _, g := range []identity.Group{f.uyeler, arge, f.weblab, f.agc, f.leaders} {
		f.dir.PutGroup(g)
	}
	f.member, f.sub, f.newcomer = uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{f.member, f.sub, f.newcomer} {
		f.dir.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test", FirstName: "Ada"})
	}
	f.service = uuid.New()
	f.dir.PutUser(identity.Person{ID: f.service, Username: "service-account-forms", ServiceAccount: true})
	ctx := context.Background()
	_ = f.dir.AddMember(ctx, f.weblab.ID, f.member)
	_ = f.dir.AddMember(ctx, f.agc.ID, f.sub)
	_ = f.dir.SetGroupClientRoles(ctx, f.weblab.ID, []identity.ClientRole{{ClientID: "core", Role: "events:manage"}})
	_ = f.dir.SetGroupClientRoles(ctx, f.leaders.ID, []identity.ClientRole{{ClientID: "core", Role: "events:manage"}})
	_ = f.dir.AddUserExtraRole(ctx, f.service, identity.ClientRole{ClientID: "core", Role: "events:manage"})
	f.dir.Ops = nil
	return f
}

func auditRequest(t *testing.T, app *fiber.App, method, target, body string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(fiber.HeaderXRequestID, "req-"+strings.ReplaceAll(strings.Trim(target, "/"), "/", "-"))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var groupWrites = []string{"CreateGroup", "UpdateGroup", "AddMember", "RemoveMember", "SetGroupClientRoles", "AddUserExtraRole", "RemoveUserExtraRole"}

func writeOps(dir *identity.Memory) []string {
	var ops []string
	for _, op := range dir.Ops {
		if slices.Contains(groupWrites, op) {
			ops = append(ops, op)
		}
	}
	return ops
}

type auditWrite struct {
	name, method, target, body string
	want                       int
	check                      func(t *testing.T, f auditFixture, row teamaudit.Row)
}

func auditWrites(f auditFixture) []auditWrite {
	return []auditWrite{
		{"create", fiber.MethodPost, "/v1/groups", `{"name":"NEWTEAM","parentId":"` + f.weblab.ID + `"}`, fiber.StatusCreated,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionTeamCreate || row.GroupPath != "/UYELER/ARGE/WEBLAB/NEWTEAM" || row.GroupID == "" ||
					row.After == nil || row.After.ID != row.GroupID || row.After.ParentID != f.weblab.ID || row.After.Code != "NEWTEAM" {
					t.Fatalf("create row %+v after %+v", row, row.After)
				}
			}},
		{"attributes", fiber.MethodPatch, "/v1/groups/" + f.weblab.ID,
			`{"attributes":{"display_name_tr":"Web Lab","public_listing":"true","note":"y"}}`, fiber.StatusOK,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionGroupAttributes || row.GroupID != f.weblab.ID || row.Before.Code != "WEBLAB" ||
					row.Before.Attributes["display_name_tr"] != "Web" || row.After.Attributes["display_name_tr"] != "Web Lab" ||
					len(row.After.Attributes) != 1 || !slices.Equal(row.After.OtherAttributes, []string{"note"}) {
					t.Fatalf("attributes row before %+v after %+v", row.Before, row.After)
				}
			}},
		{"rename", fiber.MethodPatch, "/v1/groups/" + f.agc.ID, `{"name":"AGC2"}`, fiber.StatusOK,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionTeamCode || row.GroupPath != f.agc.Path || row.Before.Code != "AGC" ||
					row.After.Code != "AGC2" || row.After.Path != "/UYELER/ARGE/WEBLAB/AGC2" {
					t.Fatalf("rename row before %+v after %+v", row.Before, row.After)
				}
			}},
		{"add member", fiber.MethodPost, "/v1/groups/" + f.weblab.ID + "/members", `{"userId":"` + f.newcomer.String() + `"}`, fiber.StatusNoContent,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionMemberAdd || row.GroupID != f.weblab.ID || row.TargetUserID != f.newcomer || row.Before != nil || row.After != nil {
					t.Fatalf("add row %+v", row)
				}
			}},
		{"remove through the parent roster", fiber.MethodDelete, "/v1/groups/" + f.weblab.ID + "/members/" + f.sub.String(), "", fiber.StatusNoContent,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				// The Source group the membership came from, not the
				// roster's Group, at its path now (renamed above, as
				// Keycloak moves a renamed Group's path).
				if row.Action != teamaudit.ActionMemberRemove || row.GroupID != f.agc.ID || row.GroupPath != "/UYELER/ARGE/WEBLAB/AGC2" || row.TargetUserID != f.sub {
					t.Fatalf("remove row %+v", row)
				}
			}},
		{"roles", fiber.MethodPut, "/v1/groups/" + f.leaders.ID + "/client-roles", `[{"clientId":"core","role":"media:attach"},{"clientId":"cms","role":"access"}]`, fiber.StatusNoContent,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionGroupRoles || row.GroupID != f.leaders.ID ||
					!slices.Equal(row.Before.Roles, []string{"core:events:manage"}) ||
					!slices.Equal(row.After.Roles, []string{"cms:access", "core:media:attach"}) {
					t.Fatalf("roles row before %+v after %+v", row.Before, row.After)
				}
			}},
		{"give a direct role", fiber.MethodPost, "/v1/users/" + f.service.String() + "/client-roles", `{"clientId":"core","role":"media:attach"}`, fiber.StatusNoContent,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionUserRoles || row.TargetUserID != f.service || row.GroupID != "" || row.GroupPath != "" ||
					row.Before != nil || row.After == nil || !slices.Equal(row.After.Roles, []string{"core:media:attach"}) {
					t.Fatalf("give row %+v before %+v after %+v", row, row.Before, row.After)
				}
			}},
		{"take a direct role", fiber.MethodDelete, "/v1/users/" + f.service.String() + "/client-roles?clientId=core&role=events:manage", "", fiber.StatusNoContent,
			func(t *testing.T, f auditFixture, row teamaudit.Row) {
				if row.Action != teamaudit.ActionUserRoles || row.TargetUserID != f.service || row.GroupID != "" || row.GroupPath != "" ||
					row.After != nil || row.Before == nil || !slices.Equal(row.Before.Roles, []string{"core:events:manage"}) {
					t.Fatalf("take row %+v before %+v after %+v", row, row.Before, row.After)
				}
			}},
	}
}

// Every Group write and direct role change of Privileged leaves exactly one row, finished ok, with
// the caller as the actor on a privileged basis, the token's client and the
// request's id.
func TestPrivilegedGroupWritesLeaveOneAuditRowEach(t *testing.T) {
	t.Parallel()
	f := auditTree()
	audit := teamaudit.NewMemory()
	ident := adminIdent()
	ident.Client = "admin-panel"
	app := auditedApp(t, ident, f.dir, audit)
	for i, w := range auditWrites(f) {
		resp, body := auditRequest(t, app, w.method, w.target, w.body)
		if resp.StatusCode != w.want {
			t.Fatalf("%s: status %d %s", w.name, resp.StatusCode, body)
		}
		rows := audit.Rows()
		if len(rows) != i+1 {
			t.Fatalf("%s: %d rows after %d writes", w.name, len(rows), i+1)
		}
		row := rows[i]
		if row.Outcome != teamaudit.OutcomeOK || row.ErrorCode != "" || row.Actor.ID != ident.ID ||
			row.Actor.Basis != teamaudit.BasisPrivileged || row.Actor.ViaGroupID != "" || row.Actor.Client != "admin-panel" ||
			row.Actor.CorrelationID != resp.Header.Get(fiber.HeaderXRequestID) || row.Actor.CorrelationID == "" {
			t.Fatalf("%s: row %+v", w.name, row)
		}
		w.check(t, f, row)
	}
}

// With the audit record down every Group write answers 503
// audit_unavailable and no write reaches the directory.
func TestGroupWritesStopWhenTheAuditRecordIsDown(t *testing.T) {
	t.Parallel()
	f := auditTree()
	audit := teamaudit.NewMemory()
	audit.SetUnavailable(true)
	app := auditedApp(t, adminIdent(), f.dir, audit)
	for _, w := range auditWrites(f) {
		resp, body := auditRequest(t, app, w.method, w.target, w.body)
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal([]byte(body), &problem)
		if resp.StatusCode != fiber.StatusServiceUnavailable || problem.Code != "audit_unavailable" ||
			resp.Header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Fatalf("%s: status %d %s", w.name, resp.StatusCode, body)
		}
	}
	if ops := writeOps(f.dir); len(ops) != 0 {
		t.Fatalf("writes reached the directory: %v", ops)
	}
	if len(audit.Rows()) != 0 {
		t.Fatal("rows written while down")
	}
}

// A caller whose subject is not an id carries no actor: no row, no change.
func TestGroupWriteWithoutAnActorIsRefused(t *testing.T) {
	t.Parallel()
	f := auditTree()
	audit := teamaudit.NewMemory()
	app := auditedApp(t, authn.Identity{Groups: []string{"/UYELER/YK"}}, f.dir, audit)
	resp, body := auditRequest(t, app, fiber.MethodPost, "/v1/groups/"+f.weblab.ID+"/members", `{"userId":"`+f.newcomer.String()+`"}`)
	if resp.StatusCode != fiber.StatusServiceUnavailable || len(writeOps(f.dir)) != 0 || len(audit.Rows()) != 0 {
		t.Fatalf("status %d %s ops %v", resp.StatusCode, body, writeOps(f.dir))
	}
}

// A write Keycloak refuses finishes its row as failed with the code; one
// authorization refuses writes no row.
func TestFailedAndForbiddenGroupWrites(t *testing.T) {
	t.Parallel()
	f := auditTree()
	audit := teamaudit.NewMemory()
	app := auditedApp(t, ykIdent(), f.dir, audit)
	resp, body := auditRequest(t, app, fiber.MethodPost, "/v1/groups/"+f.weblab.ID+"/members", `{"userId":"`+uuid.NewString()+`"}`)
	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	rows := audit.Rows()
	if len(rows) != 1 || rows[0].Outcome != teamaudit.OutcomeFailed || rows[0].ErrorCode != "not_found" {
		t.Fatalf("rows %+v", rows)
	}

	member := authn.Identity{ID: f.member, Groups: []string{f.weblab.Path}}
	forbidden := auditedApp(t, member, f.dir, audit)
	resp, _ = auditRequest(t, forbidden, fiber.MethodPost, "/v1/groups/"+f.weblab.ID+"/members", `{"userId":"`+f.newcomer.String()+`"}`)
	if resp.StatusCode != fiber.StatusForbidden || len(audit.Rows()) != 1 {
		t.Fatalf("forbidden: status %d rows %d", resp.StatusCode, len(audit.Rows()))
	}
}

// A direct role a rule refuses is a denied row with the rule's code, and
// nothing reaches the directory; an unknown person writes none.
func TestRefusedDirectRolesAreDeniedRows(t *testing.T) {
	t.Parallel()
	f := auditTree()
	audit := teamaudit.NewMemory()
	app := auditedApp(t, ykIdent(), f.dir, audit)
	for i, tc := range []struct {
		person     uuid.UUID
		body, code string
		role       string
	}{
		{f.member, `{"clientId":"core","role":"events:manage"}`, identity.CodeDirectRoleNotAllowed, "core:events:manage"},
		{f.service, `{"clientId":"realm-management","role":"manage-users"}`, identity.CodeKeycloakAdminRole, "realm-management:manage-users"},
	} {
		resp, body := auditRequest(t, app, fiber.MethodPost, "/v1/users/"+tc.person.String()+"/client-roles", tc.body)
		if resp.StatusCode != fiber.StatusForbidden || !strings.Contains(body, `"code":"`+tc.code+`"`) {
			t.Fatalf("%s: status %d %s", tc.code, resp.StatusCode, body)
		}
		rows := audit.Rows()
		if len(rows) != i+1 {
			t.Fatalf("%s: rows %+v", tc.code, rows)
		}
		row := rows[i]
		if row.Action != teamaudit.ActionUserRoles || row.Outcome != teamaudit.OutcomeDenied || row.ErrorCode != tc.code ||
			row.TargetUserID != tc.person || row.Actor.ID != ykIdent().ID || row.Actor.Basis != teamaudit.BasisPrivileged ||
			!slices.Equal(row.After.Roles, []string{tc.role}) {
			t.Fatalf("%s: row %+v after %+v", tc.code, row, row.After)
		}
	}
	resp, _ := auditRequest(t, app, fiber.MethodPost, "/v1/users/"+uuid.NewString()+"/client-roles", `{"clientId":"core","role":"media:attach"}`)
	if resp.StatusCode != fiber.StatusNotFound || len(audit.Rows()) != 2 || len(writeOps(f.dir)) != 0 {
		t.Fatalf("unknown person: status %d rows %d ops %v", resp.StatusCode, len(audit.Rows()), writeOps(f.dir))
	}
}

// directRoleFaults answers UserExtraRoles and RoleProtection with its
// errors, when set.
type directRoleFaults struct {
	*identity.Memory
	read, role error
}

func (d directRoleFaults) UserExtraRoles(ctx context.Context, id uuid.UUID) ([]identity.ClientRole, error) {
	if d.read != nil {
		return nil, d.read
	}
	return d.Memory.UserExtraRoles(ctx, id)
}

func (d directRoleFaults) RoleProtection(ctx context.Context, role identity.ClientRole) (identity.Protection, error) {
	if d.role != nil {
		return identity.Protection{}, d.role
	}
	return d.Memory.RoleProtection(ctx, role)
}

// Giving a role the account holds directly and taking one it does not hold
// change nothing: 204 with no row and no write. Where that cannot be told,
// the write goes on with its row.
func TestUnchangedDirectRolesLeaveNoRow(t *testing.T) {
	t.Parallel()
	const give, take = "AddUserExtraRole", "RemoveUserExtraRole"
	for _, tc := range []struct {
		name       string
		read, role error
		ops        []string
	}{
		{"no change", nil, nil, nil},
		{"the direct roles cannot be read", errors.New("keycloak is down"), nil, []string{give, take}},
		{"the role is not known", nil, identity.ErrInvalid, []string{take}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := auditTree()
			audit := teamaudit.NewMemory()
			app := auditedAppWith(t, adminIdent(), directRoleFaults{f.dir, tc.read, tc.role}, audit, identity.Options{})
			roles := "/v1/users/" + f.service.String() + "/client-roles"
			for _, call := range [][3]string{
				{fiber.MethodPost, roles, `{"clientId":"core","role":"events:manage"}`},
				{fiber.MethodDelete, roles + "?clientId=core&role=media:attach", ""},
			} {
				if resp, body := auditRequest(t, app, call[0], call[1], call[2]); resp.StatusCode != fiber.StatusNoContent {
					t.Fatalf("%s: status %d %s", call[0], resp.StatusCode, body)
				}
			}
			if ops := writeOps(f.dir); !slices.Equal(ops, tc.ops) || len(audit.Rows()) != len(tc.ops) {
				t.Fatalf("ops %v rows %+v, want %v", ops, audit.Rows(), tc.ops)
			}
		})
	}
}

// The deletion of a person and the end of their sessions over HTTP: who is
// not in the ADMIN root gets 403 privileged_target for a privileged person,
// and each request and refusal is one row of the Team audit record naming
// the caller, the person and the client.
func TestPersonDeletionAndLogoutAreGuardedAndRecorded(t *testing.T) {
	dir, store := identity.NewMemory(), user.NewMemoryStore()
	people := map[string]uuid.UUID{"/ADMIN": uuid.New(), "/UYELER/YK": uuid.New(), "/UYELER/ARGE/WEBLAB": uuid.New()}
	for path, id := range people {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		dir.PutGroup(g)
		dir.PutUser(identity.Person{ID: id, Email: id.String() + "@example.test"})
		if _, _, err := user.NewService(store).Ensure(t.Context(), id, user.Profile{Email: id.String() + "@example.test"}); err != nil {
			t.Fatal(err)
		}
		if err := dir.AddMember(t.Context(), g.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		caller, target string
		status         int
		code           string
		outcome        teamaudit.Outcome
	}{
		{"/UYELER/YK", "/ADMIN", fiber.StatusForbidden, "privileged_target", teamaudit.OutcomeDenied},
		{"/UYELER/YK", "/UYELER/ARGE/WEBLAB", fiber.StatusNoContent, "", teamaudit.OutcomeOK},
		{"/ADMIN", "/UYELER/YK", fiber.StatusNoContent, "", teamaudit.OutcomeOK},
	} {
		for _, call := range []struct {
			method, suffix string
			action         teamaudit.Action
		}{
			{fiber.MethodPost, "/logout", teamaudit.ActionUserLogout},
			{fiber.MethodDelete, "", teamaudit.ActionUserDelete},
		} {
			audit := teamaudit.NewMemory()
			h := NewIdentityHandler(identity.NewServiceWithOptions(identity.AuditedDirectory(dir, audit, t.Logf), store,
				authz.NewAuthorizer(authz.DefaultPolicy()), identity.Options{
					AccountErasureEnabled: true, AccessProjector: handlerDeletionProjector{}, TeamAudit: audit, People: dir,
				}))
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				c.Locals(authn.LocalsIdentity, authn.Identity{ID: people[tc.caller], Groups: []string{tc.caller}, Client: "admin"})
				return c.Next()
			})
			app.Delete("/v1/users/:id", h.DeleteUser)
			app.Post("/v1/users/:id/logout", h.LogoutAllSessions)
			resp, err := app.Test(httptest.NewRequest(call.method, "/v1/users/"+people[tc.target].String()+call.suffix, nil))
			if err != nil {
				t.Fatal(err)
			}
			var problem struct{ Code string }
			raw, _ := io.ReadAll(resp.Body)
			_ = json.Unmarshal(raw, &problem)
			name := tc.caller + " " + string(call.action) + " " + tc.target
			if resp.StatusCode != tc.status || problem.Code != tc.code {
				t.Errorf("%s: %d %s", name, resp.StatusCode, raw)
			}
			rows := audit.Rows()
			if len(rows) != 1 || rows[0].Action != call.action || rows[0].Outcome != tc.outcome || rows[0].ErrorCode != tc.code ||
				rows[0].Actor.ID != people[tc.caller] || rows[0].Actor.Client != "admin" || rows[0].TargetUserID != people[tc.target] {
				t.Errorf("%s: rows %+v", name, rows)
			}
		}
	}
}
