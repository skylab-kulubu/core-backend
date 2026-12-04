package handlers

import (
	"context"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/feedback"
)

type fixedCounts struct{ counts feedback.Counts }

func (f fixedCounts) Counts(context.Context, uuid.UUID) (feedback.Counts, error) {
	return f.counts, nil
}

// GET /v1/events/{id}/feedback: the Event's editors and DK read the counts;
// a member does not; a draft is not there for who may not see it.
func TestFeedbackCountsEndpoint(t *testing.T) {
	t.Parallel()
	e := newDraftEnv(t)
	session := uuid.New()
	counter := fixedCounts{feedback.Counts{Event: feedback.Count{Sent: 12, Answered: 5}, Sessions: []feedback.Count{{SessionID: &session, Sent: 4, Answered: 1}}}}
	app := func(ident authn.Identity) *fiber.App {
		evSvc := event.NewService(e.events, authz.NewAuthorizer(authz.DefaultPolicy()))
		h := NewFeedbackHandler(evSvc, authz.NewAuthorizer(authz.DefaultPolicy()), counter)
		a := fiber.New()
		a.Use(func(c fiber.Ctx) error {
			if ident.ID != uuid.Nil || len(ident.Groups) > 0 {
				c.Locals(authn.LocalsIdentity, ident)
			}
			return c.Next()
		})
		a.Get("/v1/events/:id/feedback", h.Counts)
		return a
	}
	pub, draft := e.published.ID.String(), e.draft.ID.String()
	for _, tc := range []struct {
		name   string
		ident  authn.Identity
		path   string
		status int
	}{
		{"signed out", draftAnon, pub, fiber.StatusUnauthorized},
		{"member", draftMember, pub, fiber.StatusForbidden},
		{"another team's leader", draftOtherLeader, pub, fiber.StatusForbidden},
		{"another team's leader, draft", draftOtherLeader, draft, fiber.StatusNotFound},
		{"DK", draftDK, pub, fiber.StatusOK},
		{"editor", draftEditor, draft, fiber.StatusOK},
	} {
		got := draftCall(t, app(tc.ident), fiber.MethodGet, "/v1/events/"+tc.path+"/feedback", "")
		if got.status != tc.status {
			t.Errorf("%s: %d %s", tc.name, got.status, got.raw)
			continue
		}
		if got.status == fiber.StatusOK {
			ev, _ := got.body["event"].(map[string]any)
			sessions, _ := got.body["sessions"].([]any)
			if ev["sent"] != float64(12) || ev["answered"] != float64(5) || len(sessions) != 1 {
				t.Errorf("%s: %s", tc.name, got.raw)
			}
		}
	}
}
