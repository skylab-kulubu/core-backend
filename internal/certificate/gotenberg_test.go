package certificate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestGotenbergPostsHTML(t *testing.T) {
	t.Parallel()
	var gotPath, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotType = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		if r.FormValue("printBackground") != "true" || r.FormValue("preferCssPageSize") != "true" {
			t.Errorf("missing deterministic HTML render flags")
		}
		file, _, err := r.FormFile("files")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		body, _ := io.ReadAll(file)
		if !strings.Contains(string(body), "ARTLAB") {
			t.Errorf("missing HTML file")
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4 g"))
	}))
	t.Cleanup(srv.Close)
	g := &Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
	pdf, err := g.PDF(t.Context(), "<html>ARTLAB</html>")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/forms/chromium/convert/html" {
		t.Fatalf("path %q", gotPath)
	}
	if !strings.HasPrefix(gotType, "multipart/form-data") {
		t.Fatalf("type %s", gotType)
	}
	if string(pdf) != "%PDF-1.4 g" {
		t.Fatalf("pdf %q", pdf)
	}
}

// chromiumPage is what Chromium prints for a 1123 × 794 px page: its
// MediaBox in plain text, rounded as Chromium rounds it.
const chromiumPage = "%PDF-1.4\n3 0 obj\n<</Type /Page /MediaBox [0 0 841.91998 595.91998]>>\nendobj\n"

// backgroundServer is Gotenberg 9 on the two routes a PDF background takes:
// Chromium prints the page transparent, then compose draws the background
// and the page over it. It refuses Gotenberg 8's watermark fields as 9
// does.
type backgroundServer struct {
	t             *testing.T
	page          string // what Chromium prints
	composeStatus int
	mu            sync.Mutex
	paths         []string
	fields        map[string]string
	files         map[string][]byte
	order         []string
}

func (b *backgroundServer) handler(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		b.t.Fatal(err)
	}
	b.paths = append(b.paths, r.URL.Path)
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
		for key, want := range map[string]string{"printBackground": "true", "omitBackground": "true", "preferCssPageSize": "true"} {
			if got := r.FormValue(key); got != want {
				b.t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		_, _ = io.WriteString(w, b.page)
	case "/forms/pdf/compose":
		if b.composeStatus != 0 {
			http.Error(w, "compose", b.composeStatus)
			return
		}
		// Gotenberg 9 refuses to rewrite a signed PDF unless told to drop
		// its signatures; core always says so (a background may be signed).
		if r.FormValue("dropSignatures") != "true" {
			http.Error(w, "Stage 'compose' failed on 'background.pdf': the PDF is signed, and this stage rewrites it, which would remove its signatures; set \"dropSignatures\" to true to remove them", http.StatusBadRequest)
			return
		}
		b.fields = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			b.fields[k] = v[0]
		}
		b.files = map[string][]byte{}
		b.order = nil
		for _, header := range r.MultipartForm.File["files"] {
			f, err := header.Open()
			if err != nil {
				b.t.Fatal(err)
			}
			body, _ := io.ReadAll(f)
			_ = f.Close()
			b.files[header.Filename] = body
			b.order = append(b.order, header.Filename)
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.7 composed"))
	default:
		http.Error(w, "Gotenberg 9 has no "+r.URL.Path, http.StatusNotFound)
	}
}

func newBackgroundServer(t *testing.T) (*backgroundServer, *Gotenberg) {
	b := &backgroundServer{t: t, page: chromiumPage}
	srv := httptest.NewServer(http.HandlerFunc(b.handler))
	t.Cleanup(srv.Close)
	return b, &Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
}

