package httpx_test

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testauth"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type consentMails struct {
	mu   sync.Mutex
	vars []map[string]string
}

func (m *consentMails) ConsentConfirmationMail(_ context.Context, _, _, _ string, vars map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vars = append(m.vars, vars)
	return nil
}

func (m *consentMails) last(t *testing.T) map[string]string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.vars) == 0 {
		t.Fatal("no confirmation mail")
	}
	return m.vars[len(m.vars)-1]
}

type consentEnv struct {
	app     *fiber.App
	keys    *testauth.Bundle
	pool    *pgxpool.Pool
	mails   *consentMails
	svc     *consent.Service
	eventID string
}

// newConsentEnv is the assembled app over PostgreSQL for the stores the
// consents touch: users, Events, Tickets and the consents themselves.
func newConsentEnv(t *testing.T, enabled bool) consentEnv {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	keys := testauth.New(t)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	dir := identity.NewMemory()
	users := user.NewPostgresStore(pool)
	events := event.NewPostgresStore(pool)
	tickets := ticket.NewPostgresStore(pool)
	deps := memoryDepsOver(dir, identity.Options{})
	deps.ParseToken = keys.Parse()
	deps.Users = user.NewService(users, dir)
	deps.Events = event.NewService(events, az)
	deps.Tickets = ticket.NewService(tickets, events, az, users, dir)
	mails := &consentMails{}
	var svc *consent.Service
	if enabled {
		// Place may assert a verified address here; Forms may not.
		svc = consent.NewService(pool, consent.TestConfig(bytes.Repeat([]byte{9}, 32), "https://api.example.test", "place"), mails)
		svc.SetKick(func() {
			if _, err := svc.DeliverPendingMails(context.Background()); err != nil {
				t.Error(err)
			}
		})
		deps.Consents = svc
	}
	app := httpx.New(deps)
	created := sendJSON(t, app, groupToken(t, keys, ykSub, "/UYELER/YK"), fiber.MethodPost, "/v1/events",
		`{"name":"Hack","location":"YTÜ","ownerTeam":"WEBLAB"}`)
	if created.status != fiber.StatusCreated {
		t.Fatalf("create event %d %v", created.status, created.body)
	}
	return consentEnv{app: app, keys: keys, pool: pool, mails: mails, svc: svc, eventID: created.body["id"].(string)}
}

func (e consentEnv) serviceToken(t *testing.T, client string, roles ...string) string {
	t.Helper()
	return e.keys.Token(t, jwt.MapClaims{
		"sub": uuid.NewString(), "azp": client, "client_id": client,
		"resource_access": map[string]any{"core": map[string]any{"roles": roles}},
	})
}

// operator is a YK member's token: an operator of every Event, the only
// caller Guest apply answers since the internal hop is off (2026-12-03).
func (e consentEnv) operator(t *testing.T) string {
	t.Helper()
	return groupToken(t, e.keys, ykSub, "/UYELER/YK")
}

func (e consentEnv) count(t *testing.T, where string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM contact_consents WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type rawAnswer struct {
	status int
	header http.Header
	body   string
}

func (e consentEnv) form(t *testing.T, method, target, body string) rawAnswer {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return rawAnswer{status: resp.StatusCode, header: resp.Header, body: string(raw)}
}

func pathOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.RequestURI()
}

