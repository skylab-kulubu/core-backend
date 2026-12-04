package middlewares

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// InternalOnly answers a bare 404 to a request that came through the public
// ingress (CameThroughIngress), before anything else runs. It keeps
// /v1/metrics, which asks for no token, to callers inside the container
// (the release wizards read it with wget there). It is the second layer:
// the edge already answers the path 404 (the same guard as SkyMail's).
func InternalOnly() fiber.Handler {
	return func(c fiber.Ctx) error {
		if CameThroughIngress(c) {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return c.SendStatus(fiber.StatusNotFound)
		}
		return c.Next()
	}
}

// CameThroughIngress reports whether the request carries a forwarding
// header: Traefik adds them to everything it passes on, and a caller inside
// the container sends none. A caller elsewhere on the network can leave
// them out, so it is no permission, only a way to hide a route.
func CameThroughIngress(c fiber.Ctx) bool {
	for name := range c.GetReqHeaders() {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "x-forwarded-") || name == "forwarded" || name == "x-real-ip" {
			return true
		}
	}
	return false
}
