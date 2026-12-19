package httpx_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/dashboard"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/subjectrequest"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	testPassKey     *ecdsa.PrivateKey
	testPassKeyOnce sync.Once
)

// slowRequest is app.Test's setting for a request that does real work, such as
// drawing a QR code with its logo. Under -race on a busy machine that takes
// longer than app.Test's default second.
var slowRequest = fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true}

func testPassSigner() *skypass.Signer {
	testPassKeyOnce.Do(func() {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		testPassKey = key
	})
	return skypass.NewSigner(testPassKey, skypass.DefaultTTL)
}

// app.Test dials from 0.0.0.0, so the assembled app names that address as the
// edge proxy. A request carrying X-Forwarded-For then reaches the routes the
// way a real one does once Traefik has rewritten the header.
func testTrustedProxies() clientip.Ranges {
	ranges, err := clientip.ParseRanges("0.0.0.0/32," + clientip.PrivateRanges)
	if err != nil {
		panic(err)
	}
	return ranges
}

func memoryApp(parse ...func(string) (authn.Identity, error)) *fiber.App {
	return memoryAppWithAccessGate(nil, parse...)
}

func memoryAppWithAccessGate(gate accessgate.Reader, parse ...func(string) (authn.Identity, error)) *fiber.App {
	return memoryAppWithAccessGateMetrics(gate, nil, parse...)
}

func memoryAppWithAccessGateMetrics(gate accessgate.Reader, metrics *accessgate.Metrics, parse ...func(string) (authn.Identity, error)) *fiber.App {
	deps := memoryDeps()
	deps.AccountAccessGate = gate
	deps.AccountAccessMetrics = metrics
	if len(parse) > 0 {
		deps.ParseToken = parse[0]
	}
	return httpx.New(deps)
}

// memoryDeps are the assembled app's services over in-memory stores.
func memoryDeps() httpx.Deps {
	return memoryDepsOver(identity.NewMemory(), identity.Options{})
}

// memoryDepsOver are memoryDeps over the given directory, with the identity
// service's options.
func memoryDepsOver(dir *identity.Memory, options identity.Options) httpx.Deps {
	return memoryDepsDecidedBy(dir, options, authz.NewAuthorizer(authz.DefaultPolicy()))
}

// memoryDepsDecidedBy are memoryDepsOver with every service deciding with
// az.
func memoryDepsDecidedBy(dir *identity.Memory, options identity.Options, az authz.Authorizer) httpx.Deps {
	users := user.NewMemoryStore()
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	// Skyforms' client and a CMS one (production has none yet).
	clients := authz.ServiceClients{"forms": authz.ProductForms, "cms-service": authz.ProductCMS}
	return httpx.Deps{
		Users:    user.NewService(users),
		Identity: identity.NewServiceWithOptions(dir, users, az, options),
		UserAccounts: identity.NewUserAccounts(identity.UserAccountOptions{
			Accounts: identity.NewMemoryAccounts(), People: dir, Users: users, Authz: az, Audit: teamaudit.NewMemory(),
		}),
		Events:          event.NewService(events, az),
		Seasons:         season.NewService(season.NewMemoryStore(), az),
		SubjectRequests: subjectrequest.NewService(subjectrequest.NewMemoryStore(), az, nil),
		Tickets:         ticket.NewService(tickets, events, az, users, dir),
		Competitors:     competitor.NewService(competitor.NewMemoryStore(events), events, az),
		Media: media.NewServiceWithOptions(media.NewMemoryStore(), media.NewMemoryBlob(), az, "",
			media.ServiceOptions{ServiceProducts: clients.Products(), CMSEditors: everyoneEditsASite{}}),
		URLs:         shorturl.NewService(shorturl.NewMemoryStore(), az),
		Competitions: competition.NewService(competition.NewMemoryStore(events, tickets, users), events, az),
		Certificates: certificate.NewService(
			certificate.NewMemoryStore(), tickets, events, users, az, nil, nil, "https://api.example.test",
		),
		SkyPass: skypass.NewService(users, az, testPassSigner()),
		URLAttributionGuard: func(ctx context.Context, id uuid.UUID) (user.AttributionState, error) {
			return users.AttributionState(ctx, id)
		},
		TrustedProxies: testTrustedProxies(),
		ServiceClients: clients,
		Dashboard:      memoryDashboard(events, tickets, users, dir, az),
		Authz:          az,
	}
}

