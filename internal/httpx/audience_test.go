package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type audienceEnv struct {
	app      *fiber.App
	keys     *testauth.Bundle
	person   uuid.UUID
	audience *commpref.Audience
	// recipients is the recipient question over the same people, for the
	// audience to ask.
	recipients *commpref.Recipients
}

// newAudienceEnv is the app with a WEBLAB member; enabled false leaves the
// preferences (and so the audience) off.
func newAudienceEnv(t *testing.T, enabled bool) audienceEnv {
	t.Helper()
	keys := testauth.New(t)
	dir := identity.NewMemory()
	for _, g := range []identity.Group{
		{ID: "g-uyeler", Name: "UYELER", Path: "/UYELER"},
		{ID: "g-arge", Name: "ARGE", Path: "/UYELER/ARGE"},
		{ID: "g-weblab", Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"public_listing": "true"}},
	} {
		dir.PutGroup(g)
	}
	person := uuid.New()
	dir.PutUser(identity.Person{ID: person, Email: "uye@example.test", FirstName: "Ad", LastName: "Soyad"})
	if err := dir.AddMember(context.Background(), "g-weblab", person); err != nil {
		t.Fatal(err)
	}
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	config := commpref.Config{}
	if enabled {
		config = commpref.TestConfig(bytes.Repeat([]byte{7}, 32), "https://api.example.test")
	}
	prefs := commpref.NewService(config, commpref.NewMemoryStore(), dir, authz.DefaultPrivilegedRoots())
	deps.CommunicationPreferences = prefs
	deps.Audience = commpref.NewAudience(prefs, dir, user.NewMemoryStore(), false)
	return audienceEnv{app: httpx.New(deps), keys: keys, person: person, audience: deps.Audience,
		recipients: commpref.NewRecipients(prefs, dir, dir, user.NewMemoryStore(), commpref.DefaultYTUIdentityProvider)}
}

