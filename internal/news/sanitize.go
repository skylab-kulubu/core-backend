package news

import (
	"bytes"
	"strings"
	"sync"

	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
)

// bodyPolicy is the body's allowlist (spec §4.4): p, br, strong, em, s,
// code, pre, h2, h3, ul, ol, li, blockquote, a with href, hr, img with src
// and alt, figure, figcaption; a link and an image only over https, http
// or mailto (an image over https alone). Everything else goes: script,
// style and iframe with their content, every on* attribute, style and
// class, javascript: and data: addresses, relative addresses.
var bodyPolicy = sync.OnceValue(func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("p", "br", "strong", "em", "s", "code", "pre", "h2", "h3", "ul", "ol", "li", "blockquote", "hr",
		"figure", "figcaption")
	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("src", "alt").OnElements("img")
	p.AllowURLSchemes("https", "http", "mailto")
	p.RequireParseableURLs(true)
	p.AllowRelativeURLs(false)
	p.SkipElementsContent("script", "style", "iframe", "object", "template", "noscript", "svg", "math")
	return p
})

// SanitizeBody cleans a body to the allowlist. An image stays only when
// image says its address is one of this version's own news_image Media
// (ticket 11) and it has an alternative text; nil keeps no image. Readers
// clean again (spec §4.4): this is core's guard, not theirs.
func SanitizeBody(raw string, image func(src string) bool) string {
	clean, _ := sanitizeBody(raw, image)
	return clean
}

// sanitizeBody is SanitizeBody with the number of images it took out: the
// editor's warning (WarnBodyImagesRemoved).
func sanitizeBody(raw string, image func(src string) bool) (string, int) {
	sent := countImages(raw)
	clean := bodyPolicy().Sanitize(raw)
	if strings.Contains(clean, "<img") {
		clean = dropImages(clean, image)
	}
	clean = strings.TrimSpace(clean)
	return clean, max(sent-countImages(clean), 0)
}

// countImages counts the img tags of a body as an HTML parser reads them
// (one inside a script's text is no tag).
func countImages(body string) int {
	if !strings.Contains(strings.ToLower(body), "<img") {
		return 0
	}
	n := 0
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return n
		case html.StartTagToken, html.SelfClosingTagToken:
			if name, _ := z.TagName(); string(name) == "img" {
				n++
			}
		}
	}
}

// dropImages takes out every img whose src image does not allow, or that
// has no alternative text.
func dropImages(clean string, image func(src string) bool) string {
	var out bytes.Buffer
	z := html.NewTokenizer(strings.NewReader(clean))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out.String()
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			if t.Data == "img" && !keepImage(t, image) {
				continue
			}
			out.WriteString(t.String())
		default:
			out.Write(z.Raw())
		}
	}
}

func keepImage(t html.Token, image func(src string) bool) bool {
	var src, alt string
	for _, a := range t.Attr {
		switch a.Key {
		case "src":
			src = a.Val
		case "alt":
			alt = strings.TrimSpace(a.Val)
		}
	}
	return image != nil && src != "" && alt != "" && strings.HasPrefix(src, "https://") && image(src)
}

// imageSources are the addresses of a body's img tags.
func imageSources(body string) map[string]bool {
	out := map[string]bool{}
	if !strings.Contains(body, "<img") {
		return out
	}
	z := html.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			if t.Data != "img" {
				continue
			}
			for _, a := range t.Attr {
				if a.Key == "src" {
					out[a.Val] = true
				}
			}
		}
	}
}
