package httpx_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
)

type prefEnv struct {
	app    *fiber.App
	keys   *testauth.Bundle
	store  *commpref.MemoryStore
	svc    *commpref.Service
	person uuid.UUID
}

// newPrefEnv is the app with a WEBLAB member on a small team tree: WEBLAB
// (public) with FRONT, AIRLAB (public), GIZLI (hidden). enabled false leaves
// the preferences off (no key).
func newPrefEnv(t *testing.T, enabled bool) prefEnv {
	t.Helper()
	if !enabled {
		return newPrefEnvWith(t, nil)
	}
	config := commpref.TestConfig(bytes.Repeat([]byte{5}, 32), "https://api.example.test")
	return newPrefEnvWith(t, &config)
}

// newPrefEnvWith is newPrefEnv with the preferences of config; nil leaves
// them off.
func newPrefEnvWith(t *testing.T, config *commpref.Config) prefEnv {
	t.Helper()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	public := map[string]string{"public_listing": "true"}
	for _, g := range []identity.Group{
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-arge", Name: "ARGE", Path: "/UYELER/ARGE"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: public},
		{ID: "g-front", Name: "FRONT", Path: "/UYELER/ARGE/WEBLAB/FRONT"},
		{ID: "g-airlab", Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB", Attributes: public},
		{ID: "g-gizli", Name: "GIZLI", Path: "/UYELER/ARGE/GIZLI"},
	} {
		dir.PutGroup(g)
	}
	person := uuid.New()
	dir.PutUser(identity.Person{ID: person, Email: "uye@example.test"})
	if err := dir.AddMember(context.Background(), "g-weblab", person); err != nil {
		t.Fatal(err)
	}
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	env := prefEnv{keys: keys, store: commpref.NewMemoryStore(), person: person}
	if config != nil {
		env.svc = commpref.NewService(*config, env.store, dir, authz.DefaultPrivilegedRoots())
		deps.CommunicationPreferences = env.svc
	}
	env.app = httpx.New(deps)
	return env
}

func (e prefEnv) token(t *testing.T) string {
	t.Helper()
	return groupToken(t, e.keys, e.person.String(), "/UYELER/ARGE/WEBLAB")
}

func (e prefEnv) link(t *testing.T, cats ...commpref.Category) string {
	t.Helper()
	link, err := e.svc.UnsubscribeURL(e.person, commpref.ChannelEmail, cats)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	return u.RequestURI()
}

func (e prefEnv) send(t *testing.T, req *http.Request) rawAnswer {
	t.Helper()
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return rawAnswer{status: resp.StatusCode, header: resp.Header, body: string(raw)}
}

func (e prefEnv) explicit(t *testing.T) commpref.Explicit {
	t.Helper()
	rows, err := e.store.List(context.Background(), e.person)
	if err != nil {
		t.Fatal(err)
	}
	return commpref.ExplicitOf(rows, commpref.ChannelEmail)
}

func publicPage(t *testing.T, a rawAnswer) {
	t.Helper()
	if a.header.Get("Cache-Control") != "no-store" || a.header.Get("Set-Cookie") != "" || a.header.Get("Location") != "" ||
		a.header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers %v", a.header)
	}
}

func TestCommunicationPreferencesOffAnswer503(t *testing.T) {
	e := newPrefEnv(t, false)
	for _, tc := range []struct{ method, body string }{{fiber.MethodGet, ""}, {fiber.MethodPut, `{"items":[{"category":"all","channel":"email","enabled":false}]}`}} {
		got := sendJSON(t, e.app, e.token(t), tc.method, "/v1/users/me/communication-preferences", tc.body)
		if got.status != fiber.StatusServiceUnavailable || got.body["code"] != "communication_preferences_unavailable" {
			t.Fatalf("%s: %d %v", tc.method, got.status, got.body)
		}
	}
	page := e.send(t, httptest.NewRequest(fiber.MethodGet, commpref.UnsubscribePath+"?t=abc", nil))
	if page.status != fiber.StatusServiceUnavailable {
		t.Fatalf("page %d", page.status)
	}
	publicPage(t, page)
	req := httptest.NewRequest(fiber.MethodPost, commpref.UnsubscribePath+"?t=abc", strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := e.send(t, req); got.status != fiber.StatusServiceUnavailable || got.body != "unavailable" || got.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("one-click %d %q", got.status, got.body)
	}
}