func (e audienceEnv) service(t *testing.T, roles ...string) string {
	t.Helper()
	return e.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skynotify", "client_id": "skynotify",
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

type audienceAnswer struct {
	status int
	header http.Header
	raw    []byte
}

func audienceCall(t *testing.T, app *fiber.App, token, method, path, body string) audienceAnswer {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return audienceAnswer{status: resp.StatusCode, header: resp.Header, raw: raw}
}

// The members without an account come to who asks for them alone, without an id
// or a link; neither the answer to who does not ask nor the log names one.
func TestAudienceRouteWithoutAccount(t *testing.T) {
	env := newAudienceEnv(t, true)
	season := uuid.New()
	year := &oneYear{season: season, today: true, accounts: []uuid.UUID{env.person}, addresses: []string{"elif@example.test"}}
	env.audience.SetYearMembership(year)
	env.recipients.SetYearMembership(year)
	env.audience.SetRecipients(env.recipients)
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	for body, notAsked := range map[string]int{
		`{"type":"members","newsKind":"haber"}`:                                           0,
		`{"type":"year_members","newsKind":"haber","seasonId":"` + season.String() + `"}`: 1,
	} {
		ask := func(query string) audienceAnswer {
			return audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve"+query, body)
		}
		var answer struct {
			Items   []map[string]any         `json:"items"`
			Counts  commpref.AudienceCounts  `json:"counts"`
			Skipped commpref.AudienceSkipped `json:"skipped"`
		}
		got := ask("?withoutAccount=true")
		if err := json.Unmarshal(got.raw, &answer); err != nil || got.status != fiber.StatusOK || len(answer.Items) != 2 ||
			answer.Counts != (commpref.AudienceCounts{Members: 1, WithoutAccount: 1, Total: 2}) || answer.Skipped.NoAccount != 0 {
			t.Fatalf("asked: %d %v %s", got.status, err, got.raw)
		}
		elif := answer.Items[slices.IndexFunc(answer.Items, func(i map[string]any) bool { return i["email"] == "elif@example.test" })]
		if elif["name"] != "Elif Hesapsız" || elif["reason"] != "2026–2027 yılı üyesi olduğun için" || elif["userId"] != nil || elif["unsubscribeUrl"] != nil {
			t.Errorf("without an account: %v", elif)
		}
		for _, query := range []string{"", "?withoutAccount=false"} {
			got := ask(query)
			answer.Items = nil
			if err := json.Unmarshal(got.raw, &answer); err != nil || got.status != fiber.StatusOK || len(answer.Items) != 1 || strings.Contains(string(got.raw), "elif") ||
				answer.Counts != (commpref.AudienceCounts{Members: 1, Total: 1}) || answer.Skipped.NoAccount != notAsked {
				t.Errorf("not asked (%q): %d %v %s", query, got.status, err, got.raw)
			}
		}
		// The records cannot be read now: whoever asked asks again.
		year.fail = errors.New("postgres is down")
		if got := ask("?withoutAccount=true"); got.status != fiber.StatusServiceUnavailable || got.header.Get("Retry-After") != "30" ||
			!strings.Contains(string(got.raw), `"code":"audience_year_members_unavailable"`) || strings.Contains(string(got.raw), "counts") {
			t.Errorf("unread: %d %v %s", got.status, got.header, got.raw)
		}
		year.fail = nil
		if got := ask("?withoutAccount=evet"); got.status != fiber.StatusBadRequest || !strings.Contains(string(got.raw), "audience_invalid") {
			t.Errorf("not a yes or no: %d %s", got.status, got.raw)
		}
	}
	// A person and a service without the role read none of it.
	for name, token := range map[string]string{"another service": env.service(t, "users:read"), "a person": env.keys.Token(t, jwt.MapClaims{
		"sub": env.person.String(), "resource_access": map[string]any{"core": map[string]any{"roles": []string{commpref.AudienceRole}}}})} {
		if got := audienceCall(t, env.app, token, fiber.MethodPost, "/v1/audiences/resolve?withoutAccount=true", `{"type":"members","newsKind":"haber"}`); got.status != fiber.StatusForbidden || strings.Contains(string(got.raw), "elif") {
			t.Errorf("%s: %d %s", name, got.status, got.raw)
		}
	}
	log.SetOutput(previous)
	if lines := logged.String(); !strings.Contains(lines, `"without_account":1`) || strings.Contains(lines, "@example.test") || strings.Contains(lines, "Elif") {
		t.Errorf("the log: %s", lines)
	}
}

const weblabDuyuru = `{"type":"teams","teams":["/UYELER/ARGE/WEBLAB"],"newsKind":"duyuru"}`

// The year's members as SkyNotify asks for them, and every refusal it reads:
// none answers with an audience.
func TestAudienceRouteYearMembers(t *testing.T) {
	env := newAudienceEnv(t, true)
	season, other := uuid.New(), uuid.New()
	ask := func(query, season string) audienceAnswer {
		return audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve"+query,
			`{"type":"year_members","newsKind":"duyuru"`+season+`}`)
	}
	of := func(id uuid.UUID) string { return `,"seasonId":"` + id.String() + `"` }
	refused := func(name string, got audienceAnswer, status int, code string) {
		t.Helper()
		if got.status != status || !strings.Contains(string(got.raw), `"code":"`+code+`"`) || strings.Contains(string(got.raw), "counts") {
			t.Errorf("%s: %d %s", name, got.status, got.raw)
		}
	}
	refused("off", ask("", of(season)), 503, "audience_year_members_off")
	year := &oneYear{season: season, today: true, accounts: []uuid.UUID{env.person}, addresses: []string{"elif@example.test"}}
	env.audience.SetYearMembership(year)

	got := ask("", of(season))
	var answer struct {
		Items   []commpref.Recipient     `json:"items"`
		Skipped commpref.AudienceSkipped `json:"skipped"`
		Year    map[string]string        `json:"year"`
	}
	if err := json.Unmarshal(got.raw, &answer); err != nil || got.status != fiber.StatusOK {
		t.Fatalf("%d %v %s", got.status, err, got.raw)
	}
	if len(answer.Items) != 1 || answer.Items[0].UserID != env.person || answer.Items[0].Reason != "2026–2027 yılı üyesi olduğun için" ||
		answer.Skipped.NoAccount != 1 || answer.Year["seasonId"] != season.String() || answer.Year["label"] != "2026–2027" {
		t.Fatalf("answer %s", got.raw)
	}
	if count := ask("?countOnly=true", ""); count.status != fiber.StatusOK || !strings.Contains(string(count.raw), season.String()) || !strings.Contains(string(count.raw), `"noAccount":1`) {
		t.Fatalf("count: %d %s", count.status, count.raw)
	}

	refused("no year named", ask("", ""), 400, "audience_invalid")
	refused("an empty one", ask("?countOnly=true", `,"seasonId":""`), 400, "audience_invalid")
	refused("the zero one", ask("?countOnly=true", of(uuid.Nil)), 400, "audience_invalid")
	refused("no id", ask("", `,"seasonId":"2026"`), 400, "audience_invalid")
	refused("teams too", ask("", of(season)+`,"teams":["/UYELER/ARGE/WEBLAB"]`), 400, "audience_invalid")
	refused("another year", ask("", of(other)), 409, "audience_year_changed")
	year.today = false
	refused("no year today", ask("", of(season)), 409, "audience_year_not_set")
	refused("no year today, a count", ask("?countOnly=true", ""), 409, "audience_year_not_set")

	members := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve", `{"type":"members","newsKind":"duyuru"}`)
	if members.status != fiber.StatusOK || strings.Contains(string(members.raw), `"year"`) || !strings.Contains(string(members.raw), "SKY LAB hesabın olduğu için") {
		t.Fatalf("members: %d %s", members.status, members.raw)
	}
}