func memoryDashboard(events event.Store, tickets ticket.Store, users *user.MemoryStore, dir *identity.Memory, az authz.Authorizer) dashboard.Service {
	svc, err := dashboard.NewService(dashboard.Options{
		Events: events, Store: dashboard.NewMemoryStore(tickets, users), Authz: az, Directory: dir,
	})
	if err != nil {
		panic(err)
	}
	return svc
}

func TestCertificateShortLinkProxyRoute(t *testing.T) {
	t.Setenv("CERTIFICATE_PUBLIC_PAGE_ORIGIN", "https://yildizskylab.com/sertifika")
	app := memoryApp()
	const serial = "75E614C7A33C08CB5C04804D6C24F9E7"

	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/go/c/"+serial, nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("redirect %d body %s", resp.StatusCode, body)
	}
	if got, want := resp.Header.Get(fiber.HeaderLocation), "https://yildizskylab.com/sertifika/"+serial; got != want {
		t.Fatalf("location %q want %q", got, want)
	}
}

func TestHealthAnonymous(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/health", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNoContent {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestLifecycleRestoreRoutesAreRegistered(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	id := uuid.NewString()
	paths := []string{
		"/v1/events/" + id + "/restore",
		"/v1/event-days/" + id + "/restore",
		"/v1/sessions/" + id + "/restore",
		"/v1/seasons/" + id + "/restore",
		"/v1/competitors/" + id + "/reinstate",
		"/v1/media/" + id + "/restore",
		"/v1/urls/" + id + "/restore",
	}
	for _, path := range paths {
		resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, path, nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Fatalf("POST %s status = %d, want %d", path, resp.StatusCode, fiber.StatusUnauthorized)
		}
	}
}

func TestBearerGroupsReachMe(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": id.String(), "email": "yk@example.com", "given_name": "Y", "family_name": "K", "groups": []string{"/UYELER/YK"},
	}))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var got user.User
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Email != "yk@example.com" {
		t.Fatalf("got %+v", got)
	}
}

func TestMeOwnPhoneAndProfilePictureRemovalRoutes(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	adminID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	adminToken := keys.Token(t, jwt.MapClaims{
		"sub": adminID.String(), "email": "yk@example.com", "given_name": "Y", "family_name": "K", "groups": []string{"/UYELER/YK"},
	})

	resp, err := app.Test(httptest.NewRequest(fiber.MethodDelete, "/v1/users/me/profile-picture", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("anonymous removal status %d", resp.StatusCode)
	}

	createReq := httptest.NewRequest(fiber.MethodPost, "/v1/users", strings.NewReader(`{"email":"ada@example.com","firstName":"Ada","lastName":"Lovelace"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err = app.Test(createReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create status %d body %s", resp.StatusCode, body)
	}
	var created identity.Person
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}

	const phone = "+905551112233"
	patchReq := httptest.NewRequest(fiber.MethodPatch, "/v1/users/"+created.ID.String(), strings.NewReader(`{"phone":"`+phone+`"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err = app.Test(patchReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("patch status %d body %s", resp.StatusCode, body)
	}

	memberToken := keys.Token(t, jwt.MapClaims{
		"sub": created.ID.String(), "email": "ada@example.com", "given_name": "Ada", "family_name": "Lovelace",
	})
	meReq := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+memberToken)
	resp, err = app.Test(meReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("me status %d body %s", resp.StatusCode, body)
	}
	var me map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil {
		t.Fatal(err)
	}
	if me["phone"] != phone || me["id"] != created.ID.String() {
		t.Fatalf("me %+v", me)
	}

	removeReq := httptest.NewRequest(fiber.MethodDelete, "/v1/users/me/profile-picture", nil)
	removeReq.Header.Set("Authorization", "Bearer "+memberToken)
	resp, err = app.Test(removeReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("removal status %d body %s", resp.StatusCode, body)
	}
}

func TestInvalidBearerIs401Problem(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/problem+json") {
		t.Fatalf("content-type %s", ct)
	}
}

func TestUnsetJWKSRejectsAnyBearer(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	keys := testauth.New(t)
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{"sub": id.String(), "email": "yk@example.com"}))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestVerifiedBearerAcceptsSignedJWT(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{"sub": id.String(), "email": "yk@example.com"}))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

