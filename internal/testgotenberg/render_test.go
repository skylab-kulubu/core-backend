package testgotenberg_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mapimage"
	"github.com/skylab-kulubu/core-backend/internal/mapimage/maptest"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testgotenberg"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The compose files run the Gotenberg the tests run, and CI fetches it
// ahead of the tests.
func TestComposeFilesPinTheImage(t *testing.T) {
	t.Parallel()
	for path, line := range map[string]string{
		"../../deploy/compose.yaml":          "image: " + testgotenberg.Image + "\n",
		"../../examples/docker-compose.yml":  "image: " + testgotenberg.Image + "\n",
		"../../.github/workflows/checks.yml": testgotenberg.Image,
	} {
		raw, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), line) {
			t.Errorf("%s does not pin %s", path, testgotenberg.Image)
		}
	}
}

// One Gotenberg, the image production runs, for every renderer of core: the
// certificate with a PDF background, the ticket PDF and the Event's map.
func TestRealGotenberg(t *testing.T) {
	base := testgotenberg.Start(t)
	g := &certificate.Gotenberg{BaseURL: base, HTTP: &http.Client{Timeout: 60 * time.Second}}
	t.Run("certificate on a PDF background", func(t *testing.T) {
		t.Parallel()
		certificateOnPDFBackground(t, base, g)
	})
	t.Run("certificate preview", func(t *testing.T) {
		t.Parallel()
		certificatePreview(t, base, g)
	})
	t.Run("ticket", func(t *testing.T) {
		t.Parallel()
		ticketPDF(t, base, g)
	})
	t.Run("map", func(t *testing.T) {
		t.Parallel()
		eventMap(t, g)
	})
}

// backgroundHTML is a 1123 × 794 px page in one colour with a band, printed
// by Chromium as the uploaded PDF background.
const backgroundHTML = `<!doctype html><html><head><style>@page{size:1123px 794px;margin:0}html,body{margin:0}
body{width:1123px;height:794px;background:#1e3a8a;position:relative}.b{position:absolute;left:0;top:700px;width:1123px;height:94px;background:#fbbf24}</style></head>
<body><div class="b"></div></body></html>`

// overlayHTML is a certificate's layers: an opaque white box with a name,
// on a transparent page.
const overlayHTML = `<!doctype html><html lang="tr"><head><style>@page{size:1123px 794px;margin:0}html,body{margin:0;width:100%;height:100%}
.page{position:relative;width:1123px;height:794px;background:transparent}.n{position:absolute;left:100px;top:100px;width:400px;height:120px;background:#ffffff;font:48px sans-serif;color:#000}</style></head>
<body><div class="page"><div class="n">Deneme Kişi</div></div></body></html>`

// The layers stay over the background, the background under them, on the
// page Chromium printed (841.92 × 595.92 pt for 1123 × 794 px).
func certificateOnPDFBackground(t *testing.T, base string, g *certificate.Gotenberg) {
	ctx := t.Context()
	background, err := g.PDF(ctx, backgroundHTML)
	if err != nil {
		t.Fatal(err)
	}
	// A placed copy has the layout's page: 1123 × 794 px in pt.
	pdf, err := g.PDFWithBackground(ctx, overlayHTML, background, certificate.PDFPage{WidthPt: 842.25, HeightPt: 595.5})
	if err != nil {
		t.Fatal(err)
	}
	if w, h := pageSize(t, pdf); w != 841.92 || h != 595.92 {
		t.Fatalf("page %g × %g pt", w, h)
	}
	if pages := pageCount(t, base, pdf); pages != 1 {
		t.Fatalf("%d pages", pages)
	}
	page := renderPage(t, base, pdf)
	// pt = px × 0.75; the picture is at 72 dpi, a pixel a pt.
	for _, probe := range []struct {
		name string
		x, y int
		want color.RGBA
	}{
		{"background", 20, 20, color.RGBA{0x1e, 0x3a, 0x8a, 0xff}},
		{"background's band", 400, 560, color.RGBA{0xfb, 0xbf, 0x24, 0xff}},
		{"the layer's box", 360, 150, color.RGBA{0xff, 0xff, 0xff, 0xff}},
	} {
		if got := page.At(probe.x, probe.y); !sameColor(got, probe.want) {
			t.Errorf("%s at %d,%d: %v, want %v", probe.name, probe.x, probe.y, got, probe.want)
		}
	}
	if text := extractText(t, base, pdf); !strings.Contains(text, "Deneme Kişi") {
		t.Fatalf("the layer's text is not text: %q", text)
	}
}

