package handlers

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// pngClaimingHTTP is a PNG whose header claims w×h pixels over a few bytes
// of data.
func pngClaimingHTTP(w, h uint32) []byte {
	chunk := func(kind string, data []byte) []byte {
		out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
		out = append(out, kind...)
		out = append(out, data...)
		return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(kind), data...)))
	}
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, w), h)
	out := append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", append(ihdr, 8, 6, 0, 0, 0))...)
	out = append(out, chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01})...)
	return append(out, chunk("IEND", nil)...)
}

func grayPNGHTTP(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 128
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestMediaUploadWithMorePixelsThanCoreDecodesHTTP(t *testing.T) {
	t.Parallel()
	app := mediaApp(t, authn.Identity{ID: uuid.New()}, media.NewMemoryStore(), media.NewMemoryBlob())

	resp := postMedia(t, app, "profile_picture", "bomb.png", pngClaimingHTTP(30000, 30000))
	requireProblem(t, resp, fiber.StatusRequestEntityTooLarge, "media_image_too_large")
	if _, ok := resp.body["maxBytes"]; ok || resp.body["purpose"] != "profile_picture" || resp.body["maxPixels"] != float64(media.MaxImagePixels) {
		t.Fatalf("problem %v, want maxPixels alone", resp.body)
	}
}

func TestMediaGetGivesEveryoneTheAddressesOfAnImagesSizesHTTP(t *testing.T) {
	t.Parallel()
	store := media.NewMemoryStore()
	blobs := media.NewMemoryBlob()
	uploader := authn.Identity{ID: uuid.New()}
	created := postMedia(t, mediaApp(t, uploader, store, blobs), "profile_picture", "wide.png", grayPNGHTTP(t, 1000, 800))
	if created.status != fiber.StatusCreated {
		t.Fatalf("upload %d %v", created.status, created.body)
	}
	id, _ := uuid.Parse(created.body["id"].(string))

	got := getMediaJSON(t, mediaApp(t, authn.Identity{}, store, blobs), id)
	sizes, _ := got["sizes"].(map[string]any)
	card, _ := sizes["card"].(map[string]any)
	page, _ := sizes["page"].(map[string]any)
	url, _ := got["url"].(string)
	if got["width"] != float64(1000) || got["height"] != float64(800) {
		t.Fatalf("anonymous response %v", got)
	}
	if card["url"] != url+"/card.jpg" || card["width"] != float64(400) || card["height"] != float64(320) {
		t.Fatalf("card %v (image at %s)", card, url)
	}
	if page["url"] != url || page["width"] != float64(1000) {
		t.Fatalf("page %v, want the image itself", page)
	}
}

func TestMediaUploadAnswersBusyWhenNoDecodingSlotFreesUpHTTP(t *testing.T) {
	t.Parallel()
	budget := media.NewDecodeBudget(media.DecodeBudgetConfig{Slots: 1, Wait: 20 * time.Millisecond})
	svc := media.NewServiceWithOptions(media.NewMemoryStore(), media.NewMemoryBlob(), authz.NewAuthorizer(authz.DefaultPolicy()), "https://cdn.example.test",
		media.ServiceOptions{DecodeBudget: budget})
	h := NewMediaHandler(svc)
	app := fiber.New(fiber.Config{BodyLimit: media.MaxUploadBytes + 1<<20})
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, authn.Identity{ID: uuid.New()})
		return c.Next()
	})
	app.Post("/v1/media", h.Upload)

	release, err := budget.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	body, contentType := multipartFile(t, map[string]string{"purpose": "profile_picture"}, "file", "me.png", pngDotHTTP())
	req := httptest.NewRequest(fiber.MethodPost, "/v1/media", body)
	req.Header.Set("Content-Type", contentType)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusServiceUnavailable || got["code"] != "media_busy" || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("status %d Retry-After %q body %v", resp.StatusCode, resp.Header.Get("Retry-After"), got)
	}
}