func TestVerifiedBearerRejectsUnsigned(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	header := "eyJhbGciOiJub25lIn0"
	body := "eyJzdWIiOiIxMTExMTExMS0xMTExLTExMTEtMTExMS0xMTExMTExMTExMTEiLCJhdWQiOiJjb3JlIn0"
	_ = id
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+header+"."+body+".x")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestVerifiedBearerRejectsWrongAudience(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{"sub": id.String(), "aud": "account"}))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var problem map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if problem["title"] == nil || problem["status"] == nil || problem["type"] == nil || problem["detail"] == nil || problem["instance"] == nil {
		t.Fatalf("problem %+v", problem)
	}
}

func TestVerifiedBearerRejectsWrongIssuer(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": id.String(), "iss": "https://other.example/realms/e-skylab",
	}))
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestVerifiedBearerRejectsMissingAudience(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	tok := keys.Sign(t, jwt.MapClaims{
		"sub": id.String(),
		"iss": keys.Issuer,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestLeaderboardUsesTeamPathNotType(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/leaderboard/type/WEBLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("old type path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/leaderboard/team/WEBLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("team path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/competitors/leaderboard/season/"+uuid.NewString()+"/type/WEBLAB", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("old season type path %d", resp.StatusCode)
	}
}

func TestCheckInUsesSessionPathNotEventDay(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	id := uuid.New()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/tickets/"+id.String()+"/event-days/"+id.String()+"/check-in", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("old event-day path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/tickets/"+id.String()+"/sessions/"+id.String()+"/check-in", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("session path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/sessions/"+id.String()+"/check-in/me", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("me path %d", resp.StatusCode)
	}
	req := httptest.NewRequest(fiber.MethodPost, "/v1/sessions/"+id.String()+"/check-in/guest", strings.NewReader(`{"email":"ada@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("guest path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/sessions/"+id.String()+"/door-qr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("door qr path %d", resp.StatusCode)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/sessions/"+id.String()+"/check-in/skypass", strings.NewReader(`{"uid":"04AABBCCDD"}`)))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("skypass path %d", resp.StatusCode)
	}
}

// A token core cannot verify is 401 on Guest apply wherever the request
// comes from: since 2026-12-03 an address is no permission (the old internal
// hop is off), and nothing is written.
func TestGuestApplyWithInvalidBearerIsRefused(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	admin := httptest.NewRequest(fiber.MethodPost, "/v1/events", strings.NewReader(
		`{"name":"GECEKODU","location":"YTÜ","ownerTeam":"GECEKODU"}`,
	))
	admin.Header.Set("Content-Type", "application/json")
	admin.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": "11111111-1111-1111-1111-111111111111", "email": "yk@example.com",
		"groups": []string{"/UYELER/YK"},
	}))
	created, err := app.Test(admin)
	if err != nil {
		t.Fatal(err)
	}
	if created.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(created.Body)
		t.Fatalf("create event %d body %s", created.StatusCode, body)
	}
	var ev event.Event
	if err := json.NewDecoder(created.Body).Decode(&ev); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/applications/guest", strings.NewReader(
		`{"firstName":"Yusuf","lastName":"Acmaci","email":"yusuf@example.com"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("guest apply with bad bearer %d body %s", resp.StatusCode, body)
	}

	list := httptest.NewRequest(fiber.MethodGet, "/v1/events/"+ev.ID.String()+"/tickets", nil)
	list.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": "11111111-1111-1111-1111-111111111111", "email": "yk@example.com",
		"groups": []string{"/UYELER/YK"},
	}))
	listed, err := app.Test(list)
	if err != nil {
		t.Fatal(err)
	}
	if listed.StatusCode != fiber.StatusOK {
		t.Fatalf("list tickets %d", listed.StatusCode)
	}
	var tickets []ticket.Ticket
	if err := json.NewDecoder(listed.Body).Decode(&tickets); err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatalf("roster %+v", tickets)
	}
}

func TestSkyPassJWKSAnonymous(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/skypass/jwks", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("jwks %d", resp.StatusCode)
	}
	var doc skypass.JWKS
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Keys) != 1 || doc.Keys[0].Kty != "EC" || doc.Keys[0].Alg != "ES256" || doc.Keys[0].X == "" || doc.Keys[0].Y == "" {
		t.Fatalf("jwks %+v", doc)
	}
}

