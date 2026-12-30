package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type handlerLists struct {
	mu      sync.Mutex
	creates int
	names   map[uuid.UUID]string
	recs    map[uuid.UUID][]mail.ListRecipient
}

func newHandlerLists() *handlerLists {
	return &handlerLists{names: map[uuid.UUID]string{}, recs: map[uuid.UUID][]mail.ListRecipient{}}
}

func (m *handlerLists) CreateList(_ context.Context, name string) (uuid.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.creates++
	id := uuid.New()
	m.names[id] = name
	m.recs[id] = nil
	return id, nil
}

func (m *handlerLists) GetList(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.names[id]; !ok {
		return mail.ErrListNotFound
	}
	return nil
}

func (m *handlerLists) DeleteList(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.names[id]; !ok {
		return mail.ErrListNotFound
	}
	delete(m.names, id)
	delete(m.recs, id)
	return nil
}

func (m *handlerLists) Recipients(_ context.Context, id uuid.UUID) ([]mail.ListRecipient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]mail.ListRecipient{}, m.recs[id]...), nil
}

func (m *handlerLists) AddRecipient(_ context.Context, id uuid.UUID, r mail.ListRecipient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.ID = uuid.New()
	m.recs[id] = append(m.recs[id], r)
	return nil
}

func (m *handlerLists) RemoveRecipient(_ context.Context, listID, recipientID uuid.UUID) error {
	return nil
}

func mailApp(t *testing.T, ident authn.Identity, events event.Store, tickets ticket.Store, users *user.MemoryStore, lists mail.Lists) *fiber.App {
	t.Helper()
	h := NewEventMailHandler(eventmail.New(events, tickets, users, lists, authz.NewAuthorizer(authz.DefaultPolicy()), eventmail.NewMemorySnapshotStore()))
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(func(c fiber.Ctx) error {
		if ident.ID != uuid.Nil || len(ident.Groups) > 0 {
			c.Locals(authn.LocalsIdentity, ident)
		}
		return c.Next()
	})
	app.Post("/v1/events/:eventId/mail-list", h.Sync)
	return app
}

