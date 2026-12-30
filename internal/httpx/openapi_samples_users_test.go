package httpx_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The sample answers of the people, own account, client role and app
// assignment routes (api-belge 07): each is called for real and its answer
// checked against the document.

// usersSampleCall sends method path with token and body (JSON when it starts
// with { or [) and returns the answer.
func usersSampleCall(t *testing.T, app *fiber.App, token, method, path, body string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	}
	if token != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	}
	resp, err := app.Test(req, slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// wantDocumented checks resp is status and matches the document's
// operation method path.
func wantDocumented(t *testing.T, resp *http.Response, status int, method, path string) []byte {
	t.Helper()
	body := documentedResponse(t, method, path, resp)
	if resp.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d; body %s", method, path, resp.StatusCode, status, body)
	}
	return body
}

// The caller's own routes: their record, a profile change, a picture, their
// capabilities and managed Teams.
func TestOpenAPISampleUsersMe(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.New()
	token := keys.Token(t, jwt.MapClaims{
		"sub": id.String(), "email": "ayse@example.com", "given_name": "Ayşe", "family_name": "Işık", "groups": []string{"/UYELER/YK"},
	})

	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodGet, "/v1/users/me", ""), fiber.StatusOK, fiber.MethodGet, "/users/me")
	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodPatch, "/v1/users/me", `{"linkedin":"https://www.linkedin.com/in/ornek"}`),
		fiber.StatusOK, fiber.MethodPatch, "/users/me")
	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodPut, "/v1/users/me", `{"firstName":"Ayşe","lastName":"Işık"}`),
		fiber.StatusOK, fiber.MethodPut, "/users/me")
	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodPatch, "/v1/users/me", `{`),
		fiber.StatusBadRequest, fiber.MethodPatch, "/users/me")

	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("image", "ayse.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(grayPNG(t, 64, 64)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(fiber.MethodPost, "/v1/users/me/profile-picture", &form)
	req.Header.Set(fiber.HeaderContentType, writer.FormDataContentType())
	req.Header.Set(fiber.HeaderAuthorization, "Bearer "+token)
	resp, err := app.Test(req, slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	wantDocumented(t, resp, fiber.StatusOK, fiber.MethodPost, "/users/me/profile-picture")
	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodDelete, "/v1/users/me/profile-picture", ""),
		fiber.StatusNoContent, fiber.MethodDelete, "/users/me/profile-picture")

	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodGet, "/v1/users/me/capabilities", ""),
		fiber.StatusOK, fiber.MethodGet, "/users/me/capabilities")
	wantDocumented(t, usersSampleCall(t, app, token, fiber.MethodGet, "/v1/users/me/managed-groups", ""),
		fiber.StatusOK, fiber.MethodGet, "/users/me/managed-groups")
	wantDocumented(t, usersSampleCall(t, app, "", fiber.MethodGet, "/v1/users/me", ""),
		fiber.StatusUnauthorized, fiber.MethodGet, "/users/me")
}

