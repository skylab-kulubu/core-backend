package certificate

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type renderAssetReader struct {
	assets map[uuid.UUID]Asset
}

func (r renderAssetReader) ReadAsset(_ context.Context, id uuid.UUID) (Asset, error) {
	asset, ok := r.assets[id]
	if !ok {
		return Asset{}, ErrNotFound
	}
	return asset, nil
}

type backgroundRecorder struct {
	html       string
	background []byte
	box        PDFPage
}

func (r *backgroundRecorder) PDF(_ context.Context, html string) ([]byte, error) {
	r.html = html
	return []byte("%PDF-plain"), nil
}

func (r *backgroundRecorder) PDFWithBackground(_ context.Context, html string, background []byte, box PDFPage) ([]byte, error) {
	r.html = html
	r.background = append([]byte(nil), background...)
	r.box = box
	return []byte("%PDF-composed"), nil
}

func TestRenderLayoutPreservesPDFBackgroundForVectorComposition(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	background := []byte("%PDF-1.7 vector certificate")
	assets := renderAssetReader{assets: map[uuid.UUID]Asset{
		id: {ContentType: "application/pdf", Data: background},
	}}
	renderer := &backgroundRecorder{}
	tools := &recordingPDFTools{info: PDFInfo{Pages: 1, WidthPt: 600, HeightPt: 450}}
	service := &service{render: renderer, pdfTools: tools, pdfCache: newPDFCaches()}
	layout := Layout{
		Width: 1123, Height: 794, Orientation: "landscape", BackgroundColor: "#ffffff", BackgroundMediaID: &id,
		Elements: []Element{
			{ID: "name", Kind: "recipientName", X: 100, Y: 100, Width: 800, Height: 80, FontSize: 40, FontFamily: "Noto Sans Display"},
			{ID: "event", Kind: "eventName", X: 100, Y: 220, Width: 800, Height: 60, FontSize: 28},
			{ID: "qr", Kind: "verificationQr", X: 900, Y: 600, Width: 130, Height: 130},
		},
	}

	pdf, err := service.renderLayoutPDF(t.Context(), layout, PreviewData{RecipientName: "Ada", EventName: "SKY"}, "https://skyl.app/c/example", assets)
	if err != nil {
		t.Fatal(err)
	}
	if string(pdf) != "%PDF-composed" || !bytes.Equal(renderer.background, background) {
		t.Fatalf("pdf=%q background=%q", pdf, renderer.background)
	}
	// Without a placement the renderer scales the PDF by its page, which
	// pdf-tools reads (once: it is cached).
	if renderer.box != (PDFPage{WidthPt: 600, HeightPt: 450}) || tools.inspects != 1 {
		t.Fatalf("box %+v, inspects %d", renderer.box, tools.inspects)
	}
	if strings.Contains(renderer.html, "data:application/pdf") || !strings.Contains(renderer.html, "background:transparent") {
		t.Fatalf("overlay HTML must stay transparent: %s", renderer.html)
	}
}

// A PDF background printed without a placement needs pdf-tools for its
// page: without it 503 pdf_tools_unavailable; a PDF of two pages or an
// encrypted one is refused by code, before anything is printed.
func TestRenderLayoutPDFBackgroundWithoutPlacementNeedsItsPage(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	assets := renderAssetReader{assets: map[uuid.UUID]Asset{id: {ContentType: "application/pdf", Data: []byte("%PDF-1.7 background")}}}
	layout := Layout{Width: 1123, Height: 794, Orientation: "landscape", BackgroundMediaID: &id}
	for name, tc := range map[string]struct {
		tools PDFTools
		check func(error) bool
	}{
		"no pdf-tools": {nil, func(err error) bool {
			var unavailable *UnavailableError
			return errors.As(err, &unavailable) && unavailable.Code == CodePDFToolsUnavailable
		}},
		"two pages": {&recordingPDFTools{info: PDFInfo{Pages: 2, WidthPt: 600, HeightPt: 450}}, func(err error) bool {
			var refused *InvalidError
			return errors.As(err, &refused) && refused.Code == CodeBackgroundPDFPages
		}},
		"encrypted": {&recordingPDFTools{info: PDFInfo{Pages: 1, WidthPt: 600, HeightPt: 450, Encrypted: true}}, func(err error) bool {
			var refused *InvalidError
			return errors.As(err, &refused) && refused.Code == CodeBackgroundPDFEncrypted
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			renderer := &backgroundRecorder{}
			s := &service{render: renderer, pdfTools: tc.tools, pdfCache: newPDFCaches()}
			_, err := s.renderLayoutPDF(t.Context(), layout, PreviewData{RecipientName: "Ada"}, "https://skyl.app/c/example", assets)
			if !tc.check(err) || renderer.html != "" {
				t.Fatalf("err %v, printed %t", err, renderer.html != "")
			}
		})
	}
}