// Only a service account holding audience:read may ask; a person's token is
// refused even with the role in it.
func TestAudienceRouteAuthorization(t *testing.T) {
	env := newAudienceEnv(t, true)
	personWithRole := env.keys.Token(t, jwt.MapClaims{
		"sub": env.person.String(), "azp": "admin", "groups": []string{"/YK"},
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{commpref.AudienceRole}}},
	})
	for name, c := range map[string]struct {
		token, code string
	}{
		"person":             {groupToken(t, env.keys, env.person.String(), "/UYELER/ARGE/WEBLAB"), "audience_service_only"},
		"person with role":   {personWithRole, "audience_service_only"},
		"service no role":    {env.service(t, "consent:audience:read"), "audience_role_missing"},
		"service other role": {env.service(t), "audience_role_missing"},
	} {
		got := audienceCall(t, env.app, c.token, fiber.MethodPost, "/v1/audiences/resolve", weblabDuyuru)
		if got.status != fiber.StatusForbidden || !strings.Contains(string(got.raw), c.code) || strings.Contains(string(got.raw), "uye@example.test") {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}

	got := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve", weblabDuyuru)
	if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatalf("skynotify: %d %s", got.status, got.raw)
	}
	var answer struct {
		Items   []commpref.Recipient     `json:"items"`
		Next    *string                  `json:"next"`
		Counts  commpref.AudienceCounts  `json:"counts"`
		Skipped commpref.AudienceSkipped `json:"skipped"`
	}
	if err := json.Unmarshal(got.raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Items) != 1 || answer.Next != nil || answer.Counts.Total != 1 || answer.Items[0].UserID != env.person ||
		answer.Items[0].Email != "uye@example.test" || answer.Items[0].Name != "Ad Soyad" ||
		!strings.HasPrefix(answer.Items[0].UnsubscribeURL, "https://api.example.test/v1/communication-preferences/unsubscribe?t=") ||
		!strings.Contains(string(got.raw), `"allowedChannels":["email"]`) {
		t.Fatalf("answer %s", got.raw)
	}

	count := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve?countOnly=true", weblabDuyuru)
	if count.status != fiber.StatusOK || strings.Contains(string(count.raw), "items") || strings.Contains(string(count.raw), "uye@") ||
		!strings.Contains(string(count.raw), `"total":1`) {
		t.Fatalf("countOnly: %d %s", count.status, count.raw)
	}
}

func TestAudienceRouteRefusals(t *testing.T) {
	env := newAudienceEnv(t, true)
	skynotify := env.service(t, commpref.AudienceRole)
	for _, c := range []struct {
		path, body, code string
		status           int
	}{
		{"/v1/audiences/resolve", `{"type":"teams","teams":["/UYELER/ARGE/YOK"],"newsKind":"duyuru"}`, "audience_team_unknown", fiber.StatusBadRequest},
		{"/v1/audiences/resolve", `{"type":"teams","teams":["g-weblab"],"newsKind":"duyuru","visibility":"uyeler"}`, "audience_visibility_not_enabled", fiber.StatusBadRequest},
		{"/v1/audiences/resolve", `{"type":"teams","teams":["g-weblab"],"newsKind":"duyuru","extra":1}`, "audience_invalid", fiber.StatusBadRequest},
		{"/v1/audiences/resolve", `{"type":"members","newsKind":"bulten"}`, "audience_invalid", fiber.StatusBadRequest},
		{"/v1/audiences/resolve?limit=501", weblabDuyuru, "audience_invalid", fiber.StatusBadRequest},
		{"/v1/audiences/resolve?after=nope", weblabDuyuru, "audience_invalid", fiber.StatusBadRequest},
		{"/v1/audiences/resolve?countOnly=yes", weblabDuyuru, "audience_invalid", fiber.StatusBadRequest},
	} {
		got := audienceCall(t, env.app, skynotify, fiber.MethodPost, c.path, c.body)
		if got.status != c.status || !strings.Contains(string(got.raw), c.code) {
			t.Fatalf("%s %s: %d %s", c.path, c.body, got.status, got.raw)
		}
	}
	off := newAudienceEnv(t, false)
	got := audienceCall(t, off.app, off.service(t, commpref.AudienceRole), fiber.MethodPost, "/v1/audiences/resolve", weblabDuyuru)
	if got.status != fiber.StatusServiceUnavailable || !strings.Contains(string(got.raw), "audience_unavailable") {
		t.Fatalf("off: %d %s", got.status, got.raw)
	}
}