// A YK member manages a person: creates them, reads the list, the
// directory and the card, changes the profile, gives and takes a client
// role, ends the sessions and asks for the erasure; a member reads nothing.
func TestOpenAPISampleUsersManagement(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	dir.PutClientRole(identity.ClientRole{ClientID: "forms", Role: "skyforms:access"})
	audit := teamaudit.NewMemory()
	deps := memoryDepsOver(dir, identity.Options{TeamAudit: audit})
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)
	ykID := uuid.NewString()
	yk := groupToken(t, keys, ykID, "/UYELER/YK")
	member := groupToken(t, keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB")

	created := wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodPost, "/v1/users", `{"email":"ayse@example.com","firstName":"Ayşe","lastName":"Işık"}`),
		fiber.StatusCreated, fiber.MethodPost, "/users")
	var got identity.Person
	if err := json.Unmarshal(created, &got); err != nil {
		t.Fatal(err)
	}
	id := got.ID.String()
	person := "/v1/users/" + id

	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodGet, "/v1/users?q=ay", ""), fiber.StatusOK, fiber.MethodGet, "/users")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodGet, "/v1/users/directory?size=10", ""), fiber.StatusOK, fiber.MethodGet, "/users/directory")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodGet, "/v1/users/directory?page=0", ""), fiber.StatusBadRequest, fiber.MethodGet, "/users/directory")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodPatch, person, `{"phone":"+905550000000","department":"Bilgisayar Mühendisliği"}`),
		fiber.StatusOK, fiber.MethodPatch, "/users/{id}")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodGet, person, ""), fiber.StatusOK, fiber.MethodGet, "/users/{id}")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodGet, "/v1/users/not-an-id", ""), fiber.StatusBadRequest, fiber.MethodGet, "/users/{id}")
	wantDocumented(t, usersSampleCall(t, app, member, fiber.MethodGet, person, ""), fiber.StatusForbidden, fiber.MethodGet, "/users/{id}")
	wantDocumented(t, usersSampleCall(t, app, member, fiber.MethodGet, "/v1/users", ""), fiber.StatusForbidden, fiber.MethodGet, "/users")
	// A person is given no role directly while DIRECT_USER_ROLES is off.
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodPost, person+"/client-roles", `{"clientId":"forms","role":"skyforms:access"}`),
		fiber.StatusForbidden, fiber.MethodPost, "/users/{id}/client-roles")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodDelete, person+"/client-roles?clientId=forms&role=skyforms:access", ""),
		fiber.StatusNoContent, fiber.MethodDelete, "/users/{id}/client-roles")
	if err := dir.AddUserExtraRole(t.Context(), got.ID, identity.ClientRole{ClientID: "forms", Role: "skyforms:access"}); err != nil {
		t.Fatal(err)
	}
	audit.SetUnavailable(true)
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodDelete, person+"/client-roles?clientId=forms&role=skyforms:access", ""),
		fiber.StatusServiceUnavailable, fiber.MethodDelete, "/users/{id}/client-roles")
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodPost, person+"/logout", ""), fiber.StatusServiceUnavailable, fiber.MethodPost, "/users/{id}/logout")
	audit.SetUnavailable(false)
	wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodPost, person+"/logout", ""), fiber.StatusNoContent, fiber.MethodPost, "/users/{id}/logout")
	wantDocumented(t, usersSampleCall(t, app, member, fiber.MethodDelete, person, ""), fiber.StatusForbidden, fiber.MethodDelete, "/users/{id}")
	if own := wantDocumented(t, usersSampleCall(t, app, yk, fiber.MethodDelete, "/v1/users/"+ykID, ""), fiber.StatusConflict, fiber.MethodDelete, "/users/{id}"); !strings.Contains(string(own), `"code":"own_account"`) {
		t.Fatalf("own account: %s", own)
	}
}

