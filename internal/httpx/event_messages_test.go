package httpx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Only storage, audit persistence and token parsing are in memory. The
// router, account gate, authorization and message service are the real ones.
type messageStore struct {
	ev             event.Event
	now            time.Time
	message        eventmessage.Message
	key            string
	actions        []teamaudit.Action
	groups         map[uuid.UUID][]eventmessage.Group
	limited, empty bool
	directory      bool
	reads          int
}

func (s *messageStore) WithEvent(_ context.Context, id uuid.UUID, _ bool, f func(eventmessage.Tx) error) error {
	s.reads++
	if id != s.ev.ID {
		return eventmessage.ErrNotFound
	}
	return f(s)
}
func (s *messageStore) Event() event.Event { return s.ev }
func (s *messageStore) Now() time.Time     { return s.now }
func (s *messageStore) Replay(_ context.Context, actor uuid.UUID, hash string) (eventmessage.Message, bool, error) {
	return s.message, actor == s.message.CreatedBy && hash == s.key, nil
}
func (s *messageStore) History(context.Context) ([]eventmessage.Schedule, error) {
	var history []eventmessage.Schedule
	if s.limited {
		for range 5 {
			history = append(history, eventmessage.Schedule{Status: eventmessage.Sent, CreatedAt: s.now.Add(-24*time.Hour + 1100*time.Millisecond)})
		}
	}
	return history, nil
}
func (s *messageStore) Insert(_ context.Context, actor uuid.UUID, hash string, d eventmessage.Draft) (eventmessage.Message, error) {
	s.key = hash
	s.message = eventmessage.Message{ID: uuid.New(), EventID: s.ev.ID, CreatedBy: actor, CreatorName: "Private Author", Draft: d, Schedule: eventmessage.Schedule{CreatedAt: s.now, Status: eventmessage.Queued}}
	return s.message, nil
}
func (s *messageStore) LockMessage(_ context.Context, id uuid.UUID) (eventmessage.Message, error) {
	if id != s.message.ID {
		return eventmessage.Message{}, eventmessage.ErrNotFound
	}
	return s.message, nil
}
func (s *messageStore) Cancel(context.Context, uuid.UUID) error {
	return s.message.Schedule.Cancel(s.now)
}
func (s *messageStore) List(context.Context) ([]eventmessage.Message, error) {
	if s.message.ID == uuid.Nil {
		return nil, nil
	}
	return []eventmessage.Message{s.message}, nil
}
func (s *messageStore) Delivered(context.Context, []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	return nil, nil
}

// Current gives each holder one registered Ticket per group. The real
// recipient rule decides what the routes see.
func (s *messageStore) Current(_ context.Context, id uuid.UUID, _ []eventmessage.Group) (eventmessage.Snapshot, error) {
	if s.directory {
		return eventmessage.Snapshot{}, commpref.ErrAddressDirectoryUnavailable
	}
	snap := eventmessage.Snapshot{Owners: map[uuid.UUID]user.User{}}
	if s.empty {
		return snap, nil
	}
	for sub, groups := range s.groups {
		snap.Owners[sub] = user.User{ID: sub, AccountState: user.AccountActive}
		for _, g := range groups {
			owner := sub
			snap.Tickets = append(snap.Tickets, ticket.Ticket{ID: uuid.New(), EventID: id, TicketType: ticket.Registered, OwnerID: &owner, Status: ticket.Status(g)})
		}
	}
	return snap, nil
}
func (s *messageStore) BeginEventAudit(ctx context.Context, p authz.Principal, ev event.Event, action teamaudit.Action) (*ticket.EventAudit, error) {
	actor, ok := teamaudit.ActorFrom(ctx)
	if !ok || actor.ID.String() != p.ID || actor.Client != "panel" || ev.ID != s.ev.ID {
		return nil, teamaudit.ErrUnavailable
	}
	s.actions = append(s.actions, action)
	return new(ticket.EventAudit), nil
}

const messageJSON = `{"title":"Salon","body":"D-Blok 💬","audience":["active"],"aboutThisEvent":true}`

type messageAPI struct {
	*messageStore
	app  *fiber.App
	gate *httpAccessGate
	svc  *eventmessage.Service
	path string
}