func TestGoRedirectRecordsHitsWithoutRequiringLogin(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	admin := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	clicker := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	create := httptest.NewRequest(fiber.MethodPost, "/v1/urls", strings.NewReader(`{"url":"https://skylab.com","alias":"club"}`))
	create.Header.Set("Content-Type", "application/json")
	create.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": admin.String(), "email": "yk@example.com", "groups": []string{"/UYELER/YK"},
	}))
	resp, err := app.Test(create)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created shorturl.URL
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}

	anon := httptest.NewRequest(fiber.MethodGet, "/v1/go/club", nil)
	anon.Header.Set("User-Agent", "WhatsApp/2.0")
	anon.Header.Set("X-Forwarded-For", "203.0.113.9")
	redir, err := app.Test(anon)
	if err != nil {
		t.Fatal(err)
	}
	if redir.StatusCode != fiber.StatusFound {
		t.Fatalf("anon %d", redir.StatusCode)
	}

	bad := httptest.NewRequest(fiber.MethodGet, "/v1/go/club", nil)
	bad.Header.Set("Authorization", "Bearer not-a-jwt")
	badResp, err := app.Test(bad)
	if err != nil {
		t.Fatal(err)
	}
	if badResp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("invalid bearer hop %d", badResp.StatusCode)
	}

	authed := httptest.NewRequest(fiber.MethodGet, "/v1/go/club", nil)
	authed.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{"sub": clicker.String()}))
	if _, err := app.Test(authed); err != nil {
		t.Fatal(err)
	}

	cookie := httptest.NewRequest(fiber.MethodGet, "/v1/go/club", nil)
	cookie.AddCookie(&http.Cookie{Name: "access_token", Value: keys.Token(t, jwt.MapClaims{"sub": clicker.String()})})
	if _, err := app.Test(cookie); err != nil {
		t.Fatal(err)
	}

	qrResp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/go/club/qr?logo=1", nil), slowRequest)
	if err != nil {
		t.Fatal(err)
	}
	if qrResp.StatusCode != fiber.StatusOK {
		t.Fatalf("qr %d", qrResp.StatusCode)
	}

	list := httptest.NewRequest(fiber.MethodGet, "/v1/urls/"+created.ID.String()+"/hits", nil)
	list.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": admin.String(), "groups": []string{"/UYELER/YK"},
	}))
	hitsResp, err := app.Test(list)
	if err != nil {
		t.Fatal(err)
	}
	if hitsResp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(hitsResp.Body)
		t.Fatalf("hits %d %s", hitsResp.StatusCode, body)
	}
	var hits []shorturl.Hit
	if err := json.NewDecoder(hitsResp.Body).Decode(&hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits %+v", hits)
	}
	if hits[0].UserID != nil {
		t.Fatalf("cookie hop should stay anonymous %+v", hits[0])
	}
	if hits[1].UserID == nil || *hits[1].UserID != clicker {
		t.Fatalf("bearer %+v", hits[1])
	}
	if hits[2].UserID != nil {
		t.Fatalf("public hops should be anonymous %+v", hits)
	}
	if hits[2].IP != "203.0.113.9" || hits[2].UserAgent != "WhatsApp/2.0" {
		t.Fatalf("anon meta %+v", hits[2])
	}
}