// inspectOnly is pdf-tools reading a PDF's page: all a PDF background
// without a placement needs of it.
type inspectOnly struct{ info certificate.PDFInfo }

func (p inspectOnly) Inspect(context.Context, []byte) (certificate.PDFInfo, error) {
	return p.info, nil
}

func (inspectOnly) Place(context.Context, []byte, certificate.PDFPage, certificate.PDFRect) ([]byte, error) {
	return nil, errors.New("not here")
}

func (inspectOnly) Render(context.Context, []byte, int) ([]byte, error) {
	return nil, errors.New("not here")
}

func (inspectOnly) Text(context.Context, []byte) (certificate.PDFText, error) {
	return certificate.PDFText{}, errors.New("not here")
}

func (inspectOnly) StripText(context.Context, []byte, []string) ([]byte, error) {
	return nil, errors.New("not here")
}

// A template's preview on a PDF background, through the certificate
// service: the recipient's name is text on the page, over the background.
func certificatePreview(t *testing.T, base string, g *certificate.Gotenberg) {
	ctx := t.Context()
	background, err := g.PDF(ctx, backgroundHTML)
	if err != nil {
		t.Fatal(err)
	}
	mediaStore := media.NewMemoryStore()
	public := media.NewMemoryBlob()
	if err := public.Put(ctx, "files/background.pdf", background, media.ServingMetadata("application/pdf", "")); err != nil {
		t.Fatal(err)
	}
	admin := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}}
	asset, err := mediaStore.Create(ctx, media.Media{
		Name: "background.pdf", Type: "application/pdf", Kind: media.KindFile, Key: "files/background.pdf", UploadedBy: uuid.MustParse(admin.ID),
		Purpose: media.PurposeLegacy, Visibility: media.VisibilityPublic,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := certificate.NewMemoryStore()
	service := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(),
		authz.NewAuthorizer(authz.DefaultPolicy()), g, nil, certificate.Options{
			Templates: store, Artifacts: public, Media: media.NewLinker(mediaStore),
			Assets: certificate.MediaAssets{Media: mediaStore, Blobs: public},
			// The PDF Chromium printed for 1123 × 794 px.
			PDFTools: inspectOnly{certificate.PDFInfo{Pages: 1, WidthPt: 841.92, HeightPt: 595.92}},
		})
	template, err := service.CreateTemplate(ctx, admin, certificate.TemplateDraft{Name: "Gerçek Gotenberg", OwnerTeam: "WEBLAB", SourceKind: "upload", Layout: certificate.Layout{
		Width: 1123, Height: 794, Orientation: "landscape", BackgroundMediaID: &asset.ID,
		Elements: []certificate.Element{
			{ID: "name", Kind: "recipientName", X: 100, Y: 300, Width: 900, Height: 80, FontSize: 48},
			{ID: "qr", Kind: "verificationQr", X: 950, Y: 560, Width: 130, Height: 130},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := service.PreviewTemplate(ctx, admin, template.ID, certificate.PreviewData{RecipientName: "Deneme Katılımcı"})
	if err != nil {
		t.Fatal(err)
	}
	if pages := pageCount(t, base, pdf); pages != 1 {
		t.Fatalf("%d pages", pages)
	}
	if got := renderPage(t, base, pdf).At(20, 20); !sameColor(got, color.RGBA{0x1e, 0x3a, 0x8a, 0xff}) {
		t.Fatalf("no background under the page: %v", got)
	}
	if text := extractText(t, base, pdf); !strings.Contains(text, "Deneme Katılımcı") {
		t.Fatalf("text %q", text)
	}
}

// A guest's ticket PDF through the ticket page service: tagged, the code
// and the page head in it.
func ticketPDF(t *testing.T, base string, g *certificate.Gotenberg) {
	ctx := t.Context()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	store, events, users := ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore()
	signer := ticketqr.NewSigner(ticketqr.DeriveKey(key), ticketqr.Config{})
	tickets := ticket.NewService(store, events, authz.NewAuthorizer(authz.DefaultPolicy()), users, signer)
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	end := start.Add(8 * time.Hour)
	ev, err := events.Create(ctx, event.Event{Name: "Deneme Kampı", Location: "YTÜ Davutpaşa", OwnerTeam: "AILAB", StartDate: &start, EndDate: &end})
	if err != nil {
		t.Fatal(err)
	}
	lead := authz.Principal{ID: "lead", Groups: []string{"/UYELER/ARGE/AILAB/LIDERLER"}}
	applied, err := tickets.ApplyGuest(ctx, lead, ev.ID, ticket.GuestInfo{FirstName: "Deneme", LastName: "Misafir", Email: "deneme@example.com", PhoneNumber: "+905550000000"})
	if err != nil {
		t.Fatal(err)
	}
	svc := ticketpage.New(store, events, users, signer, g, nil, ticketpage.Config{Page: ticket.PageConfig{Grace: ticket.DefaultPageGrace}, APIOrigin: "https://api.example.test"})
	_, pdf, err := svc.PDF(ctx, applied.Ticket.AccessKey)
	if err != nil {
		t.Fatal(err)
	}
	info := pdfInfo(t, base, pdf)
	if info.Pages < 1 || !info.Tagged {
		t.Fatalf("ticket PDF %+v: not a tagged PDF", info)
	}
	if w, h := pageSize(t, pdf); w < 590 || w > 600 || h < 837 || h > 847 {
		t.Fatalf("ticket page %g × %g pt, want A4 portrait", w, h)
	}
	// The page head is an artifact of the tagged PDF.
	text := string(post(t, base, "/forms/pdf/extract-text", pdf, map[string]string{"artifacts": "true"}))
	if !strings.Contains(text, applied.Ticket.Code) || !strings.Contains(text, "Sayfa 1/") {
		t.Fatalf("ticket text %q", text)
	}
}

type bytesSource []byte

func (b bytesSource) ReadRange(_ context.Context, offset, length uint64) ([]byte, error) {
	if offset >= uint64(len(b)) {
		return nil, io.ErrUnexpectedEOF
	}
	return b[offset:min(offset+length, uint64(len(b)))], nil
}

// The Event's map: a JPEG of the default size, drawn from the tiles.
func eventMap(t *testing.T, g *certificate.Gotenberg) {
	const lat, lng = 41.0256, 28.8892
	r := &mapimage.Renderer{Source: bytesSource(maptest.City(lat, lng, 2, 28.8, 40.9, 29.1, 41.2, maptest.Metadata)), Shot: g}
	picture, err := r.Map(t.Context(), lat, lng)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(picture))
	if err != nil {
		t.Fatal(err)
	}
	o := mapimage.DefaultOptions
	if b := img.Bounds(); b.Dx() != o.Width*o.Scale || b.Dy() != o.Height*o.Scale {
		t.Fatalf("map %v, want %d × %d", b, o.Width*o.Scale, o.Height*o.Scale)
	}
}

// mediaBox is a page's MediaBox as Chromium and Gotenberg write it.
var mediaBox = regexp.MustCompile(`/MediaBox\s*\[\s*0\s+0\s+([0-9.]+)\s+([0-9.]+)\s*\]`)

// pageSize is the first page's size in pt, to two decimals.
func pageSize(t *testing.T, pdf []byte) (float64, float64) {
	t.Helper()
	m := mediaBox.FindSubmatch(pdf)
	if m == nil {
		t.Fatal("no MediaBox in the PDF")
	}
	round := func(b []byte) float64 {
		v, err := strconv.ParseFloat(string(b), 64)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
		return r
	}
	return round(m[1]), round(m[2])
}

// post sends the PDF to a Gotenberg route with the fields.
func post(t *testing.T, base, route string, pdf []byte, fields map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", "certificate.pdf")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(pdf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	_ = w.Close()
	resp, err := http.Post(base+route, w.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %s", route, resp.StatusCode, body)
	}
	return body
}

type info struct {
	Pages  int  `json:"pages"`
	Tagged bool `json:"tagged"`
}

func pdfInfo(t *testing.T, base string, pdf []byte) info {
	t.Helper()
	var answer map[string]info
	if err := json.Unmarshal(post(t, base, "/forms/pdf/info", pdf, nil), &answer); err != nil {
		t.Fatal(err)
	}
	return answer["certificate.pdf"]
}

func pageCount(t *testing.T, base string, pdf []byte) int {
	t.Helper()
	return pdfInfo(t, base, pdf).Pages
}

// renderPage is the first page at 72 dpi: a pixel a pt.
func renderPage(t *testing.T, base string, pdf []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(post(t, base, "/forms/pdf/render", pdf, map[string]string{"pages": "1", "dpi": "72", "format": "png"})))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func extractText(t *testing.T, base string, pdf []byte) string {
	t.Helper()
	return string(post(t, base, "/forms/pdf/extract-text", pdf, nil))
}

// sameColor is whether two colours differ by at most 3 in each channel.
func sameColor(got color.Color, want color.RGBA) bool {
	r, g, b, _ := got.RGBA()
	near := func(a uint32, w uint8) bool {
		d := int(a>>8) - int(w)
		return d >= -3 && d <= 3
	}
	return near(r, want.R) && near(g, want.G) && near(b, want.B)
}