func TestCommunicationPreferencesScreenAndChanges(t *testing.T) {
	e := newPrefEnv(t, true)
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me/communication-preferences", nil)
	req.Header.Set("Authorization", "Bearer "+e.token(t))
	got := e.send(t, req)
	if got.status != fiber.StatusOK || got.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("screen %d %s", got.status, got.body)
	}
	var screen commpref.Screen
	if err := json.Unmarshal([]byte(got.body), &screen); err != nil {
		t.Fatal(err)
	}
	if !screen.Master[commpref.ChannelEmail].Effective || !screen.Club.Duyuru[commpref.ChannelEmail].Effective || len(screen.Teams) != 1 || screen.Teams[0].GroupID != "g-weblab" ||
		len(screen.Teams[0].Children) != 1 || len(screen.Followable) != 1 || screen.Followable[0].GroupID != "g-airlab" {
		t.Fatalf("screen %s", got.body)
	}

	put := sendJSON(t, e.app, e.token(t), fiber.MethodPut, "/v1/users/me/communication-preferences",
		`{"items":[{"category":"team:g-airlab:duyuru","channel":"email","enabled":true},{"category":"team:g-front:haber","channel":"email","enabled":false},{"category":"club:haber","channel":"email","enabled":null}]}`)
	if put.status != fiber.StatusOK {
		t.Fatalf("put %d %v", put.status, put.body)
	}
	if following, _ := put.body["following"].([]any); len(following) != 1 {
		t.Fatalf("following %v", put.body["following"])
	}
	if ex := e.explicit(t); len(ex) != 2 || !ex[commpref.Team("g-airlab", commpref.KindAnnouncement)] || ex[commpref.Team("g-front", commpref.KindNews)] {
		t.Fatalf("explicit %v", ex)
	}

	for body, code := range map[string]string{
		`{"items":[]}`: "communication_preference_invalid",
		`{"items":[{"category":"club:haber","channel":"email"}]}`:                        "communication_preference_invalid",
		`{"items":[{"category":"club:haber","channel":"email","enabled":"no"}]}`:         "communication_preference_invalid",
		`{"items":[{"category":"club:haber","enabled":false}]}`:                          "communication_preference_invalid",
		`{"items":[{"category":"club:haber","channel":"push","enabled":false}]}`:         "communication_preference_invalid",
		`{"items":[{"category":"kulup:haber","channel":"email","enabled":false}]}`:       "communication_preference_invalid",
		`{"items":[{"category":"all","channel":"email","enabled":false}],"x":1}`:         "communication_preference_invalid",
		`{"items":[{"category":"team:g-gizli:haber","channel":"email","enabled":true}]}`: "communication_preference_team_unknown",
		`{"items":[{"category":"team:g-arge:haber","channel":"email","enabled":true}]}`:  "communication_preference_team_unknown",
		// A hidden team answers as one that does not exist, off too.
		`{"items":[{"category":"team:g-gizli:haber","channel":"email","enabled":false}]}`: "communication_preference_team_unknown",
		`{"items":[{"category":"team:nope:haber","channel":"email","enabled":false}]}`:    "communication_preference_team_unknown",
	} {
		if got := sendJSON(t, e.app, e.token(t), fiber.MethodPut, "/v1/users/me/communication-preferences", body); got.status != fiber.StatusBadRequest || got.body["code"] != code {
			t.Fatalf("%s: %d %v", body, got.status, got.body)
		}
	}

	service := e.keys.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "skynotify", "client_id": "skynotify"})
	if got := sendJSON(t, e.app, service, fiber.MethodGet, "/v1/users/me/communication-preferences", ""); got.status != fiber.StatusForbidden || got.body["code"] != "communication_preference_person_only" {
		t.Fatalf("service account %d %v", got.status, got.body)
	}
	if got := sendJSON(t, e.app, "", fiber.MethodGet, "/v1/users/me/communication-preferences", ""); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous %d", got.status)
	}
}