func TestHitsListAuthThroughJWT(t *testing.T) {
	t.Parallel()
	keys := testauth.New(t)
	app := memoryApp(keys.Parse())
	owner := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	mod := uuid.MustParse("33333333-3333-3333-3333-333333333333")
	create := httptest.NewRequest(fiber.MethodPost, "/v1/urls", strings.NewReader(`{"url":"https://skylab.com","alias":"club"}`))
	create.Header.Set("Content-Type", "application/json")
	create.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": owner.String(),
		"resource_access": map[string]any{
			"core": map[string]any{"roles": []any{"url:create", "url:access"}},
		},
	}))
	resp, err := app.Test(create)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created shorturl.URL
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	path := "/v1/urls/" + created.ID.String() + "/hits"

	member := httptest.NewRequest(fiber.MethodGet, path, nil)
	member.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": owner.String(),
		"resource_access": map[string]any{
			"core": map[string]any{"roles": []any{"url:access"}},
		},
	}))
	memberResp, err := app.Test(member)
	if err != nil {
		t.Fatal(err)
	}
	if memberResp.StatusCode != fiber.StatusForbidden {
		t.Fatalf("member %d", memberResp.StatusCode)
	}

	modReq := httptest.NewRequest(fiber.MethodGet, path, nil)
	modReq.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub": mod.String(),
		"resource_access": map[string]any{
			"core": map[string]any{"roles": []any{"url:moderator"}},
		},
	}))
	modResp, err := app.Test(modReq)
	if err != nil {
		t.Fatal(err)
	}
	if modResp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(modResp.Body)
		t.Fatalf("moderator %d %s", modResp.StatusCode, body)
	}

	ykReq := httptest.NewRequest(fiber.MethodGet, path, nil)
	ykReq.Header.Set("Authorization", "Bearer "+keys.Token(t, jwt.MapClaims{
		"sub":    uuid.MustParse("22222222-2222-2222-2222-222222222222").String(),
		"groups": []string{"/UYELER/YK"},
	}))
	ykResp, err := app.Test(ykReq)
	if err != nil {
		t.Fatal(err)
	}
	if ykResp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(ykResp.Body)
		t.Fatalf("privileged %d %s", ykResp.StatusCode, body)
	}
}

// The public certificate routes are unauthenticated, so their budget has to
// follow the visitor. Keyed on the default c.IP() every visitor behind the
// edge proxy would share one bucket, and one caller could lock the routes for
// everybody.
func TestPublicCertificateRateLimitFollowsTheClientNotTheProxy(t *testing.T) {
	app := memoryApp()
	const serial = "75E614C7A33C08CB5C04804D6C24F9E7"
	visit := func(client string) int {
		t.Helper()
		request := httptest.NewRequest(fiber.MethodGet, "/v1/public/certificates/"+serial, nil)
		request.Header.Set(fiber.HeaderXForwardedFor, client)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}

	const budget = 120
	for i := range budget {
		if status := visit("198.51.100.20"); status == fiber.StatusTooManyRequests {
			t.Fatalf("request %d of %d was limited early", i+1, budget)
		}
	}
	if status := visit("198.51.100.20"); status != fiber.StatusTooManyRequests {
		t.Fatalf("over-budget client status = %d, want 429", status)
	}
	if status := visit("203.0.113.9"); status == fiber.StatusTooManyRequests {
		t.Fatal("a second client inherited the first client's budget")
	}
}

// An admin's bearer lists every client they reach, so it runs past 3 KB, and
// the browser adds whatever cookies .yildizskylab.com holds (Cloudflare's
// cf_clearance alone is 0.4 KB). Fiber's 4 KB read buffer answered such a
// request 431 before auth ever ran; headers are allowed up to 16 KB now.
func TestLargeRequestHeadersReachTheRoutes(t *testing.T) {
	t.Parallel()
	app := memoryApp()
	for _, test := range []struct {
		name   string
		bearer int
		cookie int
	}{
		{name: "admin bearer and cf_clearance", bearer: 3300, cookie: 425},
		{name: "headroom up to 16 KB", bearer: 8000, cookie: 7000},
	} {
		req := httptest.NewRequest(fiber.MethodGet, "/v1/users/me", nil)
		req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", test.bearer))
		req.Header.Set("Cookie", "cf_clearance="+strings.Repeat("b", test.cookie))
		// The rest of what Safari sends with the admin panel's fetch.
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Encoding", "gzip, deflate, br")
		req.Header.Set("Accept-Language", "tr-TR,tr;q=0.9")
		req.Header.Set("Origin", "https://admin.yildizskylab.com")
		req.Header.Set("Referer", "https://admin.yildizskylab.com/")
		req.Header.Set("Sec-Fetch-Dest", "empty")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Site", "same-site")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if resp.StatusCode != fiber.StatusUnauthorized {
			t.Fatalf("%s: status %d, want the invalid bearer's 401", test.name, resp.StatusCode)
		}
	}
}

// everyoneEditsASite is a media.CMSEditors for tests that are not about who
// may upload a CMS image.
type everyoneEditsASite struct{}

func (everyoneEditsASite) CMSEditor(context.Context, authz.Principal) (bool, error) { return true, nil }
