package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const recipientsResolvePath = "/v1/audiences/recipients/resolve"

// downAddresses is a Keycloak whose user reads fail.
type downAddresses struct{}

func (downAddresses) AddressHoldersPage(context.Context, int, int) (identity.AddressHolderPage, error) {
	return identity.AddressHolderPage{}, errors.New("identity: address directory read failed with status 502")
}

func (downAddresses) IdentityProviderLinkedPage(context.Context, string, int, int) (identity.LinkedPage, error) {
	return identity.LinkedPage{}, errors.New("identity: identity provider link read failed with status 502")
}

type recipientsEnv struct {
	app    *fiber.App
	keys   *testauth.Bundle
	dir    *identity.Memory
	person uuid.UUID
	prefs  *commpref.Service
	// recipients is the question itself, to turn the year on in.
	recipients *commpref.Recipients
}

// newRecipientsEnv is the app with one person in WEBLAB, uye@example.test
// (verified), whose School e-mail okul@std.yildiz.edu.tr is linked to YTÜ.
// keyed false leaves the preferences off; down makes Keycloak's user
// reads fail.
func newRecipientsEnv(t *testing.T, keyed, down bool) recipientsEnv {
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
	dir.PutUser(identity.Person{ID: person, Email: "uye@example.test", SchoolEmail: "Okul@STD.yildiz.edu.tr", FirstName: "Ad", LastName: "Soyad"})
	dir.LinkIdentityProvider(commpref.DefaultYTUIdentityProvider, person)
	if err := dir.AddMember(context.Background(), "g-weblab", person); err != nil {
		t.Fatal(err)
	}
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	config := commpref.Config{}
	if keyed {
		config = commpref.TestConfig(bytes.Repeat([]byte{7}, 32), "https://api.example.test")
	}
	prefs := commpref.NewService(config, commpref.NewMemoryStore(), dir, authz.DefaultPrivilegedRoots())
	deps.CommunicationPreferences = prefs
	var addresses commpref.AddressDirectory = dir
	if down {
		addresses = downAddresses{}
	}
	deps.Recipients = commpref.NewRecipients(prefs, addresses, dir, user.NewMemoryStore(), commpref.DefaultYTUIdentityProvider)
	return recipientsEnv{app: httpx.New(deps), keys: keys, dir: dir, person: person, prefs: prefs, recipients: deps.Recipients}
}