func tokenIn(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

func TestGuestApplyConsentIsUntickedByDefaultAndConfirmedByLink(t *testing.T) {
	env := newConsentEnv(t, true)
	apply := func(body string) jsonResponse {
		return sendJSON(t, env.app, env.operator(t), fiber.MethodPost, "/v1/events/"+env.eventID+"/applications/guest", body)
	}

	// No consents field: nothing recorded.
	if got := apply(`{"firstName":"A","lastName":"B","email":"plain@example.com"}`); got.status != fiber.StatusCreated {
		t.Fatalf("plain apply %d %v", got.status, got.body)
	}
	for _, bad := range []string{
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":["newsletter"]}`,
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":["recruitment_pool"]}`,
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":[{"purpose":"event_invitations","textVersion":"davet-v9"}]}`,
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":"event_invitations"}`,
		// The promotional consent is not Guest apply's to take, alone or
		// beside the invitations.
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":["promotional"]}`,
		`{"firstName":"A","lastName":"B","email":"x@example.com","consents":["event_invitations","promotional"]}`,
	} {
		if got := apply(bad); got.status != fiber.StatusBadRequest {
			t.Fatalf("%s: %d %v", bad, got.status, got.body)
		}
	}
	var tickets int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM tickets WHERE guest_email = 'x@example.com'`).Scan(&tickets); err != nil || tickets != 0 {
		t.Fatalf("a refused consent still wrote a Ticket: %d %v", tickets, err)
	}

	got := apply(`{"firstName":"Ada","lastName":"L","email":"Ada@Example.com","consents":["event_invitations"]}`)
	// The operator's answer: the Ticket, its address as stored.
	if got.status != fiber.StatusCreated || got.body["guestEmail"] != "ada@example.com" || got.body["ticketType"] != "GUEST" {
		t.Fatalf("apply with consent %d %v", got.status, got.body)
	}
	if env.count(t, `email = 'ada@example.com' AND source = 'guest_apply' AND confirmed_at IS NULL AND event_id IS NOT NULL`) != 1 ||
		env.count(t, `true`) != 1 {
		t.Fatal("pending grant not recorded")
	}
	mail := env.mails.last(t)

	page := env.form(t, fiber.MethodGet, pathOf(t, mail["confirmUrl"]), "")
	if page.status != fiber.StatusOK || !strings.Contains(page.body, `<form method="post" action="/v1/consents/confirm">`) ||
		page.header.Get("Referrer-Policy") != "no-referrer" || page.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("confirm page %d %v %s", page.status, page.header, page.body)
	}
	// The page names exactly what is confirmed: the grant's purpose and the
	// text of its version, with the Açık Rıza Metni and the aydınlatma
	// metni; and it promises no deletion it does not do.
	unescaped := html.UnescapeString(page.body)
	for _, want := range []string{
		consent.PurposeEventInvitations.Label(),
		consent.Text("davet-v2"),
		`href="https://example.test/acik-riza"`,
		`href="` + consent.DefaultNoticeURL + `"`,
	} {
		if !strings.Contains(unescaped, want) {
			t.Fatalf("confirm page lacks %q:\n%s", want, unescaped)
		}
	}
	for _, unwanted := range []string{"gün içinde", "silinir", "başvurun", "alımlarda"} {
		if strings.Contains(unescaped, unwanted) {
			t.Fatalf("confirm page says %q:\n%s", unwanted, unescaped)
		}
	}
	if env.count(t, `confirmed_at IS NOT NULL`) != 0 {
		t.Fatal("opening the page confirmed")
	}
	done := env.form(t, fiber.MethodPost, consent.ConfirmPath, "token="+url.QueryEscape(tokenIn(t, mail["confirmUrl"])))
	if done.status != fiber.StatusOK || !strings.Contains(done.body, "Onayın kaydedildi") {
		t.Fatalf("confirm %d %s", done.status, done.body)
	}
	if env.count(t, `confirmed_via = 'link'`) != 1 {
		t.Fatal("not confirmed")
	}
}

func TestConsentServiceRoutesNeedTheirRoleAndTheWithdrawLinkIsOneClick(t *testing.T) {
	env := newConsentEnv(t, true)
	record := env.serviceToken(t, "place", consent.RoleRecord)
	skynotify := env.serviceToken(t, "skynotify", consent.RoleAudienceRead)

	for name, token := range map[string]string{
		"person":          groupToken(t, env.keys, memberSub),
		"service no role": env.serviceToken(t, "place"),
		"wrong role":      skynotify,
		"unmapped client": env.serviceToken(t, "unknown-app", consent.RoleRecord),
	} {
		got := sendJSON(t, env.app, token, fiber.MethodPost, "/v1/consents", `{"purpose":"event_invitations","email":"a@example.com"}`)
		if got.status != fiber.StatusForbidden {
			t.Errorf("%s: %d %v", name, got.status, got.body)
		}
	}
	got := sendJSON(t, env.app, record, fiber.MethodPost, "/v1/consents",
		`{"purpose":"event_invitations","textVersion":"davet-v2","email":"a@example.com","emailVerified":true}`)
	if got.status != fiber.StatusCreated || got.body["status"] != "active" {
		t.Fatalf("record %d %v", got.status, got.body)
	}
	if env.count(t, `source = 'place' AND client_id = 'place' AND confirmed_via = 'service'`) != 1 {
		t.Fatal("service grant not recorded")
	}
	got = sendJSON(t, env.app, record, fiber.MethodPost, "/v1/consents", `{"purpose":"event_invitations","email":"a@example.com","emailVerified":true}`)
	if got.status != fiber.StatusOK || got.body["status"] != "active" {
		t.Fatalf("record again %d %v", got.status, got.body)
	}
	// Forms is not allowed to vouch for addresses: its grant waits for the
	// person's confirmation whatever it says.
	forms := env.serviceToken(t, "forms", consent.RoleRecord)
	got = sendJSON(t, env.app, forms, fiber.MethodPost, "/v1/consents", `{"purpose":"event_invitations","email":"r@example.com","emailVerified":true}`)
	if got.status != fiber.StatusCreated || got.body["status"] != "pending" {
		t.Fatalf("forms' verified grant %d %v", got.status, got.body)
	}
	lookup := sendJSON(t, env.app, forms, fiber.MethodPost, "/v1/consents/lookup", `{"purpose":"event_invitations","emails":["R@example.com","none@example.com"]}`)
	states, _ := lookup.body["states"].(map[string]any)
	if lookup.status != fiber.StatusOK || states["r@example.com"] != "pending" || len(states) != 1 {
		t.Fatalf("lookup %d %v", lookup.status, lookup.body)
	}

	if got := sendJSON(t, env.app, record, fiber.MethodGet, "/v1/consents/audience?purpose=event_invitations", ""); got.status != fiber.StatusForbidden {
		t.Fatalf("a recording service read the audience: %d", got.status)
	}
	audience := sendJSON(t, env.app, skynotify, fiber.MethodGet, "/v1/consents/audience?purpose=event_invitations&limit=10", "")
	items, _ := audience.body["items"].([]any)
	if audience.status != fiber.StatusOK || len(items) != 1 || audience.body["next"] != nil {
		t.Fatalf("audience %d %v", audience.status, audience.body)
	}
	entry := items[0].(map[string]any)
	withdrawURL, _ := entry["withdrawUrl"].(string)
	if entry["email"] != "a@example.com" || !strings.HasPrefix(withdrawURL, "https://api.example.test/v1/consents/withdraw?token=") {
		t.Fatalf("entry %v", entry)
	}

	// A scanner opening the link withdraws nothing.
	if page := env.form(t, fiber.MethodGet, pathOf(t, withdrawURL), ""); page.status != fiber.StatusOK || !strings.Contains(page.body, "Onayımı geri al") {
		t.Fatalf("withdraw page %d", page.status)
	}
	if env.count(t, `ended_at IS NOT NULL`) != 0 {
		t.Fatal("opening the withdraw page withdrew")
	}
	// RFC 8058: the mail client POSTs List-Unsubscribe=One-Click to the
	// List-Unsubscribe address; twice is the same.
	for range 2 {
		oneClick := env.form(t, fiber.MethodPost, pathOf(t, withdrawURL), "List-Unsubscribe=One-Click")
		if oneClick.status != fiber.StatusOK || oneClick.header.Get("Location") != "" {
			t.Fatalf("one-click %d %v", oneClick.status, oneClick.header)
		}
	}
	if env.count(t, `ended_via = 'one_click' AND email IS NULL`) != 1 {
		t.Fatal("one-click withdrawal not recorded")
	}
	if page := env.form(t, fiber.MethodPost, consent.WithdrawPath, "token="+url.QueryEscape(tokenIn(t, withdrawURL))); page.status != fiber.StatusOK || !strings.Contains(page.body, "zaten") {
		t.Fatalf("withdraw page again %d %s", page.status, page.body)
	}
	if page := env.form(t, fiber.MethodGet, consent.WithdrawPath+"?token=forged", ""); page.status != fiber.StatusBadRequest {
		t.Fatalf("forged link %d", page.status)
	}
	if got := sendJSON(t, env.app, forms, fiber.MethodPost, "/v1/consents/withdrawals", `{"purpose":"event_invitations","email":"r@example.com"}`); got.status != fiber.StatusOK || got.body["withdrawn"] != true {
		t.Fatalf("service withdrawal %d %v", got.status, got.body)
	}
}

func TestPersonManagesTheirOwnConsents(t *testing.T) {
	env := newConsentEnv(t, true)
	token := groupToken(t, env.keys, memberSub)
	got := sendJSON(t, env.app, token, fiber.MethodPost, "/v1/users/me/consents", `{"purpose":"event_invitations"}`)
	if got.status != fiber.StatusCreated || got.body["status"] != "active" {
		t.Fatalf("grant mine %d %v", got.status, got.body)
	}
	if env.count(t, `user_id = '`+memberSub+`' AND email IS NULL AND source = 'self' AND confirmed_via = 'account'`) != 1 {
		t.Fatal("self grant not recorded")
	}
	mine := sendJSON(t, env.app, token, fiber.MethodGet, "/v1/users/me/consents", "")
	items, _ := mine.body["items"].([]any)
	if mine.status != fiber.StatusOK || len(items) != 1 {
		t.Fatalf("mine %d %v", mine.status, mine.body)
	}
	if got := sendJSON(t, env.app, env.serviceToken(t, "place", consent.RoleRecord), fiber.MethodPost, "/v1/users/me/consents", `{"purpose":"event_invitations"}`); got.status != fiber.StatusForbidden {
		t.Fatalf("a service account consented for itself: %d", got.status)
	}
	// The promotional consent keeps where the person gave it: the first
	// screen after signup, or their preferences (self).
	if got := sendJSON(t, env.app, token, fiber.MethodPost, "/v1/users/me/consents", `{"purpose":"promotional","textVersion":"tanitim-v1","source":"signup"}`); got.status != fiber.StatusCreated || got.body["status"] != "active" {
		t.Fatalf("promotional at signup %d %v", got.status, got.body)
	}
	if env.count(t, `user_id = '`+memberSub+`' AND purpose = 'promotional' AND source = 'signup' AND text_version = 'tanitim-v1'`) != 1 {
		t.Fatal("signup grant not recorded")
	}
	for _, bad := range []string{
		`{"purpose":"promotional","source":"forms"}`,
		`{"purpose":"event_invitations","source":"signup"}`,
		`{"purpose":"promotional","textVersion":"davet-v2"}`,
	} {
		if got := sendJSON(t, env.app, token, fiber.MethodPost, "/v1/users/me/consents", bad); got.status != fiber.StatusBadRequest {
			t.Errorf("%s: %d %v", bad, got.status, got.body)
		}
	}
	if withdrawn := sendJSON(t, env.app, token, fiber.MethodDelete, "/v1/users/me/consents/promotional", ""); withdrawn.status != fiber.StatusOK || withdrawn.body["withdrawn"] != float64(1) {
		t.Fatalf("withdraw promotional %d %v", withdrawn.status, withdrawn.body)
	}
	withdrawn := sendJSON(t, env.app, token, fiber.MethodDelete, "/v1/users/me/consents/event_invitations", "")
	if withdrawn.status != fiber.StatusOK || withdrawn.body["withdrawn"] != float64(1) {
		t.Fatalf("withdraw mine %d %v", withdrawn.status, withdrawn.body)
	}
	if env.count(t, `purpose = 'event_invitations' AND ended_via = 'self'`) != 1 ||
		env.count(t, `purpose = 'promotional' AND ended_via = 'self'`) != 1 {
		t.Fatal("self withdrawal not recorded")
	}
}

// unreachableAddresses is Keycloak down: the person's addresses cannot be
// read.
type unreachableAddresses struct{}

func (unreachableAddresses) ErasureAddresses(context.Context, uuid.UUID) ([]string, error) {
	return nil, errors.New("identity: user address lookup failed with status 503")
}

// While the person's addresses cannot be read (Keycloak unreachable), their
// list answers 503 to try again, not 500: a shorter list would hide a grant.
// Their withdrawal ends at once what core reaches without Keycloak (the
// account's own grant, and the grants for core's addresses), and answers
// 503 too, since a grant for another of their addresses may still be open.
func TestOwnConsentsAnswer503WhileTheAddressesCannotBeRead(t *testing.T) {
	env := newConsentEnv(t, true)
	token := groupToken(t, env.keys, memberSub)
	if got := sendJSON(t, env.app, token, fiber.MethodPost, "/v1/users/me/consents", `{"purpose":"event_invitations"}`); got.status != fiber.StatusCreated {
		t.Fatalf("grant mine %d %v", got.status, got.body)
	}
	env.svc.SetAddresses(unreachableAddresses{})
	if got := sendJSON(t, env.app, token, fiber.MethodGet, "/v1/users/me/consents", ""); got.status != fiber.StatusServiceUnavailable ||
		got.body["code"] != "consent_addresses_unavailable" {
		t.Fatalf("mine %d %v", got.status, got.body)
	}
	if got := sendJSON(t, env.app, token, fiber.MethodDelete, "/v1/users/me/consents/event_invitations", ""); got.status != fiber.StatusServiceUnavailable ||
		got.body["code"] != "consent_addresses_unavailable" {
		t.Fatalf("withdraw mine %d %v", got.status, got.body)
	}
	if env.count(t, `user_id = '`+memberSub+`' AND ended_via = 'self'`) != 1 {
		t.Fatal("the account's own grant stayed open")
	}
}

func TestConsentsOffAnswer503AndGuestApplyStillWorks(t *testing.T) {
	env := newConsentEnv(t, false)
	if got := sendJSON(t, env.app, env.serviceToken(t, "place", consent.RoleRecord), fiber.MethodPost, "/v1/consents", `{"purpose":"event_invitations","email":"a@example.com"}`); got.status != fiber.StatusServiceUnavailable {
		t.Fatalf("record while off %d", got.status)
	}
	if page := env.form(t, fiber.MethodGet, consent.WithdrawPath+"?token=x", ""); page.status != fiber.StatusServiceUnavailable {
		t.Fatalf("page while off %d", page.status)
	}
	got := sendJSON(t, env.app, env.operator(t), fiber.MethodPost, "/v1/events/"+env.eventID+"/applications/guest",
		`{"firstName":"A","lastName":"B","email":"a@example.com","consents":["event_invitations"]}`)
	if got.status != fiber.StatusCreated || env.count(t, `true`) != 0 {
		t.Fatalf("guest apply while off %d %v", got.status, got.body)
	}
}
