package certificate_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/transit"
	"github.com/skylab-kulubu/core-backend/internal/transit/transittest"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// gotenbergContract answers like Gotenberg 9 (deploy/compose.yaml) on the
// two routes a PDF background takes: Chromium prints the page (here 1123 ×
// 794 px, which Chromium prints as 841.92 × 595.92 pt), then compose lays the
// background under it. Its form checks are Gotenberg's own: Gotenberg 8's
// watermark fields are a 400, compose wants a page size and placements that
// name the uploaded PDFs and place every one of them, and dropSignatures
// (an uploaded PDF may be signed).
type gotenbergContract struct {
	status        int  // of the convert route, when not 0
	composeStatus int  // of the compose route, when not 0
	unreachable   bool // the server is closed before core calls it
	converted     atomic.Int32
	composed      atomic.Int32
	placements    atomic.Value // the last compose's placements
	laid          atomic.Value // the last PDF laid under a page
}

// gotenbergPage is the page the contract's Chromium prints.
const gotenbergPage = "%PDF-1.4\n3 0 obj\n<</Type /Page /MediaBox [0 0 841.91998 595.91998]>>\nendobj\n"

// composedPlacement is one page compose draws.
type composedPlacement struct {
	Source string  `json:"source"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Scale  float64 `json:"scale"`
}

func (g *gotenbergContract) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/forms/chromium/convert/html":
			for _, gone := range []string{"watermarkSource", "watermarkExpression", "watermarkOptions", "generateTaggedPdf"} {
				if _, sent := r.MultipartForm.Value[gone]; sent {
					http.Error(w, "Invalid form data: form field '"+gone+"' is unknown to this route", http.StatusBadRequest)
					return
				}
			}
			if len(r.MultipartForm.File["watermark"]) > 0 {
				http.Error(w, "Invalid form data: form field 'watermark' is unknown to this route", http.StatusBadRequest)
				return
			}
			if g.status != 0 {
				http.Error(w, "Service Unavailable", g.status)
				return
			}
			g.converted.Add(1)
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, gotenbergPage)
		case "/forms/pdf/compose":
			if g.composeStatus != 0 {
				http.Error(w, "compose", g.composeStatus)
				return
			}
			// A signed background is refused unless its signatures may go.
			if r.FormValue("dropSignatures") != "true" {
				http.Error(w, "Stage 'compose' failed on 'background.pdf': the PDF is signed; set \"dropSignatures\" to true", http.StatusBadRequest)
				return
			}
			uploaded := map[string][]byte{}
			for _, header := range r.MultipartForm.File["files"] {
				file, err := header.Open()
				if err != nil {
					http.Error(w, "Bad Request", http.StatusBadRequest)
					return
				}
				uploaded[header.Filename], _ = io.ReadAll(file)
				_ = file.Close()
			}
			var placements []composedPlacement
			if err := json.Unmarshal([]byte(r.FormValue("placements")), &placements); err != nil || len(placements) == 0 {
				http.Error(w, "Invalid form data: compose: \"placements\" must list at least one placement", http.StatusBadRequest)
				return
			}
			if r.FormValue("paperWidth") == "" || r.FormValue("paperHeight") == "" {
				http.Error(w, "Invalid form data: compose: set \"paperSize\", or \"paperWidth\" and \"paperHeight\"", http.StatusBadRequest)
				return
			}
			placed := map[string]bool{}
			for _, p := range placements {
				if _, ok := uploaded[p.Source]; !ok {
					http.Error(w, "\"source\" must name an uploaded PDF", http.StatusBadRequest)
					return
				}
				placed[p.Source] = true
			}
			if len(placed) != len(uploaded) {
				http.Error(w, "\"placements\" must place every uploaded PDF", http.StatusBadRequest)
				return
			}
			g.composed.Add(1)
			g.placements.Store(placements)
			g.laid.Store(uploaded["background.pdf"])
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, "%PDF-1.7 composed")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// onePagePDF is a real one-page PDF, as an uploaded background is.
func onePagePDF() []byte {
	return []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n" +
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n" +
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 842 595] >>\nendobj\n" +
		"trailer\n<< /Root 1 0 R >>\n%%EOF\n")
}

type pdfBackgroundCertificates struct {
	mediaStore *media.MemoryStore
	public     *media.MemoryBlob
	storage    *media.PrivateStorage
	service    certificate.Service
	admin      authz.Principal
}

// newPDFBackgroundCertificates is a certificate service with Gotenberg and
// pdf-tools (tools; nil for none), both the contract fakes.
func newPDFBackgroundCertificates(t *testing.T, gotenberg *gotenbergContract, tools *pdfToolsContract) pdfBackgroundCertificates {
	t.Helper()
	srv := gotenberg.server(t)
	if gotenberg.unreachable {
		srv.Close()
	}
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	mediaStore := media.NewMemoryStore()
	public, private := media.NewMemoryBlob(), media.NewMemoryBlob()
	storage := media.NewPrivateStorage(private, transit.New(transittest.NewServer(t).Config()))
	store := certificate.NewMemoryStore()
	render := &certificate.Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
	var pdfTools certificate.PDFTools
	if tools != nil {
		pdfTools = tools.client(t)
	}
	service := certificate.NewServiceWithOptions(store, ticket.NewMemoryStore(), event.NewMemoryStore(), user.NewMemoryStore(), az, render, nil,
		certificate.Options{
			Templates: store, Artifacts: public, PrivateArtifacts: storage, Media: media.NewLinker(mediaStore),
			Assets: certificate.MediaAssets{Media: mediaStore, Blobs: public}, PDFTools: pdfTools,
		})
	return pdfBackgroundCertificates{
		mediaStore: mediaStore, public: public, storage: storage, service: service,
		admin: authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/YK"}},
	}
}

// publicPDF is a PDF background as the panel uploads it today: legacy,
// public Media.
func (c pdfBackgroundCertificates) publicPDF(t *testing.T, pdf []byte) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	if err := c.public.Put(ctx, "files/background.pdf", pdf, media.ServingMetadata("application/pdf", "")); err != nil {
		t.Fatal(err)
	}
	created, err := c.mediaStore.Create(ctx, media.Media{
		Name: "background.pdf", Type: "application/pdf", Kind: media.KindFile, Key: "files/background.pdf", UploadedBy: uuid.MustParse(c.admin.ID),
		Purpose: media.PurposeLegacy, Visibility: media.VisibilityPublic,
	})
	if err != nil {
		t.Fatal(err)
	}
	return created.ID
}

// sealedPDF is a PDF background uploaded as a private certificate asset.
func (c pdfBackgroundCertificates) sealedPDF(t *testing.T, pdf []byte) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	sealed, err := c.storage.Seal(ctx, media.PrivateObjectKey("files/background"), pdf)
	if err != nil {
		t.Fatal(err)
	}
	created, err := c.mediaStore.Create(ctx, media.Media{
		Name: "background.pdf", Type: "application/pdf", Kind: media.KindFile, Key: sealed.Key, UploadedBy: uuid.MustParse(c.admin.ID),
		Purpose: media.PurposeCertificateAsset, Visibility: media.VisibilityPrivate, Encryption: &sealed.Encryption,
	})
	if err != nil {
		t.Fatal(err)
	}
	return created.ID
}

// The template of the report: a PDF background, the recipient's name, the
// Event's name, the verification QR and the serial.
func (c pdfBackgroundCertificates) template(t *testing.T, background uuid.UUID) certificate.Template {
	t.Helper()
	layout := certificate.Layout{
		Width: 1123, Height: 794, Orientation: "landscape", BackgroundMediaID: &background,
		Elements: []certificate.Element{
			{ID: "name", Kind: "recipientName", X: 100, Y: 300, Width: 900, Height: 80, FontSize: 48},
			{ID: "event", Kind: "eventName", X: 100, Y: 400, Width: 900, Height: 60, FontSize: 28},
			{ID: "qr", Kind: "verificationQr", X: 950, Y: 620, Width: 130, Height: 130},
			{ID: "serial", Kind: "serial", X: 100, Y: 700, Width: 400, Height: 30, FontSize: 12},
		},
	}
	template, err := c.service.CreateTemplate(context.Background(), c.admin, certificate.TemplateDraft{Name: "PDF", OwnerTeam: "WEBLAB", SourceKind: "upload", Layout: layout})
	if err != nil {
		t.Fatal(err)
	}
	return template
}

// a4Landscape is pdf-tools' answer for an A4 landscape PDF.
func a4Landscape() *pdfToolsContract {
	return &pdfToolsContract{widthPt: 841.89, heightPt: 595.276, pages: 1}
}

// A template on a one-page PDF background publishes, whether the PDF is
// public or a sealed private copy. Without a placement the PDF is scaled to
// the page's width (it is wider than tall) and centred, under the page.
func TestPublishTemplateWithPDFBackground(t *testing.T) {
	t.Parallel()
	for name, upload := range map[string]func(pdfBackgroundCertificates, *testing.T, []byte) uuid.UUID{
		"public":  pdfBackgroundCertificates.publicPDF,
		"private": pdfBackgroundCertificates.sealedPDF,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gotenberg := &gotenbergContract{}
			tools := a4Landscape()
			c := newPDFBackgroundCertificates(t, gotenberg, tools)
			template := c.template(t, upload(c, t, onePagePDF()))
			ctx := context.Background()

			if _, err := c.service.PreviewTemplate(ctx, c.admin, template.ID, certificate.PreviewData{}); err != nil {
				t.Fatalf("preview: %v", err)
			}
			version, err := c.service.PublishTemplate(ctx, c.admin, template.ID)
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			if version.ID == uuid.Nil || gotenberg.converted.Load() != 2 || gotenberg.composed.Load() != 2 {
				t.Fatalf("version %v, converted %d, composed %d", version.ID, gotenberg.converted.Load(), gotenberg.composed.Load())
			}
			// pdf-tools reads the PDF's page once (cached).
			if tools.inspected.Load() != 1 || tools.placed.Load() != 0 {
				t.Fatalf("inspects %d, places %d", tools.inspected.Load(), tools.placed.Load())
			}
			laid, _ := gotenberg.laid.Load().([]byte)
			if string(laid) != string(onePagePDF()) {
				t.Fatalf("laid %q", laid)
			}
			// The background under the page, to its width, centred; the
			// page over it as printed.
			placements, _ := gotenberg.placements.Load().([]composedPlacement)
			k := 841.91998 / 841.89
			if len(placements) != 2 || placements[0].Source != "background.pdf" || placements[1] != (composedPlacement{Source: "page.pdf", Scale: 1}) ||
				!closeTo(placements[0].Scale, k) || !closeTo(placements[0].X, 0) || !closeTo(placements[0].Y, (595.91998-595.276*k)/2) {
				t.Fatalf("placements %+v", placements)
			}
		})
	}
}

// What a PDF background cannot be is said by code, not a bare 400.
func TestPublishTemplateWithPDFBackgroundSaysWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		gotenberg *gotenbergContract
		tools     *pdfToolsContract
		pdf       []byte
		code      string
		printed   bool
	}{
		{"two pages", &gotenbergContract{}, &pdfToolsContract{widthPt: 842, heightPt: 595, pages: 2}, onePagePDF(), certificate.CodeBackgroundPDFPages, false},
		{"encrypted", &gotenbergContract{}, &pdfToolsContract{widthPt: 842, heightPt: 595, pages: 1, encrypted: true}, onePagePDF(), certificate.CodeBackgroundPDFEncrypted, false},
		{"not a PDF", &gotenbergContract{}, a4Landscape(), []byte("GIF89a not a pdf"), certificate.CodeBackgroundPDFUnreadable, false},
		{"renderer refuses the page", &gotenbergContract{status: http.StatusBadRequest}, a4Landscape(), onePagePDF(), certificate.CodeRenderFailed, false},
		{"compose cannot read the background", &gotenbergContract{composeStatus: http.StatusBadRequest}, a4Landscape(), onePagePDF(), certificate.CodeBackgroundPDFUnreadable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newPDFBackgroundCertificates(t, tc.gotenberg, tc.tools)
			template := c.template(t, c.publicPDF(t, tc.pdf))
			_, err := c.service.PublishTemplate(context.Background(), c.admin, template.ID)
			var refused *certificate.InvalidError
			if !errors.As(err, &refused) || refused.Code != tc.code || !errors.Is(err, certificate.ErrInvalid) {
				t.Fatalf("err = %v, want code %s", err, tc.code)
			}
			if printed := tc.gotenberg.converted.Load() != 0; printed != tc.printed {
				t.Fatalf("printed %t, want %t", printed, tc.printed)
			}
			if tc.gotenberg.composed.Load() != 0 {
				t.Fatal("a refused background was laid under a page")
			}
		})
	}
}

// A renderer that is down, unreachable or failing on its side (5xx) is
// unavailable, not an invalid template: 503 with renderer_unavailable, and
// an issuance job tries it again (it is not ErrInvalid).
func TestPublishTemplateWhileTheRendererIsDown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		gotenberg *gotenbergContract
	}{
		{"compose answers 502", &gotenbergContract{composeStatus: http.StatusBadGateway}},
		{"convert answers 503", &gotenbergContract{status: http.StatusServiceUnavailable}},
		{"unreachable", &gotenbergContract{unreachable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newPDFBackgroundCertificates(t, tc.gotenberg, a4Landscape())
			template := c.template(t, c.publicPDF(t, onePagePDF()))
			_, err := c.service.PublishTemplate(context.Background(), c.admin, template.ID)
			var unavailable *certificate.UnavailableError
			if !errors.As(err, &unavailable) || unavailable.Code != certificate.CodeRendererUnavailable {
				t.Fatalf("err = %v, want %s", err, certificate.CodeRendererUnavailable)
			}
			if errors.Is(err, certificate.ErrInvalid) {
				t.Fatal("an unavailable renderer must not read as an invalid template: issuance would stop retrying")
			}
		})
	}
}