func TestEventMailListCreatesOnceForApplicants(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	lists := newHandlerLists()
	ev, err := events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tickets.Create(t.Context(), ticket.Ticket{
		EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestEmail: "ada@example.com",
	}); err != nil {
		t.Fatal(err)
	}
	ident := weblabLeader()
	app := mailApp(t, ident, events, tickets, users, lists)
	path := "/v1/events/" + ev.ID.String() + "/mail-list"
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var first eventmail.Result
	if err := json.NewDecoder(resp.Body).Decode(&first); err != nil {
		t.Fatal(err)
	}
	if first.MailListID == uuid.Nil || first.RecipientCount != 1 || first.Name != "WEBLAB SkyDays" {
		t.Fatalf("first %+v", first)
	}
	resp, err = app.Test(httptest.NewRequest(fiber.MethodPost, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var second eventmail.Result
	if err := json.NewDecoder(resp.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	if second.MailListID != first.MailListID {
		t.Fatalf("list %v vs %v", second.MailListID, first.MailListID)
	}
	if lists.creates != 1 {
		t.Fatalf("creates %d", lists.creates)
	}
}

func TestEventMailListCanSyncOnlySelectedApplicants(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	lists := newHandlerLists()
	ev, err := events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := tickets.Create(t.Context(), ticket.Ticket{
		EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Ada", GuestEmail: "ada@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tickets.Create(t.Context(), ticket.Ticket{
		EventID: ev.ID, TicketType: ticket.Guest, GuestFirstName: "Grace", GuestEmail: "grace@example.com",
	}); err != nil {
		t.Fatal(err)
	}
	app := mailApp(t, weblabLeader(), events, tickets, users, lists)
	path := "/v1/events/" + ev.ID.String() + "/mail-list"
	allResponse, err := app.Test(httptest.NewRequest(fiber.MethodPost, path, nil))
	if err != nil {
		t.Fatal(err)
	}
	if allResponse.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(allResponse.Body)
		t.Fatalf("all status %d body %s", allResponse.StatusCode, raw)
	}
	var all eventmail.Result
	if err := json.NewDecoder(allResponse.Body).Decode(&all); err != nil {
		t.Fatal(err)
	}
	body := strings.NewReader(`{"ticketIds":["` + selected.ID.String() + `"]}`)
	req := httptest.NewRequest(fiber.MethodPost, path, body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, raw)
	}
	var result eventmail.Result
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.RecipientCount != 1 {
		t.Fatalf("recipients %d", result.RecipientCount)
	}
	if result.MailListID == all.MailListID {
		t.Fatal("selected recipients reused the mutable event list")
	}
	if len(lists.recs[all.MailListID]) != 2 {
		t.Fatalf("event recipients %+v", lists.recs[all.MailListID])
	}
	recipients := lists.recs[result.MailListID]
	if len(recipients) != 1 || recipients[0].Email != "ada@example.com" {
		t.Fatalf("recipients %+v", recipients)
	}
	stored, err := events.Get(t.Context(), ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.MailListID == nil || *stored.MailListID != all.MailListID {
		t.Fatalf("stored mail list %v, want %v", stored.MailListID, all.MailListID)
	}
}

func TestEventMailListProblemCodes(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	ev, err := events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/events/" + ev.ID.String() + "/mail-list"
	tickets := ticket.NewMemoryStore()
	users := user.NewMemoryStore()
	lists := newHandlerLists()
	app := mailApp(t, weblabLeader(), events, tickets, users, lists)

	anon := mailApp(t, authn.Identity{}, events, tickets, users, lists)
	wantCode(t, "signed out", callCoded(t, anon, fiber.MethodPost, path, ""), fiber.StatusUnauthorized, "")
	missing := "/v1/events/" + uuid.NewString() + "/mail-list"
	wantCode(t, "missing event", callCoded(t, app, fiber.MethodPost, missing, ""), fiber.StatusNotFound, "")

	got := callCoded(t, app, fiber.MethodPost, "/v1/events/bad/mail-list", "")
	wantCode(t, "event id", got, fiber.StatusBadRequest, "invalid_id")
	if got.body["param"] != "eventId" {
		t.Fatalf("param: %s", got.raw)
	}
	id := `"` + uuid.NewString() + `"`
	thousand := strings.Repeat(id+",", 999) + id
	for _, body := range []string{
		`{"ticketIds":`, `{}`, `{"ticketIds":null}`, `{"ticketIds":[]}`, `{"ticketIds":["bad"]}`,
		`{"ticketIds":[` + thousand + `,` + id + `]}`,
	} {
		wantCode(t, "bad selection", callCoded(t, app, fiber.MethodPost, path, body), fiber.StatusBadRequest, "invalid_body")
	}
	for _, ids := range []string{id, thousand} {
		got = callCoded(t, app, fiber.MethodPost, path, `{"ticketIds":[`+ids+`]}`)
		wantCode(t, "empty selection result", got, fiber.StatusUnprocessableEntity, "no_mail_recipients")
		if got.body["title"] != "No mail recipients" {
			t.Fatalf("title: %s", got.raw)
		}
	}
	if lists.creates != 0 {
		t.Fatalf("created %d lists for refused selections", lists.creates)
	}
	unconfigured := mailApp(t, weblabLeader(), events, tickets, users, nil)
	got = callCoded(t, unconfigured, fiber.MethodPost, path, "")
	wantCode(t, "unconfigured", got, fiber.StatusServiceUnavailable, "mail_unavailable")
	if got.body["title"] != "SkyNotify is not configured" {
		t.Fatalf("title: %s", got.raw)
	}
}

func TestEventMailListForbiddenForMember(t *testing.T) {
	t.Parallel()
	events := event.NewMemoryStore()
	ev, err := events.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	member := authn.Identity{ID: uuid.MustParse("33333333-3333-3333-3333-333333333333"), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	app := mailApp(t, member, events, ticket.NewMemoryStore(), user.NewMemoryStore(), newHandlerLists())
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/mail-list", strings.NewReader("")))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusForbidden {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

// Exercise SkyNotify's error decoding without a network listener.
type mailListRefusal int

func (status mailListRefusal) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL.Path != "/v1/mailing_lists" || req.Method != http.MethodPost {
		return nil, fmt.Errorf("unexpected %s %s", req.Method, req.URL.Path)
	}
	return &http.Response{
		StatusCode: int(status),
		Body:       io.NopCloser(strings.NewReader(`{"code":"private_code","error":"private_error","detail":"private_detail"}`)),
	}, nil
}

func TestEventMailListSkyNotifyForbiddenIs403(t *testing.T) {
	t.Parallel()

	events := event.NewMemoryStore()
	ev, err := events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	lists := &mail.SkyNotify{
		BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("tok"),
		HTTP: &http.Client{Transport: mailListRefusal(http.StatusForbidden)},
	}
	app := mailApp(t, weblabLeader(), events, ticket.NewMemoryStore(), user.NewMemoryStore(), lists)
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/mail-list", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusForbidden {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content-type %q", ct)
	}
	var problem map[string]any
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatal(err)
	}
	if problem["status"] != float64(fiber.StatusForbidden) || problem["code"] != nil || strings.Contains(string(body), "private_") {
		t.Fatalf("problem %+v", problem)
	}
	detail, _ := problem["detail"].(string)
	if !strings.Contains(detail, "skynotify:lists:write") {
		t.Fatalf("detail %q", detail)
	}
}

func TestEventMailListSkyNotifyOtherStatusIs502(t *testing.T) {
	t.Parallel()

	events := event.NewMemoryStore()
	ev, err := events.Create(t.Context(), event.Event{Name: "SkyDays", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	lists := &mail.SkyNotify{
		BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("tok"),
		HTTP: &http.Client{Transport: mailListRefusal(http.StatusServiceUnavailable)},
	}
	app := mailApp(t, weblabLeader(), events, ticket.NewMemoryStore(), user.NewMemoryStore(), lists)
	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/v1/events/"+ev.ID.String()+"/mail-list", nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusBadGateway {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var problem map[string]any
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatal(err)
	}
	if problem["title"] != "Bad Gateway" || problem["code"] != "mail_upstream_refused" {
		t.Fatalf("problem: %s", body)
	}
	if _, present := problem["upstreamCode"]; present || strings.Contains(string(body), "private_") {
		t.Fatalf("unexpected upstream data: %s", body)
	}
	detail, _ := problem["detail"].(string)
	if !strings.Contains(detail, "status 503") || strings.Contains(detail, "/v1/") {
		t.Fatalf("detail %q", detail)
	}
}
