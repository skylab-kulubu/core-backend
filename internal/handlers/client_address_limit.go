package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
)

// ClientAddressRateLimitedCode is the problem code of a route without a
// sign-in whose budget per client address is spent.
const ClientAddressRateLimitedCode = "rate_limited"

// ClientAddressLimitReached answers a route without a sign-in whose budget
// per client address (perMinute a minute) is spent: 429 problem+json with
// Retry-After, the code rate_limited and the budget, as the routes with a
// budget of their own answer (RFC 9457), not the limiter's plain text.
func ClientAddressLimitReached(perMinute int) fiber.Handler {
	return func(c fiber.Ctx) error {
		// The limiter has set Retry-After already.
		seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
		c.Set(fiber.HeaderCacheControl, "no-store")
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"The client address's limit is reached; retry after the given seconds.", ClientAddressRateLimitedCode,
			fiber.Map{"maxRequests": perMinute, "windowSeconds": 60, "retryAfterSeconds": seconds})
	}
}