func newMessageAPI(on bool) *messageAPI {
	leader := "/UYELER/ARGE/WEBLAB/LIDERLER"
	people := map[string]authn.Identity{
		"leader":  {ID: uuid.New(), Groups: []string{leader}, Client: "panel"},
		"reader":  {ID: uuid.New(), Groups: []string{leader, "/UYELER/DK"}, Client: "panel"},
		"service": {ID: uuid.New(), Groups: []string{leader}, Client: "forms", ServiceAccount: true},
		"holder":  {ID: uuid.New()}, "waiting": {ID: uuid.New()}, "door": {ID: uuid.New()},
		"overage": {ID: uuid.New(), GroupOverage: true},
	}
	policy := authz.DefaultPolicy()
	policy.EventMessages = on
	az := authz.NewAuthorizer(policy)
	deps := memoryDepsDecidedBy(identity.NewMemory(), identity.Options{}, az)
	gate := &httpAccessGate{decision: accessgate.Allowed}
	deps.AccountAccessGate = gate
	deps.ParseToken = func(token string) (authn.Identity, error) {
		if person, ok := people[token]; ok {
			return person, nil
		}
		return authn.Identity{}, authn.ErrInvalidToken
	}
	store := &messageStore{
		ev:     event.Event{ID: uuid.New(), OwnerTeam: "WEBLAB", Status: event.StatusPublished, DoorStaffIDs: []uuid.UUID{people["door"].ID}},
		now:    time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC),
		groups: map[uuid.UUID][]eventmessage.Group{people["holder"].ID: {eventmessage.Active}, people["waiting"].ID: {eventmessage.Waitlisted}},
	}
	svc := &eventmessage.Service{Store: store, Audit: store, Authz: az, Audience: store}
	if on {
		deps.EventMessages = svc
	}
	return &messageAPI{store, httpx.New(deps), gate, svc, "/v1/events/" + store.ev.ID.String() + "/messages"}
}

func (a *messageAPI) request(t *testing.T, who, method, path, body, key string, want int, code string) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSON)
	if who != "" {
		req.Header.Set(fiber.HeaderAuthorization, "Bearer "+who)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := a.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s %s %s got %d, want %d (%s)", who, method, path, resp.StatusCode, want, code)
	}
	docPath := "/events/{eventId}/messages"
	if strings.HasSuffix(path, "/cancel") {
		docPath += "/{messageId}/cancel"
	}
	if want == 503 && who == "overage" {
		return nil
	}
	raw := documentedResponse(t, method, docPath, resp)
	if (want < 300 || want == http.StatusRequestEntityTooLarge) && resp.Header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Fatal("cacheable message")
	}
	if want >= 400 {
		var problem struct {
			Code   string
			Fields []string
		}
		if json.Unmarshal(raw, &problem) != nil || (code != "" && problem.Code != code) || strings.Contains(string(raw), "D-Blok") || strings.Contains(string(raw), "Private Author") {
			t.Fatalf("unexpected problem %s", raw)
		}
		if code == "event_message_invalid" && strings.Join(problem.Fields, ",") != "title,audience" {
			t.Fatalf("fields %v", problem.Fields)
		}
		if want == 429 && resp.Header.Get(fiber.HeaderRetryAfter) != "2" {
			t.Fatal("Retry-After did not round up")
		}
	}
	return raw
}

func TestEventMessageRoutesAndProjections(t *testing.T) {
	a := newMessageAPI(true)
	send := func(body, key string, want int, code string) []byte {
		return a.request(t, "leader", http.MethodPost, a.path, body, key, want, code)
	}
	raw := send(messageJSON, "repeat", 201, "")
	var created map[string]any
	if err := json.Unmarshal(raw, &created); err != nil || len(created) != 7 {
		t.Fatalf("created %s", raw)
	}
	for _, key := range []string{"id", "title", "body", "audience", "status", "sendsAt", "createdAt"} {
		if created[key] == nil {
			t.Fatal(key)
		}
	}
	hash, _ := ticket.RequestHash("repeat")
	if a.key != hash || created["body"] != "D-Blok 💬" || created["status"] != "queued" || created["sendsAt"] != a.now.Add(time.Minute).Format(time.RFC3339) {
		t.Fatal("creation or key mismatch")
	}
	a.limited = true
	if second := send("{}", "repeat", 201, ""); string(second) != string(raw) || len(a.actions) != 1 || a.actions[0] != teamaudit.ActionEventMessageSend {
		t.Fatal("replay wrote a second time")
	}
	send(messageJSON, "different", 429, "event_message_rate_limited")
	list := func(who string) []map[string]any {
		raw := a.request(t, who, http.MethodGet, a.path, "", "", 200, "")
		var r struct{ Items []map[string]any }
		if err := json.Unmarshal(raw, &r); err != nil || r.Items == nil {
			t.Fatalf("list %s", raw)
		}
		return r.Items
	}
	if len(list("holder")) != 0 {
		t.Fatal("queued message visible to holder")
	}
	for _, who := range []string{"leader", "reader"} {
		full := list(who)
		if len(full) != 1 || full[0]["createdBy"] == nil || full[0]["counts"] == nil || full[0]["status"] != "queued" {
			t.Fatal("missing organizer fields")
		}
	}
	cancel := a.path + "/" + a.message.ID.String() + "/cancel"
	a.request(t, "reader", http.MethodPost, cancel, "", "", 403, "")
	a.request(t, "leader", http.MethodPost, cancel, "", "", 204, "")
	if len(a.actions) != 2 || a.actions[1] != teamaudit.ActionEventMessageCancel || a.message.Status != eventmessage.Cancelled {
		t.Fatal("cancellation or audit missing")
	}
	a.request(t, "leader", http.MethodPost, cancel, "", "", 409, "event_message_already_sending")
	a.message.Status = eventmessage.Sent
	a.message.SentAt = &a.now
	items := list("holder")
	if len(items) != 1 || len(items[0]) != 4 || items[0]["id"] != a.message.ID.String() || items[0]["title"] != "Salon" || items[0]["body"] != "D-Blok 💬" || items[0]["sentAt"] == nil {
		t.Fatal("invalid holder projection")
	}
	if len(list("waiting")) != 0 {
		t.Fatal("wrong audience")
	}
	clear(a.groups)
	a.request(t, "holder", http.MethodGet, a.path, "", "", 403, "")
}