// The person card's account: ADMIN reads it and sets a temporary password;
// their own account is refused.
func TestOpenAPISampleUsersAccount(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	accounts := identity.NewMemoryAccounts()
	deps.UserAccounts = identity.NewUserAccounts(identity.UserAccountOptions{
		Accounts: accounts, People: dir, Users: user.NewMemoryStore(), Authz: authz.NewAuthorizer(authz.DefaultPolicy()), Audit: teamaudit.NewMemory(),
	})
	app := httpx.New(deps)
	target := uuid.New()
	dir.PutUser(identity.Person{ID: target, Email: "ayse@example.com", FirstName: "Ayşe", LastName: "Işık"})
	accounts.PutAccount(identity.AccountUser{ID: target, Username: "ayse", Email: "ayse@example.com", Enabled: true})
	adminID := uuid.NewString()
	admin := groupToken(t, keys, adminID, "/ADMIN")
	person := "/v1/users/" + target.String()

	wantDocumented(t, usersSampleCall(t, app, admin, fiber.MethodGet, person+"/account", ""), fiber.StatusOK, fiber.MethodGet, "/users/{id}/account")
	wantDocumented(t, usersSampleCall(t, app, admin, fiber.MethodPost, person+"/password", ""), fiber.StatusOK, fiber.MethodPost, "/users/{id}/password")
	wantDocumented(t, usersSampleCall(t, app, admin, fiber.MethodPut, person+"/required-actions", `{"actions":["UPDATE_PASSWORD"]}`),
		fiber.StatusNoContent, fiber.MethodPut, "/users/{id}/required-actions")
	wantDocumented(t, usersSampleCall(t, app, admin, fiber.MethodPut, "/v1/users/"+adminID+"/enabled", `{"enabled":false}`),
		fiber.StatusConflict, fiber.MethodPut, "/users/{id}/enabled")
	wantDocumented(t, usersSampleCall(t, app, admin, fiber.MethodPut, person+"/email", `{"address":"ayse@std.yildiz.edu.tr"}`),
		fiber.StatusUnprocessableEntity, fiber.MethodPut, "/users/{id}/email")
}

// The client roles a person card offers.
func TestOpenAPISampleClientRoles(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	dir.PutClientRole(identity.ClientRole{ClientID: "forms", Role: "skyforms:access"})
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	app := httpx.New(deps)

	body := wantDocumented(t, usersSampleCall(t, app, groupToken(t, keys, uuid.NewString(), "/UYELER/DK"), fiber.MethodGet, "/v1/client-roles", ""),
		fiber.StatusOK, fiber.MethodGet, "/client-roles")
	if !strings.Contains(string(body), "skyforms:access") {
		t.Fatalf("roles %s", body)
	}
	wantDocumented(t, usersSampleCall(t, app, groupToken(t, keys, uuid.NewString(), "/UYELER/ARGE/WEBLAB"), fiber.MethodGet, "/v1/client-roles", ""),
		fiber.StatusForbidden, fiber.MethodGet, "/client-roles")
}

// The app assignments: the list, an app's assignments, an assignment and
// its removal, the record and the targets.
func TestOpenAPISampleApps(t *testing.T) {
	t.Parallel()
	e := newAppsEnv(t, true)
	admin, member := e.appToken("admin"), e.appToken("member")

	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps", ""), fiber.StatusOK, fiber.MethodGet, "/apps")
	wantDocumented(t, usersSampleCall(t, e.app, member, fiber.MethodGet, "/v1/apps", ""), fiber.StatusForbidden, fiber.MethodGet, "/apps")
	target := groupTarget(e, "/UYELER/ARGE/WEBLAB", "skyforms:access")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodPost, "/v1/apps/forms/assignments", target),
		fiber.StatusCreated, fiber.MethodPost, "/apps/{clientId}/assignments")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodPost, "/v1/apps/forms/assignments", target),
		fiber.StatusOK, fiber.MethodPost, "/apps/{clientId}/assignments")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps/forms/assignments", ""),
		fiber.StatusOK, fiber.MethodGet, "/apps/{clientId}/assignments")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps/forms/audit", ""),
		fiber.StatusOK, fiber.MethodGet, "/apps/{clientId}/audit")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps/forms/targets?type=group&q=web", ""),
		fiber.StatusOK, fiber.MethodGet, "/apps/{clientId}/targets")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps/forms/targets?type=user&q=a", ""),
		fiber.StatusBadRequest, fiber.MethodGet, "/apps/{clientId}/targets")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodDelete, "/v1/apps/forms/assignments", target),
		fiber.StatusNoContent, fiber.MethodDelete, "/apps/{clientId}/assignments")
	wantDocumented(t, usersSampleCall(t, e.app, admin, fiber.MethodGet, "/v1/apps/nope/assignments", ""),
		fiber.StatusNotFound, fiber.MethodGet, "/apps/{clientId}/assignments")
}
