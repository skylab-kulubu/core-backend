package handlers

import (
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/skylab-kulubu/core-backend/internal/authn"
)

// ServiceRoutePerClientMinute is each service client's budget on one of the
// routes another service calls with an application permission (tracking
// and recipients resolve, a person's Teams): 600 requests a minute. A
// resolve names up to 1 000 people, so a send to the whole club takes a few.
const ServiceRoutePerClientMinute = 600

// LimitServiceClient keeps each service client's budget on a route another
// service calls: perMinute a minute, counted for the client (`azp`) of a
// service account's token, past which the answer is 429 with Retry-After and
// code. A caller that is no service account passes untouched, so the route
// refuses it for who it is. The budget is this process's.
func LimitServiceClient(perMinute int, code string) fiber.Handler {
	return limiter.New(limiter.Config{
		Max:          perMinute,
		Expiration:   time.Minute,
		Next:         func(c fiber.Ctx) bool { return serviceClient(c) == "" },
		KeyGenerator: serviceClient,
		LimitReached: func(c fiber.Ctx) error {
			// The limiter has set Retry-After already.
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			c.Set(fiber.HeaderCacheControl, "no-store")
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"The client's limit is reached; retry after the given seconds.", code,
				fiber.Map{"maxRequests": perMinute, "windowSeconds": 60, "retryAfterSeconds": seconds})
		},
	})
}

// serviceClient is the client of a service account's token, or "".
func serviceClient(c fiber.Ctx) string {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok || !ident.ServiceAccount {
		return ""
	}
	return ident.Client
}
