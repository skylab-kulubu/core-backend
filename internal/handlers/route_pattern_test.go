package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authn"
)

// The caller carries the route's method and pattern for the role mode's
// disagreement count, never the path asked for, which carries ids.
func TestCallerCarriesTheRoutePattern(t *testing.T) {
	t.Parallel()
	app := fiber.New()
	got := make(chan string, 1)
	app.Delete("/v1/events/:id", func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, authn.Identity{ID: uuid.New()})
		p, err := caller(c)
		if err != nil {
			return err
		}
		got <- p.Route
		return c.SendStatus(fiber.StatusNoContent)
	})
	id := uuid.NewString()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodDelete, "/v1/events/"+id, nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if route := <-got; route != "DELETE /v1/events/:id" {
		t.Errorf("route = %q, want the pattern", route)
	}
}