func (e recipientsEnv) service(t *testing.T, roles ...string) string {
	t.Helper()
	return e.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": "skynotify", "client_id": "skynotify",
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

// SkyNotify's question as its client sends it: one
// answer per recipient in the order asked, "reason": null for an allowed
// person, "matched" and "yearMember" alone for an address without an account.
func TestRecipientsResolveRoute(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	body := fmt.Sprintf(`{"channel":"email","category":"team:g-weblab:duyuru","recipients":[{"email":"dis@example.com"},{"email":" OKUL@std.yildiz.edu.tr"},{"sub":%q}]}`, env.person)
	got := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath, body)
	if got.status != fiber.StatusOK || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	var answer struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(got.raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Results) != 3 || len(answer.Results[0]) != 2 || answer.Results[0]["matched"] != false || answer.Results[0]["yearMember"] != false {
		t.Fatalf("answer %s", got.raw)
	}
	for _, r := range answer.Results[1:] {
		link, _ := r["unsubscribeUrl"].(string)
		if r["matched"] != true || r["sub"] != env.person.String() || r["member"] != true || r["allowed"] != true || r["reason"] != nil ||
			!strings.HasPrefix(link, "https://api.example.test/v1/communication-preferences/unsubscribe?t=") {
			t.Fatalf("answer %s", got.raw)
		}
		if _, ok := r["reason"]; !ok {
			t.Fatalf("no reason field: %s", got.raw)
		}
	}
	// Neither is asked by the account's Primary e-mail: the field is left out.
	if strings.Contains(string(got.raw), `"primary"`) {
		t.Fatalf("primary: %s", got.raw)
	}
	// The link closes the category: the next answer is opted_out, without
	// a link.
	link := answer.Results[1]["unsubscribeUrl"].(string)
	token := link[strings.Index(link, "?t=")+3:]
	req := httptest.NewRequest(fiber.MethodPost, "/v1/communication-preferences/unsubscribe?t="+token, strings.NewReader("List-Unsubscribe=One-Click"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := env.app.Test(req, fiber.TestConfig{Timeout: 0}); err != nil || resp.StatusCode >= 300 {
		t.Fatalf("unsubscribe: %v %v", resp, err)
	}
	again := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
		fmt.Sprintf(`{"channel":"email","category":"team:g-weblab:duyuru","recipients":[{"sub":%q}]}`, env.person))
	if again.status != fiber.StatusOK || !strings.Contains(string(again.raw), `"reason":"opted_out"`) || strings.Contains(string(again.raw), "unsubscribeUrl") {
		t.Fatalf("again: %d %s", again.status, again.raw)
	}
	other := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
		fmt.Sprintf(`{"channel":"email","category":"team:g-weblab:haber","recipients":[{"sub":%q}]}`, env.person))
	if other.status != fiber.StatusOK || !strings.Contains(string(other.raw), `"allowed":true`) || strings.Contains(string(other.raw), "turnedOnAt") {
		t.Fatalf("haber: %d %s", other.status, other.raw)
	}
	// Turned on by the person themselves: the answer says when.
	on := true
	if _, err := env.prefs.Update(context.Background(), env.person, []commpref.Change{{Channel: commpref.ChannelEmail, Category: commpref.Team("g-weblab", commpref.KindNews), Enabled: &on}}); err != nil {
		t.Fatal(err)
	}
	turned := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
		`{"channel":"email","category":"team:g-weblab:haber","recipients":[{"email":"okul@std.yildiz.edu.tr"}]}`)
	var said struct {
		Results []struct {
			TurnedOnAt time.Time `json:"turnedOnAt"`
		} `json:"results"`
	}
	if err := json.Unmarshal(turned.raw, &said); err != nil || len(said.Results) != 1 || time.Since(said.Results[0].TurnedOnAt).Abs() > time.Minute {
		t.Fatalf("turned on: %d %s", turned.status, turned.raw)
	}
	// The Primary e-mail is said to be it.
	primary := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
		`{"channel":"email","category":"team:g-weblab:haber","recipients":[{"email":"Uye@example.test"}]}`)
	if primary.status != fiber.StatusOK || !strings.Contains(string(primary.raw), `"primary":true`) {
		t.Fatalf("primary: %d %s", primary.status, primary.raw)
	}
	// The old internal path is no route.
	if old := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, "/internal/v1/audiences/recipients:resolve", body); old.status != fiber.StatusNotFound {
		t.Fatalf("old path: %d %s", old.status, old.raw)
	}
}

// A push that waited in SkyNotify's queue is asked about by the Event
// notification's own category: the answer has no unsubscribe link, and the
// person's switch closes it.
func TestRecipientsResolveEventPush(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	ask := func(category string) string {
		t.Helper()
		got := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
			fmt.Sprintf(`{"channel":"push","category":%q,"recipients":[{"sub":%q}]}`, category, env.person))
		if got.status != fiber.StatusOK {
			t.Fatalf("%s: %d %s", category, got.status, got.raw)
		}
		return string(got.raw)
	}
	allowed := fmt.Sprintf(`{"results":[{"matched":true,"sub":%q,"member":true,"yearMember":false,"allowed":true,"reason":null}]}`, env.person)
	for _, category := range []string{"event:updates", "event:reminders", "event:messages"} {
		if got := ask(category); got != allowed {
			t.Errorf("%s: %s", category, got)
		}
	}
	off := false
	if _, err := env.prefs.Update(context.Background(), env.person, []commpref.Change{
		{Channel: commpref.ChannelPush, Category: commpref.Event(commpref.KindMessages), Enabled: &off},
	}); err != nil {
		t.Fatal(err)
	}
	if got := ask("event:messages"); !strings.Contains(got, `"allowed":false,"reason":"opted_out"`) {
		t.Errorf("turned off: %s", got)
	}
	if got := ask("event:updates"); got != allowed {
		t.Errorf("another kind: %s", got)
	}
}

