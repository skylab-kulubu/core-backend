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

// Content-Encoding's field lines form one list (RFC 9110 §5.2), which
// c.Body() joins and decodes: a body whose first line is empty and whose
// second says gzip is measured decoded, so it cannot pass the route's
// limit at its compressed size.
func TestBodyLimitMeasuresAMultiLineEncodedBodyDecoded(t *testing.T) {
	t.Parallel()
	app := fiber.New(fiber.Config{Immutable: true})
	app.Post("/", BodyLimit(256), func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	_, _ = w.Write(bytes.Repeat([]byte("a"), 4096))
	_ = w.Close()
	if zipped.Len() > 256 {
		t.Fatalf("the compressed body is %d bytes, not under the limit", zipped.Len())
	}
	for name, lines := range map[string][]string{
		"empty then gzip":    {"", "gzip"},
		"gzip":               {"gzip"},
		"identity then gzip": {"identity", "gzip"},
	} {
		req := httptest.NewRequest(fiber.MethodPost, "/", bytes.NewReader(zipped.Bytes()))
		req.Header["Content-Encoding"] = lines
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != fiber.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d, want 413", name, resp.StatusCode)
		}
	}
}
