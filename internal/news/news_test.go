package news

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The body's allowlist (spec §4.4): what a writer may keep, and what goes
// with its content, its attributes or its address.
func TestSanitizeBody(t *testing.T) {
	t.Parallel()
	own := "https://cdn.example.test/media/own/page.webp"
	image := func(src string) bool { return src == own }
	for _, c := range []struct {
		name, in, want string
	}{
		{"kept", `<h2>Başlık</h2><p><strong>a</strong> <em>b</em> <s>c</s> <code>d</code></p><ul><li>x</li></ul><ol><li>y</li></ol>`,
			`<h2>Başlık</h2><p><strong>a</strong> <em>b</em> <s>c</s> <code>d</code></p><ul><li>x</li></ul><ol><li>y</li></ol>`},
		{"quote, rule, figure", `<blockquote>q</blockquote><hr><figure><figcaption>f</figcaption></figure><pre>p</pre><br>`,
			`<blockquote>q</blockquote><hr><figure><figcaption>f</figcaption></figure><pre>p</pre><br>`},
		{"script and its content", `<p>a</p><script>alert(1)</script>`, `<p>a</p>`},
		{"style and its content", `<style>p{color:red}</style><p>a</p>`, `<p>a</p>`},
		{"iframe and its content", `<iframe src="https://evil.example"><p>x</p></iframe><p>a</p>`, `<p>a</p>`},
		{"object, embed, svg", `<object data="x"></object><embed src="x"><svg><script>1</script></svg><p>a</p>`, `<p>a</p>`},
		{"on* attributes", `<p onclick="alert(1)" onmouseover="x">a</p>`, `<p>a</p>`},
		{"style and class", `<p style="color:red" class="x" id="y">a</p>`, `<p>a</p>`},
		{"javascript: link", `<a href="javascript:alert(1)">a</a>`, `a`},
		{"JaVaScRiPt with blanks", `<a href=" JaVaScRiPt:alert(1)">a</a>`, `a`},
		{"data: link", `<a href="data:text/html;base64,PHNjcmlwdD4=">a</a>`, `a`},
		{"relative link", `<a href="/admin">a</a>`, `a`},
		{"https link", `<a href="https://yildizskylab.com/x?a=1">a</a>`, `<a href="https://yildizskylab.com/x?a=1">a</a>`},
		{"mailto link", `<a href="mailto:yk@example.test">a</a>`, `<a href="mailto:yk@example.test">a</a>`},
		{"foreign image", `<p>a</p><img src="https://evil.example/x.png" alt="x">`, `<p>a</p>`},
		{"own image", `<img src="` + own + `" alt="Ekip fotoğrafı">`, `<img src="` + own + `" alt="Ekip fotoğrafı">`},
		{"own image without alt", `<img src="` + own + `">`, ``},
		{"own image, blank alt", `<img src="` + own + `" alt="  ">`, ``},
		{"image with onerror", `<img src="` + own + `" alt="a" onerror="alert(1)">`, `<img src="` + own + `" alt="a">`},
		{"javascript image", `<img src="javascript:alert(1)" alt="a">`, ``},
		{"h1 and div unwrapped", `<h1>a</h1><div><p>b</p></div>`, `a<p>b</p>`},
		{"form", `<form action="https://evil.example"><input name="x"><button>b</button></form>`, `b`},
		{"comment", `<p>a<!-- x --></p>`, `<p>a</p>`},
		{"escaped text stays text", `<p>&lt;script&gt;</p>`, `<p>&lt;script&gt;</p>`},
	} {
		got := SanitizeBody(c.in, image)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// No image source: every image goes.
	if got := SanitizeBody(`<img src="`+own+`" alt="a">`, nil); got != "" {
		t.Errorf("no images allowed: %q", got)
	}
	// The editor is told how many images went.
	for in, want := range map[string]int{
		`<p>a</p>`: 0, `<img src="` + own + `" alt="a">`: 0,
		`<img src="https://evil.example/x.png" alt="x"><img src="` + own + `"><img src="` + own + `" alt="a">`: 2,
		`<script>"<img src=x>"</script>`: 0, `<svg><img src="` + own + `" alt="a"></svg>`: 1,
	} {
		if _, got := sanitizeBody(in, image); got != want {
			t.Errorf("%q: %d removed, want %d", in, got, want)
		}
	}
}

func TestSlugify(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Çağrı Şenliği 2026!":              "cagri-senligi-2026",
		"İSTANBUL'da Işık Gösterisi":       "istanbul-da-isik-gosterisi",
		"  GeceKodu: Öğrenci & Üniversite": "gecekodu-ogrenci-ve-universite",
		"Kâğıt Hâlâ Hûzur":                 "kagit-hala-huzur",
		"!!!":                              "haber",
		"":                                 "haber",
		"日本語":                              "haber",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
	long := Slugify(strings.Repeat("uzun kelime ", 20))
	if len(long) > MaxSlug || strings.HasSuffix(long, "-") || !strings.HasPrefix(long, "uzun-kelime") {
		t.Errorf("long slug %q", long)
	}
}

func TestModeFromEnv(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]Mode{"": ModeOff, "off": ModeOff, " on ": ModeOn} {
		got, err := ModeFromEnv(func(string) string { return raw })
		if err != nil || got != want {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{"true", "ON", "pilot"} {
		if _, err := ModeFromEnv(func(string) string { return raw }); err == nil || !strings.Contains(err.Error(), ModeEnv) {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

// The register carried in the binary reads; a broken one does not.
func TestSurfaces(t *testing.T) {
	t.Parallel()
	surfaces, err := LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ana-site", "uygulama", "artlab", "yildizjam", "skydays", "arge"} {
		if _, ok := surfaces.Get(key); !ok {
			t.Errorf("%s missing", key)
		}
	}
	if got := strings.Join(surfaces.TeamSurfaces("/UYELER/ORGANIZASYON/ARTLAB/TASARIM"), ","); got != "ana-site,uygulama,artlab" {
		t.Errorf("ARTLAB's Sub-team: %s", got)
	}
	// The Site editor rule's Teams (CONTEXT, ADR-0056): AIRLAB edits
	// ARTLAB's site, GAMELAB YıldızJam's, SKYSEC SkyDays'.
	for path, want := range map[string]string{
		"/UYELER/ARGE/AIRLAB":            "ana-site,uygulama,artlab,arge",
		"/UYELER/ARGE/GAMELAB":           "ana-site,uygulama,yildizjam,arge",
		"/UYELER/ARGE/SKYSEC/CTF":        "ana-site,uygulama,skydays,arge",
		"/UYELER/ORGANIZASYON/YILDIZJAM": "ana-site,uygulama,yildizjam",
		"/UYELER/ORGANIZASYON/SKYDAYS":   "ana-site,uygulama,skydays",
		"/UYELER/ORGANIZASYON/GECEKODU":  "ana-site,uygulama",
	} {
		if got := strings.Join(surfaces.TeamSurfaces(path), ","); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	// A Lab's News may choose the event site it runs; the organising Team's
	// News targets it by default (orchestrator 2026-12-02); the AR-GE area's
	// Teams target AR-GE's site.
	for path, want := range map[string]string{
		"/UYELER/ARGE/AIRLAB":            "ana-site,uygulama,arge",
		"/UYELER/ARGE/SKYSEC/CTF":        "ana-site,uygulama,arge",
		"/UYELER/ORGANIZASYON/ARTLAB":    "ana-site,uygulama,artlab",
		"/UYELER/ORGANIZASYON/YILDIZJAM": "ana-site,uygulama,yildizjam",
		"/UYELER/ORGANIZASYON/GECEKODU":  "ana-site,uygulama",
		"":                               "ana-site,uygulama",
	} {
		if got := strings.Join(surfaces.DefaultSurfaces(path), ","); got != want {
			t.Errorf("default of %s: %s, want %s", path, got, want)
		}
	}
	if got := strings.Join(surfaces.OwnTeamSurfaces("/UYELER/ARGE/AIRLAB"), ","); got != "arge" {
		t.Errorf("AIRLAB's own sites: %s", got)
	}
	// SkyDays' site is not ours; AR-GE's, ARTLAB's and YıldızJam's have no
	// News pages yet: none is ever canonical.
	for _, key := range []string{"skydays", "arge", "uygulama", "artlab", "yildizjam"} {
		if x, _ := surfaces.Get(key); x.URL != "" || len(x.Paths) != 0 {
			t.Errorf("%s has pages: %+v", key, x)
		}
	}
	if x, _ := surfaces.Get("ana-site"); x.Paths[KindHaber] != "/haberler/{slug}" || x.Paths[KindDuyuru] != "/duyurular/{slug}" {
		t.Errorf("the main site's pages %v", x.Paths)
	}
	if got := strings.Join(surfaces.TeamSurfaces(""), ","); got != "ana-site,uygulama" {
		t.Errorf("the club: %s", got)
	}
	if got := strings.Join(surfaces.OwnTeamSurfaces("/UYELER/ORGANIZASYON/artlab"), ","); got != "artlab" {
		t.Errorf("own, case aside: %s", got)
	}
	for name, body := range map[string]string{
		"empty":          `{"surfaces":[]}`,
		"twice":          `{"surfaces":[{"key":"a","name":"A","everyone":true},{"key":"a","name":"B","everyone":true}]}`,
		"bad key":        `{"surfaces":[{"key":"Ana Site","name":"A","everyone":true}]}`,
		"no name":        `{"surfaces":[{"key":"a","everyone":true}]}`,
		"http root":      `{"surfaces":[{"key":"a","name":"A","url":"http://x.test","paths":{"haber":"/h/{slug}","duyuru":"/d/{slug}"},"everyone":true}]}`,
		"no slug":        `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","paths":{"haber":"/h","duyuru":"/d/{slug}"},"everyone":true}]}`,
		"one kind":       `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","paths":{"haber":"/h/{slug}"},"everyone":true}]}`,
		"another kind":   `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","paths":{"haber":"/h/{slug}","blog":"/b/{slug}"},"everyone":true}]}`,
		"url alone":      `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","everyone":true}]}`,
		"nobody":         `{"surfaces":[{"key":"a","name":"A"}]}`,
		"path code":      `{"surfaces":[{"key":"a","name":"A","ownerTeams":["/UYELER/X"]}]}`,
		"unknown field":  `{"surfaces":[{"key":"a","name":"A","everyone":true,"x":1}]}`,
		"two documents":  `{"surfaces":[{"key":"a","name":"A","everyone":true}]}{}`,
		"hook, no site":  `{"surfaces":[{"key":"a","name":"A","everyone":true,"revalidateUrl":"https://x.test/r"}]}`,
		"hook elsewhere": `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","paths":{"haber":"/h/{slug}","duyuru":"/d/{slug}"},"everyone":true,"revalidateUrl":"https://x.test.evil.test/r"}]}`,
		"hook query":     `{"surfaces":[{"key":"a","name":"A","url":"https://x.test","paths":{"haber":"/h/{slug}","duyuru":"/d/{slug}"},"everyone":true,"revalidateUrl":"https://x.test/r?secret=1"}]}`,
		"default alone":  `{"surfaces":[{"key":"a","name":"A","ownerTeams":["X"],"defaultTeams":["Y"]}]}`,
	} {
		if _, err := ParseSurfaces([]byte(body)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

// A merge patch (RFC 7396): left out keeps, null clears, an object merges,
// a list is replaced; kind and the owner Team never change; an unknown
// field is refused.
func TestApplyPatch(t *testing.T) {
	t.Parallel()
	url := "https://forms.example.test/f/1"
	base := Content{Title: "Başlık", Summary: "Özet", Tags: []string{"a", "b"}, FormURL: &url,
		SEO: &SEO{MetaTitle: "m", MetaDescription: "d"}, Surfaces: []string{"ana-site"}}.normalized()
	got, err := applyPatch(base, []byte(`{"summary":null,"tags":["c"],"seo":{"metaTitle":"yeni"},"formUrl":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Başlık" || got.Summary != "" || strings.Join(got.Tags, ",") != "c" || got.FormURL != nil ||
		got.SEO == nil || got.SEO.MetaTitle != "yeni" || got.SEO.MetaDescription != "d" || strings.Join(got.Surfaces, ",") != "ana-site" {
		b, _ := json.Marshal(got)
		t.Errorf("merged %s", b)
	}
	for name, body := range map[string]string{
		"not an object": `["a"]`, "unknown field": `{"titel":"x"}`, "a list for a text": `{"title":["x"]}`,
		"two documents": `{}{}`, "empty": ``, "null": `null`,
	} {
		if _, err := applyPatch(base, []byte(body)); err != ErrInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, body := range []string{`{"kind":"duyuru"}`, `{"ownerTeamId":null}`} {
		var refused *ProblemError
		if _, err := applyPatch(base, []byte(body)); !asProblem(err, &refused) || refused.Code != CodeKindImmutable {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func asProblem(err error, out **ProblemError) bool {
	p, ok := err.(*ProblemError)
	if ok {
		*out = p
	}
	return ok
}

func TestCursor(t *testing.T) {
	t.Parallel()
	in := Cursor{UpdatedAt: time.Date(2026, 12, 3, 9, 30, 0, 123456000, time.UTC), ID: [16]byte{1, 2, 3}}
	got, err := parseCursor(formatCursor(in))
	if err != nil || got.ID != in.ID || !got.UpdatedAt.Equal(in.UpdatedAt) {
		t.Errorf("%+v %v", got, err)
	}
	for _, raw := range []string{"x", "eA", formatCursor(in)[:5]} {
		if _, err := parseCursor(raw); err == nil {
			t.Errorf("%q read", raw)
		}
	}
}
