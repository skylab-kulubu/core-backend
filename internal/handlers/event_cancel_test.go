package handlers

import (
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// Cancelling an Event (ADR 0066): who may, on what, and what a
// cancelled Event still does.

func TestEventCancelWhoAndWhen(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	pub, draft, other := e.published.ID.String(), e.draft.ID.String(), e.otherDraft.ID.String()
	for _, tc := range []struct {
		name   string
		ident  authn.Identity
		path   string
		body   string
		status int
		code   string
	}{
		{"signed out", draftAnon, pub, "", fiber.StatusUnauthorized, ""},
		{"team member", draftMember, pub, "", fiber.StatusForbidden, ""},
		{"DK reads, does not cancel", draftDK, pub, "", fiber.StatusForbidden, ""},
		{"door staff", draftDoor, pub, "", fiber.StatusForbidden, ""},
		{"draft is deleted, not cancelled", draftEditor, draft, "", fiber.StatusConflict, "event_not_published"},
		{"another team's draft does not exist", draftEditor, other, "", fiber.StatusNotFound, ""},
		{"reason too long", draftEditor, pub, `{"reason":"` + strings.Repeat("ç", event.CancelReasonMax+1) + `"}`, fiber.StatusBadRequest, "cancel_reason_too_long"},
		{"member with long reason", draftMember, pub, `{"reason":"` + strings.Repeat("ç", event.CancelReasonMax+1) + `"}`, fiber.StatusForbidden, ""},
		{"malformed body", draftEditor, pub, `{"reason":5}`, fiber.StatusBadRequest, "invalid_body"},
	} {
		got := draftCall(t, e.app(t, tc.ident), fiber.MethodPost, "/v1/events/"+tc.path+"/cancel", tc.body)
		if code, _ := problemCodeOf(got); got.status != tc.status || code != codeOf(tc.status, tc.code) {
			t.Errorf("%s: %d %q, want %d %q %s", tc.name, got.status, code, tc.status, tc.code, got.raw)
		}
	}
	// Still published after every refusal.
	if got := draftCall(t, e.app(t, draftAnon), fiber.MethodGet, "/v1/events/"+pub, ""); got.body["status"] != "published" {
		t.Fatalf("after refusals %s", got.raw)
	}

	editor := e.app(t, draftEditor)
	first := draftCall(t, editor, fiber.MethodPost, "/v1/events/"+pub+"/cancel", `{"reason":"  Hava koşulları nedeniyle  ","notifyTicketHolders":true}`)
	if first.status != fiber.StatusOK || first.body["status"] != "cancelled" || first.body["active"] != false ||
		first.body["cancelReason"] != "Hava koşulları nedeniyle" || first.body["cancelledAt"] == nil || first.body["cancelNotifiedAt"] == nil {
		t.Fatalf("cancel %d %s", first.status, first.raw)
	}
	again := draftCall(t, editor, fiber.MethodPost, "/v1/events/"+pub+"/cancel", "")
	if again.status != fiber.StatusOK || again.body["cancelledAt"] != first.body["cancelledAt"] || again.body["cancelReason"] != first.body["cancelReason"] {
		t.Fatalf("idempotent %d %s", again.status, again.raw)
	}
	if mails := e.events.StatusMails(e.published.ID); len(mails) != 1 || mails[0].Kind != event.StatusMailCancelled {
		t.Fatalf("queued mails %+v", mails)
	}
	// Publish and unpublish refuse a cancelled Event, as before.
	for _, change := range []string{"publish", "unpublish"} {
		if got := draftCall(t, editor, fiber.MethodPost, "/v1/events/"+pub+"/"+change, ""); got.status != fiber.StatusConflict {
			t.Fatalf("%s %d %s", change, got.status, got.raw)
		}
	}

	// An ended Event is not cancelled.
	past := time.Now().Add(-72 * time.Hour)
	ended, err := e.events.Create(t.Context(), event.Event{Name: "Bitti", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &past})
	if err != nil {
		t.Fatal(err)
	}
	if got := draftCall(t, editor, fiber.MethodPost, "/v1/events/"+ended.ID.String()+"/cancel", ""); got.status != fiber.StatusConflict || got.body["code"] != "event_ended" {
		t.Fatalf("ended %d %s", got.status, got.raw)
	}
	// An undated one never ends, so it is cancelled.
	undated, err := e.events.Create(t.Context(), event.Event{Name: "Tarihsiz", Location: "YTÜ", OwnerTeam: "WEBLAB"})
	if err != nil {
		t.Fatal(err)
	}
	// No body: an older client starts no mail.
	if got := draftCall(t, editor, fiber.MethodPost, "/v1/events/"+undated.ID.String()+"/cancel", ""); got.status != fiber.StatusOK || got.body["cancelReason"] != nil || got.body["cancelNotifiedAt"] != nil {
		t.Fatalf("undated %d %s", got.status, got.raw)
	}
	if mails := e.events.StatusMails(undated.ID); len(mails) != 0 {
		t.Fatalf("queued without notify %+v", mails)
	}
}

// A cancelled Event stays visible; nobody new registers or checks in; the
// door apps leave it out; nothing it held is deleted.
func TestCancelledEventWritesAndReads(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	ctx := t.Context()
	pub, sess := e.published.ID.String(), e.pubSession.ID.String()
	held, err := e.tickets.Create(ctx, ticket.Ticket{EventID: e.published.ID, TicketType: ticket.Registered, OwnerID: &draftMember.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := draftCall(t, e.app(t, draftDoor), fiber.MethodPost, "/v1/tickets/"+held.ID.String()+"/sessions/"+sess+"/check-in", ""); got.status != fiber.StatusCreated {
		t.Fatalf("check-in before %d %s", got.status, got.raw)
	}
	before, err := e.tickets.ListByEvent(ctx, e.published.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := draftCall(t, e.app(t, draftEditor), fiber.MethodPost, "/v1/events/"+pub+"/cancel", `{"reason":"Ertelendi"}`); got.status != fiber.StatusOK {
		t.Fatalf("cancel %d %s", got.status, got.raw)
	}

	type want struct {
		status       int
		code, reason string
	}
	registration := want{fiber.StatusConflict, "event_cancelled", ""}
	closed := want{fiber.StatusForbidden, "session_closed", "event_cancelled"}
	other := uuid.MustParse("c1000000-0000-0000-0000-0000000000aa")
	seedTicketUser(t, e.users, other)
	for _, tc := range []struct {
		name, method, path, body string
		ident                    authn.Identity
		want                     want
	}{
		{"apply me", fiber.MethodPost, "/v1/events/" + pub + "/applications/me", "", draftOtherLeader, registration},
		{"apply guest", fiber.MethodPost, "/v1/events/" + pub + "/applications/guest", `{"firstName":"Ada","lastName":"Lovelace","email":"yeni@example.com"}`, draftAnon, registration},
		{"add a person from the panel", fiber.MethodPost, "/v1/events/" + pub + "/applications/users/" + other.String(), "", draftEditor, registration},
		{"check in me", fiber.MethodPost, "/v1/sessions/" + sess + "/check-in/me", "", draftMember, closed},
		{"check in a ticket", fiber.MethodPost, "/v1/tickets/" + held.ID.String() + "/sessions/" + sess + "/check-in", "", draftDoor, closed},
		{"guest check-in", fiber.MethodPost, "/v1/sessions/" + sess + "/check-in/guest", `{"email":"ada@example.com"}`, draftAnon, closed},
		{"door QR", fiber.MethodPost, "/v1/sessions/" + sess + "/door-qr", "", draftEditor, closed},
		{"resolve", fiber.MethodPost, "/v1/sessions/" + sess + "/check-in/resolve", `{"personId":"` + draftMember.ID.String() + `"}`, draftDoor, closed},
		{"read", fiber.MethodGet, "/v1/events/" + pub, "", draftAnon, want{status: fiber.StatusOK}},
		{"door activity", fiber.MethodGet, "/v1/sessions/" + sess + "/check-ins", "", draftDoor, want{status: fiber.StatusOK}},
		{"applicants", fiber.MethodGet, "/v1/events/" + pub + "/tickets", "", draftEditor, want{status: fiber.StatusOK}},
	} {
		got := draftCall(t, e.app(t, tc.ident), tc.method, tc.path, tc.body)
		code, reason := problemCodeOf(got)
		if got.status != tc.want.status || code != tc.want.code || reason != tc.want.reason {
			t.Errorf("%s: %d %q %q, want %+v %s", tc.name, got.status, code, reason, tc.want, got.raw)
		}
	}

	if names := listedNames(t, draftCall(t, e.app(t, draftAnon), fiber.MethodGet, "/v1/events/active", "")); len(names) != 0 {
		t.Errorf("active list %v", names)
	}
	if names := listedNames(t, draftCall(t, e.app(t, draftAnon), fiber.MethodGet, "/v1/events", "")); len(names) != 0 {
		t.Errorf("signed-out list %v", names)
	}
	if names := listedNames(t, draftCall(t, e.app(t, draftMember), fiber.MethodGet, "/v1/events", "")); len(names) != 1 || names[0] != "Yayında" {
		t.Errorf("signed-in list %v", names)
	}
	if names := listedNames(t, draftCall(t, e.app(t, draftDoor), fiber.MethodGet, "/v1/door/events", "")); len(names) != 0 {
		t.Errorf("door events %v", names)
	}

	after, err := e.tickets.ListByEvent(ctx, e.published.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("tickets %d → %d", len(before), len(after))
	}
	if checkedIn, err := e.tickets.HasCheckIn(ctx, held.ID, e.pubSession.ID); err != nil || !checkedIn {
		t.Fatalf("check-in kept %v %v", checkedIn, err)
	}
}

func TestEventCancelReasonLimit(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	app := e.app(t, draftEditor)
	path := "/v1/events/" + e.published.ID.String()
	limit := strings.Repeat("ç", event.CancelReasonMax)
	for _, tc := range []struct{ method, path, field string }{
		{fiber.MethodPost, path + "/cancel", "reason"},
		{fiber.MethodPut, path, "cancelReason"},
	} {
		got := callCoded(t, app, tc.method, tc.path, `{"`+tc.field+`":"`+limit+`ç"}`)
		wantCode(t, tc.method, got, fiber.StatusBadRequest, "cancel_reason_too_long")
		if got.body["max"] != float64(event.CancelReasonMax) || strings.Contains(got.raw, limit) {
			t.Fatalf("%s: want the limit only, got %s", tc.method, got.raw)
		}
		ok := callCoded(t, app, tc.method, tc.path, `{"`+tc.field+`":"  `+limit+`  "}`)
		if ok.status != fiber.StatusOK || ok.body["cancelReason"] != limit {
			t.Fatalf("%s: want trimmed reason at limit, got %d %s", tc.method, ok.status, ok.raw)
		}
	}
}

func TestEventCancelRequestCodes(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	app := e.app(t, draftEditor)
	for _, action := range []string{"/cancel", "/uncancel"} {
		got := callCoded(t, app, fiber.MethodPost, "/v1/events/bad"+action, "")
		wantCode(t, action, got, fiber.StatusBadRequest, "invalid_id")
		if got.body["param"] != "id" {
			t.Fatalf("%s: %s", action, got.raw)
		}
		got = callCoded(t, app, fiber.MethodPost, "/v1/events/"+e.published.ID.String()+action, `{"notifyTicketHolders":1}`)
		wantCode(t, action, got, fiber.StatusBadRequest, "invalid_body")
	}
}

// A cancelled Event's reason is edited with PATCH (orchestrator,
// 2026-10-20); on an Event that is not cancelled the field is ignored, as
// the status is. A second cancel keeps the first reason.
func TestCancelReasonIsEditedByPatch(t *testing.T) {
	t.Parallel()
	store := event.NewMemoryStore()
	start := time.Now().Add(48 * time.Hour)
	ev, err := store.Create(t.Context(), event.Event{Name: "Hack", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &start, Ranked: true})
	if err != nil {
		t.Fatal(err)
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	h := NewEventHandler(event.NewService(store, az))
	app := func(ident authn.Identity) *fiber.App {
		a := fiber.New()
		a.Use(func(c fiber.Ctx) error {
			c.Locals(authn.LocalsIdentity, ident)
			return c.Next()
		})
		a.Patch("/v1/events/:id", h.Update)
		a.Post("/v1/events/:id/cancel", h.Cancel)
		return a
	}
	leader, member := app(weblabLeader()), app(draftMember)
	path := "/v1/events/" + ev.ID.String()

	if status, got := sendEventJSON(t, leader, fiber.MethodPatch, path, `{"cancelReason":"Erken"}`); status != fiber.StatusOK || got["cancelReason"] != nil {
		t.Fatalf("published: %d %v", status, got)
	}
	if status, got := sendEventJSON(t, leader, fiber.MethodPost, path+"/cancel", `{"reason":"Hava"}`); status != fiber.StatusOK || got["cancelReason"] != "Hava" {
		t.Fatalf("cancel: %d %v", status, got)
	}
	for _, step := range []struct {
		body   string
		status int
		reason any
	}{
		{`{"cancelReason":"  Hava koşulları nedeniyle  "}`, fiber.StatusOK, "Hava koşulları nedeniyle"},
		{`{"name":"Hack 2"}`, fiber.StatusOK, "Hava koşulları nedeniyle"},
		{`{"cancelReason":"` + strings.Repeat("a", event.CancelReasonMax+1) + `"}`, fiber.StatusBadRequest, nil},
		{`{"cancelReason":null}`, fiber.StatusOK, nil},
		{`{"cancelReason":"Ertelendi"}`, fiber.StatusOK, "Ertelendi"},
	} {
		status, got := sendEventJSON(t, leader, fiber.MethodPatch, path, step.body)
		if status != step.status {
			t.Fatalf("%s: %d %v", step.body, status, got)
		}
		if status == fiber.StatusBadRequest && (got["code"] != "cancel_reason_too_long" || got["max"] != float64(event.CancelReasonMax)) {
			t.Fatalf("cancelReason: %v", got)
		}
		if status == fiber.StatusOK && (got["cancelReason"] != step.reason || got["status"] != "cancelled" || got["ranked"] != true) {
			t.Fatalf("%s: %v", step.body, got)
		}
	}
	if status, got := sendEventJSON(t, leader, fiber.MethodPost, path+"/cancel", `{"reason":"Başka"}`); status != fiber.StatusOK || got["cancelReason"] != "Ertelendi" {
		t.Fatalf("second cancel: %d %v", status, got)
	}
	if status, got := sendEventJSON(t, member, fiber.MethodPatch, path, `{"cancelReason":"x"}`); status != fiber.StatusForbidden {
		t.Fatalf("member: %d %v", status, got)
	}
}