type composed struct {
	Source string  `json:"source"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Scale  float64 `json:"scale"`
}

// A one-page PDF background stays a vector under the page: the page is
// printed transparent, then compose draws the background and, over it,
// the printed page on a page of the printed page's size. The background
// is scaled as Gotenberg 8's watermark "scale 1" did: to the page's width
// when it is wider than tall or square, else to its height, centred.
func TestGotenbergLaysThePDFBackgroundUnderThePage(t *testing.T) {
	t.Parallel()
	const w, h = 841.91998, 595.91998
	for name, tc := range map[string]struct {
		box  PDFPage
		want composed
	}{
		// A placed copy has the layout's page: 1123 × 794 px.
		"placed copy": {PDFPage{WidthPt: 842.25, HeightPt: 595.5}, composed{"background.pdf", 0, (h - 595.5*w/842.25) / 2, w / 842.25}},
		// An A4 portrait PDF on a landscape page: to the height, centred.
		"taller": {PDFPage{WidthPt: 595.276, HeightPt: 841.89}, composed{"background.pdf", (w - 595.276*h/841.89) / 2, 0, h / 841.89}},
		// A square one: to the width; it reaches past the top and bottom.
		"square": {PDFPage{WidthPt: 600, HeightPt: 600}, composed{"background.pdf", 0, (h - w) / 2, w / 600}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, g := newBackgroundServer(t)
			background := []byte("%PDF-1.7 vector background")
			pdf, err := g.PDFWithBackground(t.Context(), "<html>overlay</html>", background, tc.box)
			if err != nil {
				t.Fatal(err)
			}
			server.mu.Lock()
			defer server.mu.Unlock()
			if string(pdf) != "%PDF-1.7 composed" || strings.Join(server.paths, " ") != "/forms/chromium/convert/html /forms/pdf/compose" {
				t.Fatalf("pdf=%q paths=%v", pdf, server.paths)
			}
			if !bytes.Equal(server.files["background.pdf"], background) || string(server.files["page.pdf"]) != chromiumPage {
				t.Fatalf("files %v", server.order)
			}
			if server.fields["paperWidth"] != "841.91998pt" || server.fields["paperHeight"] != "595.91998pt" {
				t.Fatalf("paper %v", server.fields)
			}
			var placements []composed
			if err := json.Unmarshal([]byte(server.fields["placements"]), &placements); err != nil || len(placements) != 2 {
				t.Fatalf("placements %q: %v", server.fields["placements"], err)
			}
			got := placements[0]
			if got.Source != tc.want.Source || !near(got.X, tc.want.X, 1e-6) || !near(got.Y, tc.want.Y, 1e-6) || !near(got.Scale, tc.want.Scale, 1e-9) {
				t.Fatalf("background placed %+v, want %+v", got, tc.want)
			}
			// The page goes over the background, as printed.
			if placements[1] != (composed{Source: "page.pdf", Scale: 1}) {
				t.Fatalf("page placed %+v", placements[1])
			}
		})
	}
}

// What compose or Chromium answer is said by code: a background compose
// cannot read is the template's, a 5xx is the renderer's (tried again), a
// printed page without a size a render failure; a background that is no
// PDF is refused before any call.
func TestGotenbergPDFBackgroundErrors(t *testing.T) {
	t.Parallel()
	box := PDFPage{WidthPt: 842.25, HeightPt: 595.5}
	for name, tc := range map[string]struct {
		compose    int
		page       string
		background string
		box        PDFPage
		code       string
		calls      int
	}{
		"compose refuses the background": {compose: http.StatusBadRequest, code: CodeBackgroundPDFUnreadable, calls: 2},
		"compose is down":                {compose: http.StatusServiceUnavailable, code: CodeRendererUnavailable, calls: 2},
		"a Gotenberg without compose":    {compose: http.StatusNotFound, code: CodeRendererUnavailable, calls: 2},
		"a page without a size":          {page: "%PDF-1.4 no box", code: CodeRenderFailed, calls: 1},
		"pages of two sizes":             {page: chromiumPage + "<</MediaBox [0 0 595.92 841.92]>>", code: CodeRenderFailed, calls: 1},
		"not a PDF":                      {background: "GIF89a", code: CodeBackgroundPDFUnreadable},
		"no box":                         {box: PDFPage{WidthPt: 0, HeightPt: 595.5}, code: CodeBackgroundPDFUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, g := newBackgroundServer(t)
			server.composeStatus = tc.compose
			if tc.page != "" {
				server.page = tc.page
			}
			background, b := "%PDF-1.7 background", box
			if tc.background != "" {
				background = tc.background
			}
			if tc.box != (PDFPage{}) {
				b = tc.box
			}
			_, err := g.PDFWithBackground(t.Context(), "<html>overlay</html>", []byte(background), b)
			var refused *InvalidError
			var unavailable *UnavailableError
			switch {
			case errors.As(err, &refused):
				if refused.Code != tc.code {
					t.Fatalf("code %s, want %s", refused.Code, tc.code)
				}
			case errors.As(err, &unavailable):
				if unavailable.Code != tc.code {
					t.Fatalf("code %s, want %s", unavailable.Code, tc.code)
				}
			default:
				t.Fatalf("err %v, want %s", err, tc.code)
			}
			server.mu.Lock()
			defer server.mu.Unlock()
			if len(server.paths) != tc.calls {
				t.Fatalf("calls %v", server.paths)
			}
		})
	}
}

func TestPrintedPageSize(t *testing.T) {
	t.Parallel()
	for pdf, want := range map[string][2]float64{
		chromiumPage: {841.91998, 595.91998},
		"<</MediaBox[0 0 600 450]>> <</MediaBox [ 0 0 600 450 ]>>": {600, 450},
		"<</MediaBox [10 20 610 470]>>":                            {600, 450},
	} {
		w, h, ok := printedPageSize([]byte(pdf))
		if !ok || w != want[0] || h != want[1] {
			t.Errorf("%q: %g × %g %v", pdf, w, h, ok)
		}
	}
	for _, pdf := range []string{"%PDF-1.4", "<</MediaBox [0 0 0 450]>>", "<</MediaBox [0 0 600 450]>> <</MediaBox [0 0 450 600]>>"} {
		if _, _, ok := printedPageSize([]byte(pdf)); ok {
			t.Errorf("%q has a size", pdf)
		}
	}
}

// The ticket PDF asks for a tagged PDF; the certificate's does not change.
func TestGotenbergTaggedPDF(t *testing.T) {
	t.Parallel()
	tagged := map[string]string{}
	headers := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		files := r.MultipartForm.File["files"]
		if len(files) == 0 || files[0].Filename != "index.html" {
			t.Fatalf("files %v", files)
		}
		read := func(i int) string {
			f, err := files[i].Open()
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			body, _ := io.ReadAll(f)
			return string(body)
		}
		body := read(0)
		tagged[body] = r.FormValue("nativeTaggedPdf")
		for i, f := range files[1:] {
			if f.Filename != "header.html" {
				t.Fatalf("file %q", f.Filename)
			}
			headers[body] = read(i + 1)
		}
		_, _ = w.Write([]byte("%PDF-1.7 t"))
	}))
	t.Cleanup(srv.Close)
	g := &Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := g.TaggedPDF(t.Context(), "<html>bilet</html>", "<html>Sayfa <span class=\"pageNumber\"></span></html>"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.TaggedPDF(t.Context(), "<html>başlıksız</html>", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PDF(t.Context(), "<html>sertifika</html>"); err != nil {
		t.Fatal(err)
	}
	if tagged["<html>bilet</html>"] != "true" || tagged["<html>sertifika</html>"] != "" {
		t.Fatalf("nativeTaggedPdf %v", tagged)
	}
	// The ticket's page head goes as header.html; the others send none.
	if len(headers) != 1 || headers["<html>bilet</html>"] != "<html>Sayfa <span class=\"pageNumber\"></span></html>" {
		t.Fatalf("headers %v", headers)
	}
}

// The map's picture: the page, its size, a JPEG of the quality, taken once
// the fonts are in; anything but a JPEG back is an error.
func TestGotenbergScreenshot(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got map[string]string
	var path, page string
	answer := []byte{0xff, 0xd8, 0xff, 0xe0, 'j'}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		path = r.URL.Path
		got = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			got[k] = v[0]
		}
		file, _, err := r.FormFile("files")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(file)
		page = string(body)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(srv.Close)
	g := &Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
	shot, err := g.Screenshot(t.Context(), "<html>harita</html>", 1280, 480, 82)
	if err != nil || string(shot) != string(answer) {
		t.Fatalf("%q %v", shot, err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]string{"width": "1280", "height": "480", "clip": "true", "format": "jpeg", "quality": "82", "waitDelay": "500ms"}
	if path != "/forms/chromium/screenshot/html" || page != "<html>harita</html>" || len(got) != len(want) {
		t.Fatalf("%s %q %v", path, page, got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q", k, got[k])
		}
	}
	answer = []byte("<html>bir hata</html>")
	mu.Unlock()
	defer mu.Lock()
	if _, err := g.Screenshot(t.Context(), "<html>harita</html>", 1280, 480, 82); err == nil {
		t.Fatal("a page that is not a JPEG was taken")
	}
	if _, err := g.Screenshot(t.Context(), "<html>harita</html>", 0, 480, 82); err == nil {
		t.Fatal("no width")
	}
}

// A certificate page that embeds fonts fits its text after they are in and
// is printed once it says so; any other page is posted as before.
func TestGotenbergWaitsForFittedText(t *testing.T) {
	t.Parallel()
	var got string
	var has bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		_, has = r.MultipartForm.Value["waitForExpression"]
		got = r.FormValue("waitForExpression")
		_, _ = w.Write([]byte("%PDF-1.4 g"))
	}))
	t.Cleanup(srv.Close)
	g := &Gotenberg{BaseURL: srv.URL, HTTP: srv.Client()}
	for html, want := range map[string]string{
		"<main>Ada</main><script>document.fonts.ready.then(function(){try{}finally{" + fitDoneFlag + "}})</script>": fitDoneExpression,
		"<main>Ada</main><script>fit()</script>":                 "",
		"<main>" + fitDoneFlag + "</main><script>fit()</script>": "",
		"<html>ARTLAB</html>":                                    "",
	} {
		if _, err := g.PDF(t.Context(), html); err != nil {
			t.Fatal(err)
		}
		if got != want || has != (want != "") {
			t.Errorf("%s: waitForExpression %q (sent %v), want %q", html, got, has, want)
		}
	}
}

// A refusal is logged by its start, printable characters only.
func TestShortAnswer(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 400)
	if got := shortAnswer([]byte(long)); len(got) != 300 {
		t.Fatalf("%d bytes", len(got))
	}
	if got := shortAnswer([]byte("Stage 'compose'\x00 failed\n")); got != "Stage 'compose'  failed" {
		t.Fatalf("%q", got)
	}
}
