package handlers

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// GET /v1/events/{eventId}/door-staff over HTTP: the names and
// e-mails with the pictures at their public addresses, not cached; a bad id is
// 400, no sign-in 401, a member, the door staff and DK 403 and a draft the
// caller may not see 404. A refusal, and the Event the door staff reads, never
// carry the e-mail: who may not change the list does not read it anywhere.
func TestDoorStaffRoute(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	if _, _, err := user.NewService(e.users).Ensure(t.Context(), draftDoor.ID, user.Profile{
		Email: "elif@example.com", FirstName: "Elif", LastName: "Kaya",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.users.UpdateProfile(t.Context(), user.User{ID: draftDoor.ID, FirstName: "Elif", LastName: "Kaya",
		ProfilePictureURL: "profiles/elif.webp"}); err != nil {
		t.Fatal(err)
	}
	h := NewTicketHandler(ticket.NewService(e.tickets, e.events, authz.NewAuthorizer(authz.DefaultPolicy()), e.users)).
		WithMediaAddresses(func() media.Addresses { return media.Addresses{Base: "https://cdn.example.test"} })
	get := func(ident authn.Identity, eventID string) (int, string, string) {
		t.Helper()
		app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
		app.Use(func(c fiber.Ctx) error {
			if ident.ID != uuid.Nil {
				c.Locals(authn.LocalsIdentity, ident)
			}
			return c.Next()
		})
		app.Get("/v1/events/:eventId/door-staff", h.DoorStaff)
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, "/v1/events/"+eventID+"/door-staff", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header.Get(fiber.HeaderCacheControl), string(raw)
	}

	for name, eventID := range map[string]string{"published": e.published.ID.String(), "the Leader's own draft": e.draft.ID.String()} {
		status, cache, raw := get(draftEditor, eventID)
		if status != fiber.StatusOK || cache != "no-store" {
			t.Fatalf("%s: %d %q %s", name, status, cache, raw)
		}
		var body struct{ Items []map[string]any }
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Items) != 1 {
			t.Fatalf("%s: %s", name, raw)
		}
		got := body.Items[0]
		if len(got) != 5 || got["id"] != draftDoor.ID.String() || got["name"] != "Elif Kaya" || got["email"] != "elif@example.com" || got["status"] != "active" ||
			got["profilePictureUrl"] != "https://cdn.example.test/profiles/elif.webp" {
			t.Errorf("%s: %v", name, got)
		}
	}
	for name, tc := range map[string]struct {
		ident   authn.Identity
		eventID string
		want    int
	}{
		"a bad id":                   {draftEditor, "nope", fiber.StatusBadRequest},
		"no sign-in":                 {draftAnon, e.published.ID.String(), fiber.StatusUnauthorized},
		"a member":                   {draftMember, e.published.ID.String(), fiber.StatusForbidden},
		"the door staff":             {draftDoor, e.published.ID.String(), fiber.StatusForbidden},
		"DK":                         {draftDK, e.published.ID.String(), fiber.StatusForbidden},
		"another team's Leader":      {draftOtherLeader, e.published.ID.String(), fiber.StatusForbidden},
		"a draft of another team":    {draftEditor, e.otherDraft.ID.String(), fiber.StatusNotFound},
		"an Event that is not there": {draftEditor, uuid.NewString(), fiber.StatusNotFound},
	} {
		if status, _, raw := get(tc.ident, tc.eventID); status != tc.want || strings.Contains(raw, "elif@example.com") {
			t.Errorf("%s: %d %s, want %d and no e-mail", name, status, raw, tc.want)
		}
	}
	own := draftCall(t, e.app(t, draftDoor), fiber.MethodGet, "/v1/events/"+e.published.ID.String(), "")
	if own.status != fiber.StatusOK || strings.Contains(string(own.raw), "elif@example.com") || own.body["doorStaffIds"] != nil {
		t.Errorf("the door staff's Event: %d %s", own.status, own.raw)
	}
}

// A new door staff with no active account: 400 door_staff_invalid with whom
// to take off the list, not a 403 that reads as a missing right.
func TestDoorStaffWithoutAccountIsNamed(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	nobody := uuid.New()
	svc := event.NewServiceWithOptions(e.events, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{
		OpenAccount: ticket.AccountOpener(e.users, identity.NewMemory()),
	})
	app := fiber.New(fiber.Config{ErrorHandler: ErrorHandler})
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, draftEditor)
		return c.Next()
	})
	app.Patch("/v1/events/:id", NewEventHandler(svc).Patch)
	got := draftCall(t, app, fiber.MethodPatch, "/v1/events/"+e.published.ID.String(),
		`{"doorStaffIds":["`+draftDoor.ID.String()+`","`+nobody.String()+`"]}`)
	if got.status != fiber.StatusBadRequest || got.body["code"] != "door_staff_invalid" ||
		got.body["reason"] != "inactive_person" || got.body["userId"] != nobody.String() {
		t.Fatalf("%d %s", got.status, got.raw)
	}
}