// member is on every answer that names a person, false for an account that
// signed itself up and is only in /UYELER, and on no other: not for an
// address two accounts hold, not for a stranger's.
func TestRecipientsResolveNamesMembers(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	guest := uuid.New()
	env.dir.PutUser(identity.Person{ID: guest, Email: "misafir@example.test"})
	if err := env.dir.AddMember(context.Background(), "g-uyeler", guest); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		env.dir.PutUser(identity.Person{ID: uuid.New(), Email: "ortak@example.test"})
	}
	got := audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
		`{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"},{"email":"misafir@example.test"},{"email":"ortak@example.test"},{"email":"dis@example.com"}]}`)
	var answer struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(got.raw, &answer); err != nil || got.status != fiber.StatusOK || len(answer.Results) != 4 {
		t.Fatalf("%d %v %s", got.status, err, got.raw)
	}
	for i, want := range []any{true, false, nil, nil} {
		if have := answer.Results[i]["member"]; have != want {
			t.Errorf("recipient %d: member %v, want %v (%s)", i, have, want, got.raw)
		}
	}
	if answer.Results[2]["reason"] != "ambiguous" || len(answer.Results[3]) != 2 {
		t.Errorf("answer %s", got.raw)
	}
	for i, r := range answer.Results {
		if r["yearMember"] != false {
			t.Errorf("recipient %d is a year member with the memberships off: %s", i, got.raw)
		}
	}
}

// oneYear is a membership year with its members' accounts and the addresses
// of those without one; today false: today is not in it.
type oneYear struct {
	season    uuid.UUID
	today     bool
	accounts  []uuid.UUID
	addresses []string
	fail      error
}

func (y *oneYear) CurrentYear(context.Context) (membership.Year, bool, error) {
	return membership.Year{SeasonID: y.season, StartsOn: "2026-09-01", EndsOn: "2027-08-31"}, y.today, y.fail
}

func (y *oneYear) YearAccounts(context.Context, uuid.UUID) ([]uuid.UUID, []membership.WithoutAccount, error) {
	var others []membership.WithoutAccount
	for _, a := range y.addresses {
		others = append(others, membership.WithoutAccount{ID: uuid.NewSHA1(y.season, []byte(a)), Name: "Elif Hesapsız", Email: a})
	}
	return y.accounts, others, nil
}

func (y *oneYear) YearMembers(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		out[id] = slices.Contains(y.accounts, id)
	}
	return out, nil
}

func (y *oneYear) YearAddresses(_ context.Context, _ uuid.UUID, addresses []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, a := range addresses {
		out[a] = slices.Contains(y.addresses, a)
	}
	return out, nil
}