// The link: GET names the categories and changes nothing; the one-click
// POST turns off exactly the link's categories and answers 200 without a
// redirect, again on a repeat; the page's buttons reach further.
func TestUnsubscribeLinkRoutes(t *testing.T) {
	e := newPrefEnv(t, true)
	target := e.link(t, commpref.Team("g-weblab", commpref.KindAnnouncement), commpref.Team("g-airlab", commpref.KindNews))

	page := e.send(t, httptest.NewRequest(fiber.MethodGet, target, nil))
	if page.status != fiber.StatusOK || !strings.Contains(page.body, "WEBLAB · Duyurular") || !strings.Contains(page.body, "AIRLAB · Haberler") ||
		!strings.Contains(page.body, `name="kapsam" value="all"`) ||
		!strings.Contains(page.body, `href="https://my.yildizskylab.com?kanal=email&amp;kategori=team%3Ag-airlab%3Ahaber"`) {
		t.Fatalf("page %d %s", page.status, page.body)
	}
	publicPage(t, page)
	if ex := e.explicit(t); len(ex) != 0 {
		t.Fatalf("GET wrote %v", ex)
	}

	for range 2 {
		req := httptest.NewRequest(fiber.MethodPost, target, strings.NewReader("List-Unsubscribe=One-Click"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		got := e.send(t, req)
		if got.status != fiber.StatusOK || got.body != "ok" || got.header.Get("Location") != "" || got.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("one-click %d %q %v", got.status, got.body, got.header)
		}
		ex := e.explicit(t)
		if len(ex) != 2 || ex[commpref.Team("g-weblab", commpref.KindAnnouncement)] || ex[commpref.Team("g-airlab", commpref.KindNews)] {
			t.Fatalf("explicit %v", ex)
		}
	}

	// A one-click body that also names a wider reach still turns off only
	// the link's categories.
	req := httptest.NewRequest(fiber.MethodPost, target, strings.NewReader("List-Unsubscribe=One-Click&kapsam=all"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := e.send(t, req); got.status != fiber.StatusOK || got.body != "ok" {
		t.Fatalf("one-click with kapsam %d %q", got.status, got.body)
	}
	if ex := e.explicit(t); len(ex) != 2 {
		t.Fatalf("one-click with kapsam reached further: %v", ex)
	}

	// Multipart, as RFC 8058 allows.
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("List-Unsubscribe", "One-Click")
	_ = w.Close()
	req = httptest.NewRequest(fiber.MethodPost, target, &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if got := e.send(t, req); got.status != fiber.StatusOK || got.body != "ok" {
		t.Fatalf("multipart %d %q", got.status, got.body)
	}

	// The page's button posts the token in the form.
	token := strings.TrimPrefix(target, commpref.UnsubscribePath+"?t=")
	token, _ = url.QueryUnescape(token)
	form := url.Values{"t": {token}, "kapsam": {"sources"}}
	req = httptest.NewRequest(fiber.MethodPost, commpref.UnsubscribePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	got := e.send(t, req)
	if got.status != fiber.StatusOK || !strings.Contains(got.body, "kaydedildi") {
		t.Fatalf("sources %d %s", got.status, got.body)
	}
	publicPage(t, got)
	if ex := e.explicit(t); len(ex) != 4 || ex[commpref.Team("g-airlab", commpref.KindAnnouncement)] {
		t.Fatalf("sources %v", ex)
	}
	form.Set("kapsam", "all")
	req = httptest.NewRequest(fiber.MethodPost, commpref.UnsubscribePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := e.send(t, req); got.status != fiber.StatusOK {
		t.Fatalf("all %d", got.status)
	}
	if ex := e.explicit(t); ex[commpref.Master()] {
		t.Fatalf("master %v", ex)
	} else if _, ok := ex[commpref.Master()]; !ok {
		t.Fatalf("no master row %v", ex)
	}
	form.Set("kapsam", "everything")
	req = httptest.NewRequest(fiber.MethodPost, commpref.UnsubscribePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := e.send(t, req); got.status != fiber.StatusBadRequest {
		t.Fatalf("unknown reach %d", got.status)
	}
}

// A changed token is 400 on the page and on one-click, and writes nothing.
func TestUnsubscribeLinkRefusesAChangedToken(t *testing.T) {
	e := newPrefEnv(t, true)
	target := e.link(t, commpref.Club(commpref.KindAnnouncement))
	// A character in the middle of the token: a whole byte of the MAC or
	// the payload, never padding bits.
	at := len(target) - 10
	swap := map[bool]string{true: "B", false: "A"}[target[at] == 'A']
	changed := target[:at] + swap + target[at+1:]
	page := e.send(t, httptest.NewRequest(fiber.MethodGet, changed, nil))
	if page.status != fiber.StatusBadRequest {
		t.Fatalf("page %d", page.status)
	}
	publicPage(t, page)
	req := httptest.NewRequest(fiber.MethodPost, changed, strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := e.send(t, req); got.status != fiber.StatusBadRequest || got.body != "invalid link" {
		t.Fatalf("one-click %d %q", got.status, got.body)
	}
	if ex := e.explicit(t); len(ex) != 0 {
		t.Fatalf("wrote %v", ex)
	}
}

// The key ring: after a planned new version a link of
// the old one still answers, and after a leak the removed version's link is
// 400 on the page and on one-click, and writes nothing.
func TestUnsubscribeLinkAcrossKeyVersions(t *testing.T) {
	key := func(b byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }
	ring := func(values map[string]string) *commpref.Config {
		values["PUBLIC_API_ORIGIN"] = "https://api.example.test"
		config, err := commpref.ConfigFromEnv(func(name string) string { return values[name] })
		if err != nil {
			t.Fatal(err)
		}
		return &config
	}
	before := newPrefEnvWith(t, ring(map[string]string{commpref.KeyEnv: key(5)}))
	mailed := before.link(t, commpref.Club(commpref.KindAnnouncement))

	planned := newPrefEnvWith(t, ring(map[string]string{commpref.KeyEnv: key(5), commpref.KeyVersionEnvPrefix + "2": key(6), commpref.CurrentKeyEnv: "2"}))
	planned.person = before.person
	if page := planned.send(t, httptest.NewRequest(fiber.MethodGet, mailed, nil)); page.status != fiber.StatusOK {
		t.Fatalf("an old link after a planned version: %d", page.status)
	}
	fresh := planned.link(t, commpref.Club(commpref.KindAnnouncement))

	leaked := newPrefEnvWith(t, ring(map[string]string{commpref.KeyVersionEnvPrefix + "2": key(6), commpref.KeyVersionEnvPrefix + "3": key(7), commpref.CurrentKeyEnv: "3"}))
	if page := leaked.send(t, httptest.NewRequest(fiber.MethodGet, fresh, nil)); page.status != fiber.StatusOK {
		t.Fatalf("a version 2 link after version 1 leaked: %d", page.status)
	}
	page := leaked.send(t, httptest.NewRequest(fiber.MethodGet, mailed, nil))
	if page.status != fiber.StatusBadRequest {
		t.Fatalf("a link of the removed version: page %d", page.status)
	}
	publicPage(t, page)
	req := httptest.NewRequest(fiber.MethodPost, mailed, strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := leaked.send(t, req); got.status != fiber.StatusBadRequest || got.body != "invalid link" {
		t.Fatalf("a link of the removed version: one-click %d %q", got.status, got.body)
	}
	leaked.person = before.person
	if ex := leaked.explicit(t); len(ex) != 0 {
		t.Fatalf("wrote %v", ex)
	}
}

// Only a Member follows: someone in no /UYELER Group (a guest,
// a Place user, a former Member) cannot turn a team on, is offered no team
// to follow, and may still turn one off or forget a choice. A hidden or
// unknown team still answers as unknown first.
func TestCommunicationPreferencesFollowIsMembersOnly(t *testing.T) {
	e := newPrefEnv(t, true)
	outsider := groupToken(t, e.keys, uuid.NewString())
	put := func(body string) jsonResponse {
		return sendJSON(t, e.app, outsider, fiber.MethodPut, "/v1/users/me/communication-preferences", body)
	}
	if got := put(`{"items":[{"category":"team:g-airlab:duyuru","channel":"email","enabled":true}]}`); got.status != fiber.StatusForbidden || got.body["code"] != "communication_preference_follow_members_only" {
		t.Fatalf("follow %d %v", got.status, got.body)
	}
	if got := put(`{"items":[{"category":"team:g-gizli:duyuru","channel":"email","enabled":true}]}`); got.status != fiber.StatusBadRequest || got.body["code"] != "communication_preference_team_unknown" {
		t.Fatalf("hidden %d %v", got.status, got.body)
	}
	for _, body := range []string{
		`{"items":[{"category":"team:g-airlab:duyuru","channel":"email","enabled":false}]}`,
		`{"items":[{"category":"team:g-airlab:duyuru","channel":"email","enabled":null}]}`,
	} {
		got := put(body)
		if got.status != fiber.StatusOK {
			t.Fatalf("%s: %d %v", body, got.status, got.body)
		}
		if followable, _ := got.body["followable"].([]any); len(followable) != 0 {
			t.Fatalf("followable offered to someone who is no Member: %v", got.body["followable"])
		}
	}
	// A Member follows as before.
	if got := sendJSON(t, e.app, e.token(t), fiber.MethodPut, "/v1/users/me/communication-preferences",
		`{"items":[{"category":"team:g-airlab:duyuru","channel":"email","enabled":true}]}`); got.status != fiber.StatusOK {
		t.Fatalf("member %d %v", got.status, got.body)
	}
}

// The Event notifications over HTTP: turned off, shown, forgotten; a
// category on a channel it does not have is 400.
func TestEventNotificationPreferences(t *testing.T) {
	e := newPrefEnv(t, true)
	const path = "/v1/users/me/communication-preferences"
	cell := func(body map[string]any, keys ...string) map[string]any {
		t.Helper()
		for _, key := range keys {
			body, _ = body[key].(map[string]any)
		}
		return body
	}
	put := sendJSON(t, e.app, e.token(t), fiber.MethodPut, path,
		`{"items":[{"category":"event:messages","channel":"push","enabled":false},{"category":"event:updates","channel":"push","enabled":false}]}`)
	if put.status != fiber.StatusOK {
		t.Fatalf("put %d %v", put.status, put.body)
	}
	if cell(put.body, "events", "messages", "push")["effective"] != false || cell(put.body, "events", "messages", "email")["effective"] != true ||
		cell(put.body, "events", "updates", "push")["explicit"] != false || cell(put.body, "events", "reminders", "push")["effective"] != true ||
		cell(put.body, "master", "push")["effective"] != true || cell(put.body, "master", "email")["effective"] != true {
		t.Fatalf("screen %v", put.body)
	}
	put = sendJSON(t, e.app, e.token(t), fiber.MethodPut, path, `{"items":[{"category":"event:updates","channel":"push","enabled":null},{"category":"all","channel":"push","enabled":false}]}`)
	if put.status != fiber.StatusOK || cell(put.body, "events", "updates", "push")["enabled"] != true || cell(put.body, "events", "updates", "push")["effective"] != false {
		t.Fatalf("push off %d %v", put.status, put.body)
	}
	for _, item := range []string{
		`{"category":"event:updates","channel":"email","enabled":false}`,
		`{"category":"event:reminders","channel":"email","enabled":false}`,
		`{"category":"event:messages","channel":"inbox","enabled":false}`,
		`{"category":"event:haber","channel":"push","enabled":false}`,
		`{"category":"team:g-weblab:haber","channel":"push","enabled":false}`,
	} {
		got := sendJSON(t, e.app, e.token(t), fiber.MethodPut, path, `{"items":[`+item+`]}`)
		if got.status != fiber.StatusBadRequest || got.body["code"] != "communication_preference_invalid" {
			t.Errorf("%s: %d %v", item, got.status, got.body)
		}
	}
}

// A Team's work is one more switch on the Team's row, e-mail alone, for the
// Team's own people.
func TestTeamWorkPreference(t *testing.T) {
	e := newPrefEnv(t, true)
	const path = "/v1/users/me/communication-preferences"
	put := e.send(t, jsonRequest(e.token(t), path, `{"items":[{"category":"team:g-weblab:calisma","channel":"email","enabled":false}]}`))
	var screen commpref.Screen
	if err := json.Unmarshal([]byte(put.body), &screen); err != nil || put.status != fiber.StatusOK || len(screen.Teams) != 1 {
		t.Fatalf("put %d %s", put.status, put.body)
	}
	row := screen.Teams[0]
	if c := row.Kinds.Calisma[commpref.ChannelEmail]; row.GroupID != "g-weblab" || c.Effective || c.Explicit == nil ||
		!row.Kinds.Duyuru[commpref.ChannelEmail].Effective || strings.Count(put.body, `"calisma"`) != 1 {
		t.Fatalf("screen %s", put.body)
	}
	for category, code := range map[string]string{
		`"team:g-airlab:calisma","channel":"email"`: "communication_preference_team_unknown",
		`"team:g-front:calisma","channel":"email"`:  "communication_preference_team_unknown",
		`"team:g-weblab:calisma","channel":"push"`:  "communication_preference_invalid",
		`"club:calisma","channel":"email"`:          "communication_preference_invalid",
	} {
		got := sendJSON(t, e.app, e.token(t), fiber.MethodPut, path, `{"items":[{"category":`+category+`,"enabled":true}]}`)
		if got.status != fiber.StatusBadRequest || got.body["code"] != code {
			t.Errorf("%s: %d %v", category, got.status, got.body)
		}
	}
}

func jsonRequest(token, path, body string) *http.Request {
	req := httptest.NewRequest(fiber.MethodPut, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}
