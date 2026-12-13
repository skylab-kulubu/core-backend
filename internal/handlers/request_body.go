package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
)

// requestBody is the request body for reading within the handler, without
// a copy: the server runs Fiber with Immutable on, which makes every
// c.Body() call a copy of the body (up to the 51 MiB body limit). Keep
// nothing that shares these bytes past the handler. A compressed body still
// goes through c.Body(), which decodes it, so its decoded bytes are read.
func requestBody(c fiber.Ctx) []byte {
	if len(c.Request().Header.ContentEncoding()) == 0 {
		return c.Request().Body()
	}
	return c.Body()
}

// bodyLen is the request body's length, without a copy (requestBody).
func bodyLen(c fiber.Ctx) int { return len(requestBody(c)) }

// MaxGuestCheckInBody is the largest body Guest check-in reads (16 KiB): an
// e-mail, a ticket key and a door QR's value are far smaller. The route
// needs no sign-in, so a body up to the server's upload-sized limit would
// otherwise be parsed by the limiter and again by the handler.
const MaxGuestCheckInBody = 16 << 10

// BodyLimit answers a body over max bytes 413 body_too_large before the
// route reads it. The server's own limit is sized for uploads; a JSON route
// needs far less.
func BodyLimit(max int) fiber.Handler {
	return func(c fiber.Ctx) error {
		if bodyLen(c) > max {
			return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large",
				"the body is at most "+strconv.Itoa(max)+" bytes", "body_too_large", fiber.Map{"max": max})
		}
		return c.Next()
	}
}
