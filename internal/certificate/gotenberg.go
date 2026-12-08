package certificate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skylab-kulubu/skykit-go/obs"
)

const maxRenderedPDFBytes = 50 << 20

type Gotenberg struct {
	BaseURL      string
	HTTP         *http.Client
	validatedPDF sync.Map
}

func (g *Gotenberg) PDF(ctx context.Context, html string) ([]byte, error) {
	return g.convertHTML(ctx, html, nil, "")
}

// TaggedPDF is PDF with a tagged (accessible) PDF: the structure a screen
// reader follows, an image's alt text as its alternative (Gotenberg's
// generateTaggedPdf). The ticket PDF asks for it (docs/ticket-page.md).
// header, when not empty, is a page of its own that Chromium draws in the
// top margin of every page (Gotenberg's header.html), where the classes
// pageNumber and totalPages are filled in; the document's @page margin makes
// its room.
func (g *Gotenberg) TaggedPDF(ctx context.Context, html, header string) ([]byte, error) {
	return g.convertHTML(ctx, html, nil, header, "generateTaggedPdf")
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

func (g *Gotenberg) PDFWithBackground(ctx context.Context, html string, background []byte) ([]byte, error) {
	switch {
	case g == nil || strings.TrimSpace(g.BaseURL) == "":
		return nil, rendererUnavailable(nil)
	case len(background) > maxRenderedPDFBytes:
		return nil, invalid(CodeBackgroundPDFTooLarge)
	case !bytes.Contains(background[:min(len(background), 1024)], []byte("%PDF-")):
		return nil, invalid(CodeBackgroundPDFUnreadable)
	}
	hash := sha256.Sum256(background)
	if _, ok := g.validatedPDF.Load(hash); !ok {
		if err := g.validateSinglePagePDF(ctx, background); err != nil {
			return nil, err
		}
		g.validatedPDF.Store(hash, struct{}{})
	}
	return g.convertHTML(ctx, html, background, "")
}

// waitsForFit is a certificate page whose script sets fitDoneFlag (it
// embeds fonts). Only the script counts: an element's text is escaped
// and cannot open a <script>.
func waitsForFit(html string) bool {
	at := strings.LastIndex(html, "<script>")
	return at >= 0 && strings.Contains(html[at:], fitDoneFlag)
}

func (g *Gotenberg) convertHTML(ctx context.Context, html string, background []byte, header string, flags ...string) ([]byte, error) {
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
	if len(background) > 0 {
		for key, value := range map[string]string{
			"omitBackground":      "true",
			"watermarkSource":     "pdf",
			"watermarkExpression": "background.pdf",
			// Gotenberg reads the options as a map of strings and refuses
			// a number (400): every value is quoted. pdfcpu draws a
			// watermark on the diagonal unless the rotation is 0.
			"watermarkOptions": `{"scale":"1","opacity":"1","rotation":"0"}`,
		} {
			if err := w.WriteField(key, value); err != nil {
				return nil, err
			}
		}
		backgroundPart, err := w.CreateFormFile("watermark", "background.pdf")
		if err != nil {
			return nil, err
		}
		if _, err := backgroundPart.Write(background); err != nil {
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

func (g *Gotenberg) validateSinglePagePDF(ctx context.Context, background []byte) error {
	if g == nil || strings.TrimSpace(g.BaseURL) == "" {
		return rendererUnavailable(nil)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("files", "background.pdf")
	if err != nil {
		return err
	}
	if _, err := part.Write(background); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/forms/pdfengines/metadata/read", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := g.client().Do(req)
	if err != nil {
		return rendererUnavailable(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return rendererUnavailable(err)
	}
	if resp.StatusCode >= 500 {
		return rendererUnavailable(fmt.Errorf("gotenberg: HTTP %d", resp.StatusCode))
	}
	if resp.StatusCode >= 300 {
		// Gotenberg answers 400 for a file it cannot read.
		return invalid(CodeBackgroundPDFUnreadable)
	}
	metadata := map[string]struct {
		PageCount int    `json:"PageCount"`
		MIMEType  string `json:"MIMEType"`
	}{}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return invalid(CodeBackgroundPDFUnreadable)
	}
	item, ok := metadata["background.pdf"]
	if !ok || (item.MIMEType != "" && !strings.EqualFold(item.MIMEType, "application/pdf")) {
		return invalid(CodeBackgroundPDFUnreadable)
	}
	if item.PageCount != 1 {
		return invalid(CodeBackgroundPDFPages)
	}
	return nil
}

func (g *Gotenberg) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}
	// Our own service: the request's traceparent goes with it.
	return &http.Client{Timeout: 60 * time.Second, Transport: obs.Transport(nil)}
}
