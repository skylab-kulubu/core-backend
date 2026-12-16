package middlewares

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// InternalOnly answers a bare 404, before anything else runs, to a request
// that came through the public ingress (CameThroughIngress) or from another
// host. It keeps /v1/metrics, which asks for no token, to callers inside the
// container (the release wizards read it with wget on 127.0.0.1 there). The
// edge already answers the path 404 (the same guard as SkyMail's).
func InternalOnly() fiber.Handler {
	return func(c fiber.Ctx) error {
		if CameThroughIngress(c) || !fromLoopback(c) {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return c.SendStatus(fiber.StatusNotFound)
		}
		return c.Next()
	}
}

// fromLoopback reports whether the connection itself comes from 127.0.0.1
// or ::1. It reads the socket's peer, never a header, so a caller elsewhere
// on the network cannot claim it.
func fromLoopback(c fiber.Ctx) bool {
	return c.RequestCtx().RemoteIP().IsLoopback()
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
