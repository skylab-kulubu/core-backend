package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	membersResolvePath = "/v1/members/resolve"
	membersYKPath      = "/v1/members/yk"
	membersSearchPath  = "/v1/members"
)

type clubMembersEnv struct {
	app    *fiber.App
	keys   *testauth.Bundle
	people map[string]uuid.UUID
}

// newClubMembersEnv is the app with a Member in WEBLAB, a YK member under
// /UYELER/YK, a disabled one in /YK, a person in no Group and a YK member
// core is erasing (a deletion request open). down makes
// Keycloak's Group reads fail; off leaves the question unconfigured.
func newClubMembersEnv(t *testing.T, down, off bool) clubMembersEnv {
	t.Helper()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	for _, g := range []identity.Group{
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		{ID: "g-uyeler-yk", Name: "YK", Path: "/UYELER/YK"},
		{ID: "g-yk", Name: "YK", Path: "/YK"},
	} {
		dir.PutGroup(g)
	}
	people := map[string]uuid.UUID{}
	for name, p := range map[string]struct {
		first, last, group string
	}{
		"member":   {"Ayşe", "Yılmaz", "g-weblab"},
		"yk":       {"Kağan", "Kıvanç", "g-uyeler-yk"},
		"disabled": {"Kapalı", "Hesap", "g-yk"},
		"outsider": {"Dış", "Kişi", ""},
		"erasing":  {"Silinen", "Kişi", "g-uyeler-yk"},
	} {
		id := uuid.New()
		people[name] = id
		dir.PutUser(identity.Person{ID: id, Email: name + "@example.test", FirstName: p.first, LastName: p.last})
		if p.group != "" {
			if err := dir.AddMember(context.Background(), p.group, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := dir.DisableUser(context.Background(), people["disabled"]); err != nil {
		t.Fatal(err)
	}
	users := user.NewMemoryStore()
	if _, _, err := users.Upsert(context.Background(), user.User{ID: people["member"], Email: "member@example.test",
		FirstName: "Ayşe", LastName: "Yılmaz", SchoolEmail: "ayse.yilmaz@std.yildiz.edu.tr"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := users.Upsert(context.Background(), user.User{ID: people["erasing"], Email: "erasing@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := users.RequestDeletion(context.Background(), people["erasing"], nil); err != nil {
		t.Fatal(err)
	}
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	var source identity.ClubMemberDirectory = dir
	if down {
		source = clubGroupsDown{dir}
	}
	if !off {
		deps.ClubMembers = identity.NewClubMembers(source, users, authz.DefaultPrivilegedRoots())
	}
	return clubMembersEnv{app: httpx.New(deps), keys: keys, people: people}
}

type clubGroupsDown struct{ *identity.Memory }

func (clubGroupsDown) GroupsForUser(context.Context, uuid.UUID) ([]identity.Group, error) {
	return nil, errors.New("identity: keycloak user groups failed with status 502")
}

func (clubGroupsDown) Members(context.Context, string) ([]identity.Person, error) {
	return nil, errors.New("identity: keycloak group members failed with status 502")
}

// skymailToken is a client-credentials token of SkyMail's service client
// holding core's roles.
func (e clubMembersEnv) skymailToken(t *testing.T, roles ...string) string {
	t.Helper()
	return e.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skymail-service", "client_id": "skymail-service",
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

func resolveBody(subs ...string) string {
	raw, _ := json.Marshal(map[string]any{"subs": subs})
	return string(raw)
}

// SkyMail's service account asks for several people at once and gets each,
// in the order asked: a Member, a YK member, a disabled YK member at the
// top root, a person in no Group (no names), an unknown subject and a YK
// member core is erasing (found, erasing, every flag false, no names). No
// address, no Group path.
func TestClubMembersResolveRoute(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	unknown := uuid.NewString()
	order := []string{env.people["yk"].String(), unknown, env.people["member"].String(), env.people["disabled"].String(), env.people["outsider"].String(), env.people["erasing"].String()}
	got := audienceCall(t, env.app, env.skymailToken(t, identity.ClubMembersRole), fiber.MethodPost, membersResolvePath, resolveBody(order...))
	if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	want := fmt.Sprintf(`{"results":[`+
		`{"sub":%q,"found":true,"erasing":false,"member":true,"yk":true,"enabled":true,"firstName":"Kağan","lastName":"Kıvanç"},`+
		`{"sub":%q,"found":false},`+
		`{"sub":%q,"found":true,"erasing":false,"member":true,"yk":false,"enabled":true,"firstName":"Ayşe","lastName":"Yılmaz"},`+
		`{"sub":%q,"found":true,"erasing":false,"member":false,"yk":true,"enabled":false,"firstName":"Kapalı","lastName":"Hesap"},`+
		`{"sub":%q,"found":true,"erasing":false,"member":false,"yk":false,"enabled":true},`+
		`{"sub":%q,"found":true,"erasing":true,"member":false,"yk":false,"enabled":false}]}`,
		order[0], order[1], order[2], order[3], order[4], order[5])
	if string(got.raw) != want {
		t.Fatalf("got  %s\nwant %s", got.raw, want)
	}
	for _, field := range []string{"@", "UYELER", "/YK", "email", "Silinen"} {
		if strings.Contains(string(got.raw), field) {
			t.Fatalf("%q in %s", field, got.raw)
		}
	}
}

// YK is listed by subject, page by page, until next is null; a disabled
// account is listed with enabled false; a Member outside YK and a YK member
// core is erasing are not.
func TestClubMembersYKRoute(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	token := env.skymailToken(t, identity.ClubMembersRole)
	type row struct {
		Sub       string `json:"sub"`
		FirstName string `json:"firstName"`
		LastName  string `json:"lastName"`
		Enabled   bool   `json:"enabled"`
	}
	var listed []row
	after := ""
	for pages := 0; pages < 5; pages++ {
		path := membersYKPath + "?limit=1"
		if after != "" {
			path += "&after=" + after
		}
		got := audienceCall(t, env.app, token, fiber.MethodGet, path, "")
		if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Fatalf("%d %s", got.status, got.raw)
		}
		var page struct {
			Members []row   `json:"members"`
			Next    *string `json:"next"`
		}
		if err := json.Unmarshal(got.raw, &page); err != nil || page.Members == nil || !strings.Contains(string(got.raw), `"next":`) {
			t.Fatalf("%v %s", err, got.raw)
		}
		listed = append(listed, page.Members...)
		if page.Next == nil {
			break
		}
		after = *page.Next
	}
	ykID, disabledID := env.people["yk"].String(), env.people["disabled"].String()
	wantRows := []row{{ykID, "Kağan", "Kıvanç", true}, {disabledID, "Kapalı", "Hesap", false}}
	if ykID > disabledID {
		wantRows[0], wantRows[1] = wantRows[1], wantRows[0]
	}
	if fmt.Sprint(listed) != fmt.Sprint(wantRows) {
		t.Fatalf("%+v, want %+v", listed, wantRows)
	}
	got := audienceCall(t, env.app, token, fiber.MethodGet, membersYKPath, "")
	if got.status != fiber.StatusOK || !strings.HasSuffix(string(got.raw), `"next":null}`) {
		t.Fatalf("default page: %d %s", got.status, got.raw)
	}
}

// Only a service account with members:read; a person's token is refused
// even with the role, another role is not enough, no token is 401. A bad
// question is 400 before anything is read; unconfigured is 503.
func TestClubMembersAuthorization(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	body := resolveBody(env.people["yk"].String())
	for name, c := range map[string]struct {
		token, code string
	}{
		"person": {groupToken(t, env.keys, env.people["yk"].String(), "/UYELER/YK"), "members_service_only"},
		"person with role": {env.keys.Token(t, jwt.MapClaims{
			"sub": env.people["yk"].String(), "azp": "skymail", "groups": []string{"/YK"},
			"resource_access": map[string]any{"core": map[string]any{"roles": []string{identity.ClubMembersRole}}},
		}), "members_service_only"},
		"service users:read": {env.skymailToken(t, "users:read", "audience:read"), "members_role_missing"},
		"service no role":    {env.skymailToken(t), "members_role_missing"},
	} {
		for _, call := range [][2]string{{fiber.MethodPost, membersResolvePath}, {fiber.MethodGet, membersYKPath}} {
			got := audienceCall(t, env.app, c.token, call[0], call[1], body)
			if got.status != fiber.StatusForbidden || !strings.Contains(string(got.raw), c.code) || strings.Contains(string(got.raw), "Kağan") {
				t.Fatalf("%s %s: %d %s", name, call[1], got.status, got.raw)
			}
		}
	}
	if got := audienceCall(t, env.app, "", fiber.MethodPost, membersResolvePath, body); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous: %d %s", got.status, got.raw)
	}
	token := env.skymailToken(t, identity.ClubMembersRole)
	one := env.people["yk"].String()
	tooMany := make([]string, identity.MaxClubMemberSubs+1)
	for i := range tooMany {
		tooMany[i] = uuid.NewString()
	}
	for name, b := range map[string]string{
		"no subs":     `{}`,
		"empty":       `{"subs":[]}`,
		"twice":       resolveBody(one, one),
		"upper case":  resolveBody(strings.ToUpper(one)),
		"not an id":   resolveBody("kagan"),
		"nil":         resolveBody(uuid.Nil.String()),
		"unknown key": `{"subs":["` + one + `"],"emails":[]}`,
		"too many":    resolveBody(tooMany...),
		"not json":    `subs`,
	} {
		got := audienceCall(t, env.app, token, fiber.MethodPost, membersResolvePath, b)
		if got.status != fiber.StatusBadRequest || !strings.Contains(string(got.raw), "members_invalid") {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=201", "?limit=x", "?limit=05", "?after=kagan", "?after=" + strings.ToUpper(one)} {
		got := audienceCall(t, env.app, token, fiber.MethodGet, membersYKPath+query, "")
		if got.status != fiber.StatusBadRequest || !strings.Contains(string(got.raw), "members_invalid") {
			t.Fatalf("%s: %d %s", query, got.status, got.raw)
		}
	}
	off := newClubMembersEnv(t, false, true)
	for _, call := range [][2]string{{fiber.MethodPost, membersResolvePath}, {fiber.MethodGet, membersYKPath}} {
		got := audienceCall(t, off.app, off.skymailToken(t, identity.ClubMembersRole), call[0], call[1], resolveBody(off.people["yk"].String()))
		if got.status != fiber.StatusServiceUnavailable || !strings.Contains(string(got.raw), "members_unavailable") {
			t.Fatalf("off %s: %d %s", call[1], got.status, got.raw)
		}
	}
}

// Keycloak that cannot be read is 503 with Retry-After, never a partial
// answer.
func TestClubMembersDirectoryDown(t *testing.T) {
	env := newClubMembersEnv(t, true, false)
	token := env.skymailToken(t, identity.ClubMembersRole)
	for _, call := range [][2]string{{fiber.MethodPost, membersResolvePath}, {fiber.MethodGet, membersYKPath}} {
		got := audienceCall(t, env.app, token, call[0], call[1], resolveBody(env.people["yk"].String(), env.people["member"].String()))
		if got.status != fiber.StatusServiceUnavailable || got.header.Get(fiber.HeaderRetryAfter) != "30" ||
			!strings.Contains(string(got.raw), "members_directory_unavailable") || strings.Contains(string(got.raw), "Kağan") {
			t.Fatalf("%s: %d %v %s", call[1], got.status, got.header, got.raw)
		}
	}
}

// Each service client has a budget for both routes together; past it the
// answer is 429 with Retry-After, and another client keeps its own.
func TestClubMembersRateLimit(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	token := env.skymailToken(t, identity.ClubMembersRole)
	body := resolveBody(env.people["member"].String())
	for i := 0; i < 60; i++ {
		path, method := membersResolvePath, fiber.MethodPost
		if i%2 == 1 {
			path, method = membersYKPath, fiber.MethodGet
		}
		if got := audienceCall(t, env.app, token, method, path, body); got.status != fiber.StatusOK {
			t.Fatalf("request %d: %d %s", i, got.status, got.raw)
		}
	}
	got := audienceCall(t, env.app, token, fiber.MethodGet, membersYKPath, "")
	if got.status != fiber.StatusTooManyRequests || got.header.Get(fiber.HeaderRetryAfter) == "" || !strings.Contains(string(got.raw), "members_rate_limited") {
		t.Fatalf("over budget: %d %v %s", got.status, got.header, got.raw)
	}
	other := env.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skymail-other", "client_id": "skymail-other",
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{identity.ClubMembersRole}}},
	})
	if got := audienceCall(t, env.app, other, fiber.MethodPost, membersResolvePath, body); got.status != fiber.StatusOK {
		t.Fatalf("another client: %d %s", got.status, got.raw)
	}
}

// The routes are public /v1 routes (ADR 0101): through the edge (a
// forwarding header) SkyMail's service account gets its answer as from
// inside, and the old /internal paths are gone.
func TestClubMembersThroughTheEdge(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	token := env.skymailToken(t, identity.ClubMembersRole)
	for _, call := range [][2]string{{fiber.MethodPost, membersResolvePath}, {fiber.MethodGet, membersYKPath}} {
		req := httptest.NewRequest(call[0], call[1], strings.NewReader(resolveBody(env.people["yk"].String())))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		resp, err := env.app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != fiber.StatusOK {
			t.Fatalf("%s: %d %s", call[1], resp.StatusCode, raw)
		}
	}
	for _, call := range [][2]string{{fiber.MethodPost, "/internal/v1/members:resolve"}, {fiber.MethodGet, "/internal/v1/members/yk"}} {
		if got := audienceCall(t, env.app, token, call[0], call[1], resolveBody(env.people["yk"].String())); got.status != fiber.StatusNotFound {
			t.Fatalf("old %s: %d %s", call[1], got.status, got.raw)
		}
	}
}

// clubLeakyPerson fails a person read with Keycloak's admin URL, subject
// and all, in the error.
type clubLeakyPerson struct{ *identity.Memory }

func (clubLeakyPerson) GetUser(_ context.Context, id uuid.UUID) (identity.Person, error) {
	return identity.Person{}, fmt.Errorf("502 Bad Gateway: GET https://kc.example.test/admin/realms/e-skylab/users/%s", id)
}

// A person read failing with the subject in Keycloak's error text is 503,
// and neither the answer nor the log names the subject.
func TestClubMembersFailureNamesNobody(t *testing.T) {
	keys := testauth.New(t)
	dir := identity.NewMemory()
	dir.PutGroup(identity.Group{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"})
	person := uuid.New()
	dir.PutUser(identity.Person{ID: person, FirstName: "Ad", LastName: "Soyad"})
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	deps.ClubMembers = identity.NewClubMembers(clubLeakyPerson{dir}, user.NewMemoryStore(), authz.DefaultPrivilegedRoots())
	env := clubMembersEnv{app: httpx.New(deps), keys: keys}

	token := env.skymailToken(t, identity.ClubMembersRole)
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	got := audienceCall(t, env.app, token, fiber.MethodPost, membersResolvePath, resolveBody(person.String()))
	log.SetOutput(previous)
	if got.status != fiber.StatusServiceUnavailable || !strings.Contains(string(got.raw), "members_directory_unavailable") {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if !strings.Contains(logged.String(), "club members:") {
		t.Fatalf("nothing logged: %q", logged.String())
	}
	for what, text := range map[string]string{"answer": string(got.raw), "log": logged.String()} {
		if strings.Contains(text, person.String()) {
			t.Fatalf("the %s names the subject: %s", what, text)
		}
	}
}

// A search by name answers the enabled Members it finds, typed with the
// Turkish letters or without, with the names, YK and the school e-mail
// masked, by family name; a person in no Group, a disabled YK member outside
// /UYELER and a person core is erasing are not found. Nothing else of a
// person: no e-mail, no Group path.
func TestClubMembersSearchRoute(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	token := env.skymailToken(t, identity.ClubMembersRole)
	for q, want := range map[string]string{
		"Ka%C4%9Fan":           fmt.Sprintf(`{"members":[{"sub":%q,"firstName":"Kağan","lastName":"Kıvanç","yk":true}]}`, env.people["yk"]),
		"ay%C5%9Fe+yilmaz":     fmt.Sprintf(`{"members":[{"sub":%q,"firstName":"Ayşe","lastName":"Yılmaz","yk":false,"schoolEmail":"a***@std.yildiz.edu.tr"}]}`, env.people["member"]),
		"ayse+YILMAZ":          fmt.Sprintf(`{"members":[{"sub":%q,"firstName":"Ayşe","lastName":"Yılmaz","yk":false,"schoolEmail":"a***@std.yildiz.edu.tr"}]}`, env.people["member"]),
		"Ki%C5%9Fi":            `{"members":[]}`,
		"Kapal%C4%B1&limit=20": `{"members":[]}`,
	} {
		got := audienceCall(t, env.app, token, fiber.MethodGet, membersSearchPath+"?q="+q, "")
		if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" || string(got.raw) != want {
			t.Fatalf("%s: %d %s, want %s", q, got.status, got.raw, want)
		}
		for _, field := range []string{"ayse.yilmaz", "example.test", "UYELER", "email"} {
			if strings.Contains(string(got.raw), field) {
				t.Fatalf("%q in %s", field, got.raw)
			}
		}
	}
}

// The search is the same application permission: a person's token is
// refused even with the role, another service role is not enough. A bad
// search is 400 with its bounds; unconfigured is 503, Keycloak down 503
// with Retry-After; it spends the same budget as the other two routes.
func TestClubMembersSearchRefusals(t *testing.T) {
	env := newClubMembersEnv(t, false, false)
	for name, c := range map[string]struct {
		token, code string
	}{
		"person": {groupToken(t, env.keys, env.people["yk"].String(), "/UYELER/YK"), "members_service_only"},
		"person with role": {env.keys.Token(t, jwt.MapClaims{
			"sub": env.people["yk"].String(), "azp": "skymail", "groups": []string{"/YK"},
			"resource_access": map[string]any{"core": map[string]any{"roles": []string{identity.ClubMembersRole}}},
		}), "members_service_only"},
		"service users:read": {env.skymailToken(t, "users:read"), "members_role_missing"},
	} {
		got := audienceCall(t, env.app, c.token, fiber.MethodGet, membersSearchPath+"?q=Ka%C4%9Fan", "")
		if got.status != fiber.StatusForbidden || !strings.Contains(string(got.raw), c.code) || strings.Contains(string(got.raw), "Kıvanç") {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if got := audienceCall(t, env.app, "", fiber.MethodGet, membersSearchPath+"?q=Ka%C4%9Fan", ""); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous: %d %s", got.status, got.raw)
	}
	token := env.skymailToken(t, identity.ClubMembersRole)
	for _, query := range []string{"", "?q=", "?q=a", "?q=a+b", "?q=" + strings.Repeat("ab+", 22), "?q=Ka%C4%9Fan&limit=0", "?q=Ka%C4%9Fan&limit=21", "?q=Ka%C4%9Fan&limit=x", "?q=Ka%C4%9Fan&limit=05"} {
		got := audienceCall(t, env.app, token, fiber.MethodGet, membersSearchPath+query, "")
		if got.status != fiber.StatusBadRequest || !strings.Contains(string(got.raw), "members_invalid") || !strings.Contains(string(got.raw), `"maxLimit":20`) {
			t.Fatalf("%s: %d %s", query, got.status, got.raw)
		}
	}
	off := newClubMembersEnv(t, false, true)
	if got := audienceCall(t, off.app, off.skymailToken(t, identity.ClubMembersRole), fiber.MethodGet, membersSearchPath+"?q=Ka%C4%9Fan", ""); got.status != fiber.StatusServiceUnavailable || !strings.Contains(string(got.raw), "members_unavailable") {
		t.Fatalf("off: %d %s", got.status, got.raw)
	}
	down := newClubMembersEnv(t, true, false)
	got := audienceCall(t, down.app, down.skymailToken(t, identity.ClubMembersRole), fiber.MethodGet, membersSearchPath+"?q=Ka%C4%9Fan", "")
	if got.status != fiber.StatusServiceUnavailable || got.header.Get(fiber.HeaderRetryAfter) != "30" || !strings.Contains(string(got.raw), "members_directory_unavailable") {
		t.Fatalf("down: %d %v %s", got.status, got.header, got.raw)
	}

	budget := newClubMembersEnv(t, false, false)
	token = budget.skymailToken(t, identity.ClubMembersRole)
	for i := 0; i < 60; i++ {
		path := membersYKPath
		if i%2 == 1 {
			path = membersSearchPath + "?q=Ka%C4%9Fan"
		}
		if got := audienceCall(t, budget.app, token, fiber.MethodGet, path, ""); got.status != fiber.StatusOK {
			t.Fatalf("request %d: %d %s", i, got.status, got.raw)
		}
	}
	if got := audienceCall(t, budget.app, token, fiber.MethodGet, membersSearchPath+"?q=Ka%C4%9Fan", ""); got.status != fiber.StatusTooManyRequests || !strings.Contains(string(got.raw), "members_rate_limited") {
		t.Fatalf("over budget: %d %s", got.status, got.raw)
	}
}