func (y *oneYear) AccountAddresses(context.Context, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

// yearMember is on every answer, an address without an account too, and says
// nothing of member or allowed. A year that cannot be read answers nobody.
func TestRecipientsResolveNamesYearMembers(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	paid := uuid.New()
	env.dir.PutUser(identity.Person{ID: paid, Email: "zeynep@example.test"})
	year := &oneYear{season: uuid.New(), today: true, accounts: []uuid.UUID{paid}, addresses: []string{"elif@example.test"}}
	env.recipients.SetYearMembership(year)
	ask := func() audienceAnswer {
		return audienceCall(t, env.app, env.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath,
			`{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"},{"email":"zeynep@example.test"},{"email":"elif@example.test"},{"email":"dis@example.com"}]}`)
	}
	got := ask()
	var answer struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(got.raw, &answer); err != nil || got.status != fiber.StatusOK || len(answer.Results) != 4 {
		t.Fatalf("%d %v %s", got.status, err, got.raw)
	}
	for i, want := range []struct{ matched, member, yearMember any }{{true, true, false}, {true, false, true}, {false, nil, true}, {false, nil, false}} {
		if r := answer.Results[i]; r["matched"] != want.matched || r["member"] != want.member || r["yearMember"] != want.yearMember {
			t.Errorf("recipient %d: %v, want %v", i, r, want)
		}
	}
	year.fail = errors.New("postgres is down")
	if got := ask(); got.status != fiber.StatusInternalServerError || strings.Contains(string(got.raw), "yearMember") {
		t.Fatalf("the year unread: %d %s", got.status, got.raw)
	}
}

// Only a service account with audience:read; a person's token is refused
// even with the role, communication-preferences:read is not enough, and no
// token is 401.
func TestRecipientsResolveAuthorization(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	body := `{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"}]}`
	personWithRole := env.keys.Token(t, jwt.MapClaims{
		"sub": env.person.String(), "azp": "admin", "groups": []string{"/YK"},
		"resource_access": map[string]any{"core": map[string]any{"roles": []string{commpref.AudienceRole}}},
	})
	for name, c := range map[string]struct {
		token, code string
	}{
		"person":           {groupToken(t, env.keys, env.person.String(), "/UYELER/ARGE/WEBLAB"), "recipients_resolve_service_only"},
		"person with role": {personWithRole, "recipients_resolve_service_only"},
		"service tracking": {env.service(t, commpref.TrackingResolveRole), "recipients_resolve_role_missing"},
		"service no role":  {env.service(t), "recipients_resolve_role_missing"},
	} {
		got := audienceCall(t, env.app, c.token, fiber.MethodPost, recipientsResolvePath, body)
		if got.status != fiber.StatusForbidden || !strings.Contains(string(got.raw), c.code) || strings.Contains(string(got.raw), "matched") {
			t.Fatalf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if got := audienceCall(t, env.app, "", fiber.MethodPost, recipientsResolvePath, body); got.status != fiber.StatusUnauthorized {
		t.Fatalf("anonymous: %d %s", got.status, got.raw)
	}
}

// The route is a public /v1 route (ADR 0101): through the edge (a forwarding
// header) a request without a token is 401, not a hidden 404, and SkyNotify's
// service account gets its answer as from inside. The old /internal path is
// gone.
func TestRecipientsResolveThroughTheEdge(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	body := `{"channel":"email","category":"club:duyuru","recipients":[{"email":"uye@example.test"}]}`
	for _, header := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded", "X-Real-Ip"} {
		for _, token := range []string{env.service(t, commpref.AudienceRole), ""} {
			req := httptest.NewRequest(fiber.MethodPost, recipientsResolvePath, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			req.Header.Set(header, "203.0.113.7")
			resp, err := env.app.Test(req, fiber.TestConfig{Timeout: 0})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			want := fiber.StatusOK
			if token == "" {
				want = fiber.StatusUnauthorized
			}
			if resp.StatusCode != want || (token == "" && strings.Contains(string(raw), "matched")) {
				t.Fatalf("%s token=%v: %d %s", header, token != "", resp.StatusCode, raw)
			}
		}
	}
}

func TestRecipientsResolveRefusals(t *testing.T) {
	env := newRecipientsEnv(t, true, false)
	skynotify := env.service(t, commpref.AudienceRole)
	id := uuid.New().String()
	many := make([]string, commpref.MaxRecipients+1)
	for i := range many {
		many[i] = fmt.Sprintf(`{"email":"a%d@example.com"}`, i)
	}
	one := `[{"email":"uye@example.test"}]`
	for _, c := range []struct {
		body, code string
	}{
		{``, "recipients_resolve_invalid"},
		{`[]`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru"}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":null}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[` + strings.Join(many, ",") + `]}`, "recipients_resolve_invalid"},
		{`{"channel":"sms","category":"club:duyuru","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"category":"club:duyuru","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"all","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"push","category":"all","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"push","category":"club:duyuru","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"push","category":"event:bulten","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"event:messages","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"team:g-weblab:calisma","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"tracking","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:bulten","recipients":` + one + `}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":` + one + `,"x":1}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"email":"a@example.com","sub":"` + id + `"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"email":"a@example.com","name":"A"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"email":"a@example.com"},{"email":"A@example.com "}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"sub":"` + id + `"},{"sub":"` + id + `"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"sub":"` + strings.ToUpper(id) + `"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"sub":"00000000-0000-0000-0000-000000000000"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"club:duyuru","recipients":[{"email":"yok"}]}`, "recipients_resolve_invalid"},
		{`{"channel":"email","category":"team:g-arge:duyuru","recipients":` + one + `}`, "recipients_resolve_category_unknown"},
		{`{"channel":"email","category":"team:yok:haber","recipients":` + one + `}`, "recipients_resolve_category_unknown"},
	} {
		got := audienceCall(t, env.app, skynotify, fiber.MethodPost, recipientsResolvePath, c.body)
		if got.status != fiber.StatusBadRequest || !strings.Contains(string(got.raw), c.code) || got.header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Fatalf("%.100s: %d %s", c.body, got.status, got.raw)
		}
	}
	body := `{"channel":"email","category":"club:duyuru","recipients":` + one + `}`
	off := newRecipientsEnv(t, false, false)
	if got := audienceCall(t, off.app, off.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath, body); got.status != fiber.StatusServiceUnavailable ||
		!strings.Contains(string(got.raw), "communication_preferences_unavailable") {
		t.Fatalf("off: %d %s", got.status, got.raw)
	}
	down := newRecipientsEnv(t, true, true)
	got := audienceCall(t, down.app, down.service(t, commpref.AudienceRole), fiber.MethodPost, recipientsResolvePath, body)
	if got.status != fiber.StatusServiceUnavailable || !strings.Contains(string(got.raw), "recipients_resolve_directory_unavailable") ||
		got.header.Get(fiber.HeaderRetryAfter) == "" {
		t.Fatalf("down: %d %s %v", got.status, got.raw, got.header)
	}
}
