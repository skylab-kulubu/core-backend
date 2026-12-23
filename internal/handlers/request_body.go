package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// requestBody is the request body for reading within the handler, without
// a copy: the server runs Fiber with Immutable on, which makes every
// c.Body() call a copy of the body (up to the 51 MiB body limit). Keep
// nothing that shares these bytes past the handler. A body with any
// Content-Encoding field line still goes through c.Body(), which joins the
// lines into one list and decodes it, so its decoded bytes are read: the
// first line alone may be empty while a later one says gzip.
func requestBody(c fiber.Ctx) []byte {
	if len(c.Request().Header.PeekAll(fiber.HeaderContentEncoding)) == 0 {
		return c.Request().Body()
	}
	return c.Body()
}

// bodyLen is the request body's length, without a copy (requestBody).
func bodyLen(c fiber.Ctx) int { return len(requestBody(c)) }

// The sizes a route's body limit (BodyLimit) is chosen from, each well
// above the largest body its routes' own limits let through (fields,
// lists, a handler's finer limit):
const (
	// SmallBody (16 KiB): a few fields, a token, a reason or a short
	// list; most routes.
	SmallBody = 16 << 10
	// MediumBody (256 KiB): a text of up to 10 000 characters (a meeting's
	// agenda, a task, a submission), a list of up to 1000 ids or a text
	// conversion's 500 pieces and their kinds.
	MediumBody = 256 << 10
	// LargeBody (1 MiB): a text without a length limit (an Event's or a
	// Session's description), a certificate layout of up to 100 elements
	// of 4000 bytes, a list of up to 1000 addresses, and the routes whose
	// handler refuses a smaller body itself (a News write past 512 KiB, a
	// media lookup past 256 KiB).
	LargeBody = 1 << 20
	// ListBody (4 MiB): an attendee list (the handler refuses past 2 MB
	// and 1000 rows) or an export of up to 20 000 Tickets.
	ListBody = 4 << 20
	// ImportBody (6 MiB): external results, a file of up to 5 MiB with its
	// list of accounts and the multipart envelope.
	ImportBody = 6 << 20
	// UploadBody is the server's own limit: the largest Media file and
	// room for the multipart envelope around it.
	UploadBody = media.MaxUploadBytes + 1<<20
)

// MaxGuestCheckInBody is the largest body Guest check-in reads (SmallBody):
// an e-mail, a ticket key and a door QR's value are far smaller. The route
// needs no sign-in, so a body up to the server's upload-sized limit would
// otherwise be parsed by the limiter and again by the handler.
const MaxGuestCheckInBody = SmallBody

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