// A second root element after the first one closes is refused as a type
// the purpose does not accept, not a crash: the caller gets problem+json.
func TestMediaUploadOfAnSVGWithASecondRootHTTP(t *testing.T) {
	t.Parallel()
	app := mediaApp(t, authn.Identity{ID: uuid.New(), Groups: []string{"/UYELER/YK"}}, media.NewMemoryStore(), media.NewMemoryBlob())
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg><svg><rect width="2" height="2"/></svg>`)

	resp := postMedia(t, app, "event_cover", "two.svg", svg)
	requireProblem(t, resp, fiber.StatusUnsupportedMediaType, "media_type_not_allowed")
}

// shortMLUCProfile is a 156-byte colour profile whose one desc tag is a
// 12-byte mluc element: too short for the mluc header it names.
func shortMLUCProfile() []byte {
	out := make([]byte, 156)
	binary.BigEndian.PutUint32(out[0:], 156)
	binary.BigEndian.PutUint32(out[8:], 0x04400000)
	copy(out[12:], "mntrRGB XYZ ")
	copy(out[36:], "acsp")
	binary.BigEndian.PutUint32(out[128:], 1)
	copy(out[132:], "desc")
	binary.BigEndian.PutUint32(out[136:], 144)
	binary.BigEndian.PutUint32(out[140:], 12)
	copy(out[144:], "mluc\x00\x00\x00\x00\x00\x00\x00\x01")
	return out
}

// withICCPChunk inserts an iCCP chunk with the profile after a PNG's
// header.
func withICCPChunk(t *testing.T, data, profile []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	w := zlib.NewWriter(&compressed)
	_, _ = w.Write(profile)
	_ = w.Close()
	payload := append([]byte("P\x00\x00"), compressed.Bytes()...)
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(payload)))
	chunk = append(chunk, "iCCP"...)
	chunk = append(chunk, payload...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	out := append([]byte{}, data[:33]...)
	out = append(out, chunk...)
	return append(out, data[33:]...)
}

// A malformed colour profile is dropped, never a crash: the image is
// stored without it, and the server answers the next request.
func TestMediaUploadWithAMalformedColourProfileHTTP(t *testing.T) {
	t.Parallel()
	blobs := media.NewMemoryBlob()
	svc := media.NewServiceWithOptions(media.NewMemoryStore(), blobs, authz.NewAuthorizer(authz.DefaultPolicy()), "https://cdn.example.test",
		media.ServiceOptions{ServiceProducts: []authz.Product{authz.ProductCMS}, CMSEditors: everyoneEditsASite{}})
	h := NewMediaHandler(svc)
	app := fiber.New(fiber.Config{BodyLimit: media.MaxUploadBytes + 1<<20})
	app.Use(func(c fiber.Ctx) error {
		c.Locals(authn.LocalsIdentity, authn.Identity{ID: uuid.New()})
		return c.Next()
	})
	app.Post("/v1/media", h.Upload)
	crafted := withICCPChunk(t, grayPNGHTTP(t, 64, 48), shortMLUCProfile())

	for attempt := 0; attempt < 2; attempt++ {
		resp := postMedia(t, app, "cms_image", "crafted.png", crafted)
		if resp.status != fiber.StatusCreated {
			t.Fatalf("attempt %d: status %d body %v", attempt, resp.status, resp.body)
		}
		url, _ := resp.body["url"].(string)
		stored, ok := blobs.Get(url[len("https://cdn.example.test/"):])
		if !ok || bytes.Contains(stored, []byte("iCCP")) {
			t.Fatalf("attempt %d: stored with a profile: %v", attempt, ok)
		}
	}
}

// everyoneEditsASite is a media.CMSEditors for tests that are not about who
// may upload a CMS image.
type everyoneEditsASite struct{}

func (everyoneEditsASite) CMSEditor(context.Context, authz.Principal) (bool, error) { return true, nil }

// siteEditors answers every person the same: an editor, none, or not known.
type siteEditors struct {
	editor bool
	err    error
}

func (e siteEditors) CMSEditor(context.Context, authz.Principal) (bool, error) {
	return e.editor, e.err
}

// Who edits no site is told so with 403; while core cannot tell, the answer
// is 422, after which the site sends the image without a purpose.
func TestMediaUploadOfACMSImageIsTheEditorsHTTP(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		editors siteEditors
		status  int
		code    string
	}{
		"no editor": {siteEditors{}, fiber.StatusForbidden, "purpose_forbidden"},
		"not known": {siteEditors{err: errors.New("keycloak is away")}, fiber.StatusUnprocessableEntity, "purpose_not_available"},
	} {
		svc := media.NewServiceWithOptions(media.NewMemoryStore(), media.NewMemoryBlob(), authz.NewAuthorizer(authz.DefaultPolicy()), "",
			media.ServiceOptions{CMSEditors: tc.editors})
		app := mediaServiceApp(t, authn.Identity{ID: uuid.New()}, svc)
		for upload := 1; upload <= 2; upload++ {
			t.Logf("%s, upload %d", name, upload)
			requireProblem(t, postMedia(t, app, "cms_image", "logo.png", grayPNGHTTP(t, 8, 8)), tc.status, tc.code)
		}
	}
}
