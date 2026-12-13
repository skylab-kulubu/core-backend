package handlers

import (
	"bytes"
	"compress/gzip"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// Under Immutable, c.Body() copies the body on every call; requestBody
// reads the request's own bytes, and a compressed body still decoded.
func TestRequestBodyReadsWithoutACopy(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{Immutable: true})
	var shared, copied bool
	var read string
	app.Post("/", func(c fiber.Ctx) error {
		raw := c.Request().Body()
		got := requestBody(c)
		shared = len(got) > 0 && &got[0] == &raw[0]
		body := c.Body()
		copied = len(body) > 0 && &body[0] != &raw[0]
		read = string(got)
		return c.SendStatus(fiber.StatusNoContent)
	})
	req := httptest.NewRequest(fiber.MethodPost, "/", bytes.NewReader([]byte(`{"email":"ada@example.com"}`)))
	if _, err := app.Test(req); err != nil {
		t.Fatal(err)
	}
	if !shared || !copied || read != `{"email":"ada@example.com"}` {
		t.Fatalf("shared %v, c.Body() copied %v, read %q", shared, copied, read)
	}

	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	_, _ = w.Write([]byte(`{"email":"ada@example.com"}`))
	_ = w.Close()
	req = httptest.NewRequest(fiber.MethodPost, "/", &zipped)
	req.Header.Set("Content-Encoding", "gzip")
	if _, err := app.Test(req); err != nil {
		t.Fatal(err)
	}
	if read != `{"email":"ada@example.com"}` {
		t.Fatalf("gzip read %q", read)
	}
}