func TestEventMessageRejectsAmbiguousBody(t *testing.T) {
	a := newMessageAPI(true)
	for _, extra := range []string{
		`"aboutThisEvent":null`, `"aboutThisEvent":true`, `"AboutThisEvent":true`,
		`"aboutThis\u0045vent":true`, `"audience":["waitlisted"]`, `"Title":"T"`, `"body":"B"`,
	} {
		raw := strings.TrimSuffix(messageJSON, "}") + "," + extra + "}"
		a.request(t, "leader", http.MethodPost, a.path, raw, "", 400, "invalid_body")
	}
	for _, raw := range []string{
		`{"title":null}`, `{"body":false}`, `{"audience":null}`, `{"audience":[null]}`,
		`{"audience":"active"}`, `{"aboutThisEvent":"true"}`, `{"aboutThisEvent":null}`,
	} {
		a.request(t, "leader", http.MethodPost, a.path, raw, "", 400, "invalid_body")
	}
	if a.reads != 0 || len(a.actions) != 0 {
		t.Fatal("malformed request reached the message service")
	}
	missing := strings.Replace(messageJSON, `,"aboutThisEvent":true`, "", 1)
	a.request(t, "leader", http.MethodPost, a.path, missing, "", 400, "event_message_statement_required")
	if len(a.actions) != 0 {
		t.Fatal("missing statement opened an audit row")
	}
}

func TestEventMessageGuardsAndProblems(t *testing.T) {
	off := newMessageAPI(false)
	a := newMessageAPI(true)
	for _, api := range []*messageAPI{off, a} {
		for _, method := range []string{http.MethodGet, http.MethodPost, "cancel"} {
			path, body := api.path, ""
			switch method {
			case "cancel":
				path += "/" + uuid.NewString() + "/cancel"
				method = http.MethodPost
			case http.MethodPost:
				body = messageJSON
			}
			if api == off {
				api.request(t, "leader", method, path, body, "", 404, "")
				continue
			}
			for who, status := range map[string]int{"": 401, "invalid": 401, "service": 403, "overage": 503, "door": 403} {
				api.request(t, who, method, path, body, "", status, "")
			}
			if method == http.MethodPost {
				api.gate.decision = accessgate.Allowed
				api.request(t, "leader", method, path, strings.Repeat("a", 16385), "", 413, "body_too_large")
			}
			api.gate.decision = accessgate.Blocked
			api.request(t, "leader", method, path, body, "", 401, "")
			api.gate.decision = accessgate.Allowed
			api.ev.ArchivedAt = &api.now
			api.request(t, "leader", method, path, body, "", 404, "")
			api.ev.ArchivedAt = nil
			api.ev.Status = event.StatusDraft
			api.request(t, "holder", method, path, body, "", 404, "")
			api.ev.Status = event.StatusPublished
		}
	}
	send := func(body, key string, want int, code string) {
		a.request(t, "leader", http.MethodPost, a.path, body, key, want, code)
	}
	a.request(t, "reader", http.MethodPost, a.path, "{}", strings.Repeat("k", 129), 403, "")
	a.request(t, "leader", http.MethodGet, "/v1/events/bad/messages", "", "", 400, "invalid_id")
	a.request(t, "leader", http.MethodPost, a.path+"/bad/cancel", "", "", 400, "invalid_id")
	for _, raw := range []string{"null", messageJSON + "}", messageJSON + "{}", `{"channel":"email"}`, `{"target":"other"}`, string([]byte{255})} {
		send(raw, "", 400, "invalid_body")
	}
	send(`{"body":"D-Blok"}`, "", 400, "event_message_invalid")
	send(strings.Replace(messageJSON, "true", "false", 1), "", 400, "event_message_statement_required")
	send("{}", strings.Repeat("k", 129), 400, "request_key_too_long")
	a.ev.Status = event.StatusDraft
	send(messageJSON, "", 409, "event_not_published")
	a.ev.Status = event.StatusCancelled
	send(messageJSON, "", 409, "event_cancelled")
	a.ev.Status = event.StatusPublished
	end := a.now.Add(-7 * 24 * time.Hour)
	a.ev.EndDate = &end
	send(messageJSON, "", 409, "event_ended")
	a.ev.EndDate = nil
	a.empty = true
	send(messageJSON, "", 409, "event_message_no_recipients")
	a.empty = false
	a.directory = true
	send(messageJSON, "", 503, "event_message_directory_unavailable")
	a.request(t, "holder", http.MethodGet, a.path, "", "", 503, "event_message_directory_unavailable")
	a.directory = false
	a.svc.Audit = nil
	send(messageJSON, "", 503, "audit_unavailable")
	if len(a.actions) != 0 || a.message.ID != uuid.Nil {
		t.Fatal("a refused request changed state")
	}
}
