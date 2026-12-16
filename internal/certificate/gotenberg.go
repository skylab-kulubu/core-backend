package certificate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/skylab-kulubu/skykit-go/obs"
)

const maxRenderedPDFBytes = 50 << 20

// Gotenberg is core's client of Gotenberg 9 (deploy/compose.yaml pins the
// image): Chromium prints the HTML pages, and compose lays a PDF background
// under a certificate's page.
type Gotenberg struct {
	BaseURL string
	HTTP    *http.Client
}

func (g *Gotenberg) PDF(ctx context.Context, html string) ([]byte, error) {
	return g.convertHTML(ctx, html, false, "")
}

// TaggedPDF is PDF with a tagged (accessible) PDF: the structure a screen
// reader follows, an image's alt text as its alternative (Gotenberg's
// nativeTaggedPdf). The ticket PDF asks for it (docs/ticket-page.md).
// header, when not empty, is a page of its own that Chromium draws in the
// top margin of every page (Gotenberg's header.html), where the classes
// pageNumber and totalPages are filled in; the document's @page margin makes
// its room.
func (g *Gotenberg) TaggedPDF(ctx context.Context, html, header string) ([]byte, error) {
	return g.convertHTML(ctx, html, false, header, "nativeTaggedPdf")
}

// Screenshot is a picture of the HTML page, width × height CSS pixels, as a
// JPEG of the quality (Gotenberg's screenshot route), taken half a second
// after the page loaded, when its embedded fonts are in. The Event map is
// drawn with it (docs/event-map.md).
func (g *Gotenberg) Screenshot(ctx context.Context, html string, width, height, quality int) ([]byte, error) {
	if g == nil || strings.TrimSpace(g.BaseURL) == "" || width <= 0 || height <= 0 || quality <= 0 || quality > 100 {
		return nil, ErrInvalid
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", "index.html")
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(part, html); err != nil {
		return nil, err
	}
	for _, field := range [][2]string{
		{"width", strconv.Itoa(width)},
		{"height", strconv.Itoa(height)},
		{"clip", "true"},
		{"format", "jpeg"},
		{"quality", strconv.Itoa(quality)},
		// A short wait for the embedded fonts, which works with or without
		// JavaScript (a Gotenberg may run with it off).
		{"waitDelay", "500ms"},
	} {
		if err := w.WriteField(field[0], field[1]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/forms/chromium/screenshot/html", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := g.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRenderedPDFBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 || len(body) < 3 || len(body) > maxRenderedPDFBytes || !bytes.HasPrefix(body, []byte{0xff, 0xd8, 0xff}) {
		return nil, ErrInvalid
	}
	return body, nil
}

// PDFWithBackground prints html over a one-page PDF background, which stays
// a vector. Gotenberg draws a PDF only over a page, never under it, so this
// takes two calls: Chromium prints the page with a transparent background,
// then compose (/forms/pdf/compose) draws the background's page and, over
// it, the printed page on a new page of the printed page's size. box is the
// background's page in pt as a viewer shows it (pdf-tools' inspect; a
// placed copy has the layout's page). The background is scaled to the
// page's width when it is wider than tall or square, else to its height,
// and centred, the page cutting off what reaches past it: how certificates
// have always printed a PDF background (LegacyPDFPlacement). compose keeps
// no links or tags of the printed page; a certificate page has none.
func (g *Gotenberg) PDFWithBackground(ctx context.Context, html string, background []byte, box PDFPage) ([]byte, error) {
	switch {
	case g == nil || strings.TrimSpace(g.BaseURL) == "":
		return nil, rendererUnavailable(nil)
	case len(background) > maxRenderedPDFBytes:
		return nil, invalid(CodeBackgroundPDFTooLarge)
	case !bytes.Contains(background[:min(len(background), 1024)], []byte("%PDF-")):
		return nil, invalid(CodeBackgroundPDFUnreadable)
	case !finite(box.WidthPt, box.HeightPt) || box.WidthPt <= 0 || box.HeightPt <= 0:
		return nil, invalid(CodeBackgroundPDFUnreadable)
	}
	page, err := g.convertHTML(ctx, html, true, "")
	if err != nil {
		return nil, err
	}
	width, height, ok := printedPageSize(page)
	if !ok {
		return nil, invalid(CodeRenderFailed)
	}
	return g.compose(ctx, page, background, width, height, box)
}

// composePlacement is one page compose draws: x and y in pt from the new
// page's bottom-left corner.
type composePlacement struct {
	Source string  `json:"source"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Scale  float64 `json:"scale"`
}

// compose draws the background's page, then the printed page over it, on
// a new width × height pt page (the printed page's).
func (g *Gotenberg) compose(ctx context.Context, page, background []byte, width, height float64, box PDFPage) ([]byte, error) {
	k := width / box.WidthPt
	if box.WidthPt < box.HeightPt {
		k = height / box.HeightPt
	}
	placements, err := json.Marshal([]composePlacement{
		{Source: "background.pdf", X: (width - box.WidthPt*k) / 2, Y: (height - box.HeightPt*k) / 2, Scale: k},
		{Source: "page.pdf", Scale: 1},
	})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, file := range []struct {
		name string
		data []byte
	}{{"background.pdf", background}, {"page.pdf", page}} {
		part, err := w.CreateFormFile("files", file.name)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(file.data); err != nil {
			return nil, err
		}
	}
	for _, field := range [][2]string{
		{"paperWidth", strconv.FormatFloat(width, 'f', -1, 64) + "pt"},
		{"paperHeight", strconv.FormatFloat(height, 'f', -1, 64) + "pt"},
		{"placements", string(placements)},
		// compose writes a new PDF, which cannot keep a signature: without
		// this Gotenberg refuses a signed background (400). compose draws
		// only the background's page content, none of its annotations (a
		// signature box's appearance, form fields, links, comments), as
		// Gotenberg 8's watermark did; an unsigned PDF is not changed.
		{"dropSignatures", "true"},
	} {
		if err := w.WriteField(field[0], field[1]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/forms/pdf/compose", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := g.client().Do(req)
	if err != nil {
		return nil, rendererUnavailable(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRenderedPDFBytes+1))
	if err != nil {
		return nil, rendererUnavailable(err)
	}
	// A 404: a Gotenberg without compose (8 or older), not the one core
	// runs with; tried again, as once it is replaced the print passes.
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusNotFound {
		return nil, rendererUnavailable(fmt.Errorf("gotenberg: compose: HTTP %d", resp.StatusCode))
	}
	// Another 4xx: Gotenberg could not read the background (the printed
	// page is its own Chromium's). Its answer says why; the files it names
	// are core's own (background.pdf, page.pdf).
	if resp.StatusCode >= 300 {
		log.Printf("WARN certificate renderer: compose refused the background (HTTP %d): %s", resp.StatusCode, shortAnswer(body))
		return nil, invalid(CodeBackgroundPDFUnreadable)
	}
	if len(body) == 0 || len(body) > maxRenderedPDFBytes || !bytes.HasPrefix(body, []byte("%PDF-")) {
		return nil, invalid(CodeRenderFailed)
	}
	return body, nil
}

// shortAnswer is the start of an error answer for the log: at most 300
// bytes, printable characters only.
func shortAnswer(body []byte) string {
	text := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, string(body[:min(len(body), 300)]))
	return strings.TrimSpace(strings.ToValidUTF8(text, ""))
}

// mediaBox is a page's MediaBox as Chromium (Skia) writes it, in plain
// text: "/MediaBox [0 0 841.91998 595.91998]".
var mediaBox = regexp.MustCompile(`/MediaBox\s*\[\s*(-?[0-9.]+)\s+(-?[0-9.]+)\s+(-?[0-9.]+)\s+(-?[0-9.]+)\s*\]`)

// printedPageSize is the size in pt of the pages Chromium printed. Chromium
// rounds the CSS page size (1123 × 794 px is 841.92 × 595.92 pt, not 842.25
// × 595.5), so it is read from what it printed; every page must have the
// same.
func printedPageSize(pdf []byte) (float64, float64, bool) {
	var width, height float64
	matches := mediaBox.FindAllSubmatch(pdf, -1)
	for i, m := range matches {
		var n [4]float64
		for j := range n {
			v, err := strconv.ParseFloat(string(m[j+1]), 64)
			if err != nil || !finite(v) {
				return 0, 0, false
			}
			n[j] = v
		}
		w, h := n[2]-n[0], n[3]-n[1]
		if i > 0 && (w != width || h != height) {
			return 0, 0, false
		}
		width, height = w, h
	}
	return width, height, len(matches) > 0 && width > 0 && height > 0
}

// waitsForFit is a certificate page whose script sets fitDoneFlag (it
// embeds fonts). Only the script counts: an element's text is escaped
// and cannot open a <script>.
func waitsForFit(html string) bool {
	at := strings.LastIndex(html, "<script>")
	return at >= 0 && strings.Contains(html[at:], fitDoneFlag)
}

// convertHTML prints html with Chromium (/forms/chromium/convert/html);
// transparent leaves the page's background out, for a PDF background to
// show under it.
func (g *Gotenberg) convertHTML(ctx context.Context, html string, transparent bool, header string, flags ...string) ([]byte, error) {
	if g == nil || strings.TrimSpace(g.BaseURL) == "" {
		return nil, rendererUnavailable(nil)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", "index.html")
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(part, html); err != nil {
		return nil, err
	}
	if header != "" {
		headerPart, err := w.CreateFormFile("files", "header.html")
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(headerPart, header); err != nil {
			return nil, err
		}
	}
	for key, value := range map[string]string{
		"printBackground":   "true",
		"preferCssPageSize": "true",
	} {
		if err := w.WriteField(key, value); err != nil {
			return nil, err
		}
	}
	for _, flag := range flags {
		if err := w.WriteField(flag, "true"); err != nil {
			return nil, err
		}
	}
	if waitsForFit(html) {
		// Gotenberg checks the expression every 100 ms until it is true
		// or the request times out (a 5xx, renderer_unavailable, tried
		// again); with JavaScript off it does not wait.
		if err := w.WriteField("waitForExpression", fitDoneExpression); err != nil {
			return nil, err
		}
	}
	if transparent {
		if err := w.WriteField("omitBackground", "true"); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/forms/chromium/convert/html", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	client := g.client()
	resp, err := client.Do(req)
	if err != nil {
		return nil, rendererUnavailable(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRenderedPDFBytes+1))
	if err != nil {
		return nil, rendererUnavailable(err)
	}
	if resp.StatusCode >= 500 {
		return nil, rendererUnavailable(fmt.Errorf("gotenberg: HTTP %d", resp.StatusCode))
	}
	// A 4xx: Gotenberg refused what core sent, which a retry does not change.
	if resp.StatusCode >= 300 || len(body) == 0 || len(body) > maxRenderedPDFBytes || !bytes.HasPrefix(body, []byte("%PDF-")) {
		return nil, invalid(CodeRenderFailed)
	}
	return body, nil
}

func (g *Gotenberg) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	// Our own service: the request's traceparent goes with it.
	return &http.Client{Timeout: 60 * time.Second, Transport: obs.Transport(nil)}
}
