package httpx_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

const aPhone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Mobile/15E148"

// hop follows skyl.app/path as a browser, and answers where it goes.
func (e *newsEnv) hop(path, userAgent string) string {
	e.t.Helper()
	req := httptest.NewRequest(fiber.MethodGet, "/v1/go/"+path, nil)
	req.Header.Set(fiber.HeaderUserAgent, userAgent)
	resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusFound {
		e.t.Fatalf("hop %s: %d", path, resp.StatusCode)
	}
	return resp.Header.Get(fiber.HeaderLocation)
}

// personalLink makes a short link of as's own and answers its id.
func (e *newsEnv) personalLink(as, target, alias string) string {
	e.t.Helper()
	r := e.send(as, fiber.MethodPost, "/v1/urls", `{"url":"`+target+`","alias":"`+alias+`"}`)
	if r.status != 201 {
		e.t.Fatalf("link %s: %d %s", alias, r.status, r.body)
	}
	return newsDoc(e.t, r)["id"].(string)
}

// linksOf is the links section of the News's measures now, as YK reads it.
func (e *newsEnv) linksOf(id string) string {
	e.t.Helper()
	// The clicks are written at the time they come.
	e.at(time.Since(newsNow))
	r := e.send("yk", fiber.MethodGet, "/v1/news/"+id+"/measures", "")
	if r.status != 200 {
		e.t.Fatalf("measures: %d %s", r.status, r.body)
	}
	links, err := json.Marshal(newsDoc(e.t, r)["links"])
	if err != nil {
		e.t.Fatal(err)
	}
	return string(links)
}

// The News's shared link: opened by whoever may open links, then the same one
// for everybody who reads the News; a disabled one is replaced.
func TestNewsShortLink(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	waiting, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	path := func(id string) string { return "/v1/news/" + id + "/short-link" }
	wantStatus(t, "a draft's", e.send("yk", fiber.MethodPut, path(waiting), "").rawResponse, 409, news.CodeNotPublished)
	wantStatus(t, "a draft's", e.send("yk", fiber.MethodGet, path(waiting), "").rawResponse, 409, news.CodeNotPublished)
	appOnly := e.livePublished(newsAirlab, strings.Replace(fullHaber, `"kind"`, `"surfaces":["uygulama"],"kind"`, 1))
	wantStatus(t, "without a page", e.send("yk", fiber.MethodPut, path(appOnly), "").rawResponse, 409, news.CodeNoPage)

	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	page := "https://yildizskylab.com/haberler/" + slug
	const channels = `"channels":[{"code":"ig","source":"instagram"},{"code":"wa","source":"whatsapp"},{"code":"in","source":"linkedin"},` +
		`{"code":"yt","source":"youtube"},{"code":"ma","source":"email"}]`
	want := func(name string, r newsResponse, status int, alias string) {
		t.Helper()
		if body := `{"alias":"` + alias + `","shortUrl":"https://skyl.app/` + alias + `","url":"` + page + `?utm_campaign=` + slug + `",` + channels + `}`; r.status != status || string(r.body) != body {
			t.Fatalf("%s: %d %s, want %d %s", name, r.status, r.body, status, body)
		}
	}
	// Somebody's own link has the name the shared one would like.
	e.personalLink("yk", page+"?utm_source=instagram&utm_medium=social&utm_campaign="+slug, slug)
	wantStatus(t, "none yet", e.send("leader", fiber.MethodGet, path(id), "").rawResponse, 404, news.CodeNoShortLink)
	wantStatus(t, "may not open", e.send("leader", fiber.MethodPut, path(id), "").rawResponse, 403, news.CodeShortLinkNotAllowed)
	want("opened", e.send("yk", fiber.MethodPut, path(id), ""), 201, slug+"-2")
	want("again", e.send("admin", fiber.MethodPut, path(id), ""), 200, slug+"-2")
	want("by a reader", e.send("leader", fiber.MethodGet, path(id), ""), 200, slug+"-2")
	want("by a reader", e.send("leader", fiber.MethodPut, path(id), ""), 200, slug+"-2")
	for _, method := range []string{fiber.MethodGet, fiber.MethodPut} {
		wantStatus(t, "an outsider "+method, e.send("outsider", method, path(id), "").rawResponse, 404, "")
		wantStatus(t, "a service "+method, e.send("service", method, path(id), "").rawResponse, 404, "")
		wantStatus(t, "nobody "+method, e.send("", method, path(id), "").rawResponse, 401, "")
		wantStatus(t, "no such id "+method, e.send("yk", method, path("bir"), "").rawResponse, 400, "invalid_id")
	}

	disable := func() {
		t.Helper()
		var link uuid.UUID
		if err := e.pool.QueryRow(context.Background(), `SELECT id FROM urls WHERE url = $1 AND disabled_at IS NULL`, page+"?utm_campaign="+slug).Scan(&link); err != nil {
			t.Fatal(err)
		}
		if r := e.send("yk", fiber.MethodDelete, "/v1/urls/"+link.String(), ""); r.status != 204 {
			t.Fatalf("disable: %d %s", r.status, r.body)
		}
	}
	disable()
	wantStatus(t, "disabled", e.send("yk", fiber.MethodGet, path(id), "").rawResponse, 404, news.CodeNoShortLink)
	want("another", e.send("yk", fiber.MethodPut, path(id), ""), 201, slug+"-3")

	e.mustAction("yk", id, "unpublish", `{"note":"hata"}`)
	want("off the site", e.send("yk", fiber.MethodPut, path(id), ""), 200, slug+"-3")
	disable()
	wantStatus(t, "off the site, a new one", e.send("yk", fiber.MethodPut, path(id), "").rawResponse, 409, news.CodeNotPublished)
}

// The clicks on every link to the News's page are the News's, those made
// before it and those moved to it; a preview's are apart.
func TestNewsLinkClicks(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	page := "https://yildizskylab.com/haberler/" + slug
	if got := e.linksOf(id); got != "null" {
		t.Fatalf("without a link: %s", got)
	}
	e.personalLink("yk", page+"?utm_source=instagram&utm_medium=social&utm_campaign="+slug, "eski")
	moved := e.personalLink("yk", "https://example.test/", "tasinan")
	const none = `{"automated":0,"daily":[],"scans":0,"smallGroup":false,"sources":[],"total":0}`
	if got := e.linksOf(id); got != none {
		t.Fatalf("not clicked: %s", got)
	}
	if r := e.send("yk", fiber.MethodPut, "/v1/news/"+id+"/short-link", ""); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	e.hop("tasinan", aPhone)
	if r := e.send("yk", fiber.MethodPatch, "/v1/urls/"+moved, `{"url":"`+page+`/"}`); r.status != 200 {
		t.Fatalf("move: %d %s", r.status, r.body)
	}
	if to := e.hop(slug+"/wa", "WhatsApp/2.23.20.0"); to != page+"?utm_campaign="+slug+"&utm_source=whatsapp" {
		t.Errorf("the hop goes to %s", to)
	}
	for range 11 {
		e.hop("eski", aPhone)
		e.hop(slug+"/wa", aPhone)
		e.hop("tasinan?utm_source=qr", aPhone)
	}
	e.hop(slug, aPhone)
	e.hop(slug+"/in", aPhone)
	day := time.Now().In(time.FixedZone("Istanbul", 3*60*60)).Format(time.DateOnly)
	want := `{"automated":1,"daily":[{"count":35,"day":"` + day + `"}],"scans":11,"smallGroup":false,"sources":[{"count":11,"source":"instagram"},` +
		`{"count":11,"source":"qr"},{"count":13,"source":"other"}],"total":35}`
	if got := e.linksOf(id); got != want {
		t.Fatalf("clicked: %s\nwant %s", got, want)
	}

	// The list has the totals alone.
	r := e.send("yk", fiber.MethodGet, "/v1/news/measures?ids="+id, "")
	if want := `"links":{"total":35,"scans":11,"automated":1,"smallGroup":false},"views"`; r.status != 200 || !strings.Contains(string(r.body), want) {
		t.Fatalf("the list: %d %s", r.status, r.body)
	}
	// Moved away, the link counts for the News no more.
	if r := e.send("yk", fiber.MethodPatch, "/v1/urls/"+moved, `{"url":"https://example.test/"}`); r.status != 200 {
		t.Fatalf("move: %d %s", r.status, r.body)
	}
	e.hop("tasinan", aPhone)
	if got := e.linksOf(id); got != want {
		t.Fatalf("moved away: %s", got)
	}
}

// Both routes and the measures with clicks answer as the document says.
func TestOpenAPISampleNewsShortLink(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	path, target := "/news/{id}/short-link", "/v1/news/"+id+"/short-link"
	for _, step := range []struct {
		as, method string
		status     int
	}{
		{"leader", fiber.MethodGet, 404}, {"leader", fiber.MethodPut, 403}, {"yk", fiber.MethodPut, 201}, {"yk", fiber.MethodPut, 200}, {"leader", fiber.MethodGet, 200},
	} {
		resp := newsSampleCall(t, e, step.as, step.method, target, "")
		if step.status < 300 && resp.Header.Get(fiber.HeaderCacheControl) != "no-store" {
			t.Errorf("%s: Cache-Control %q", step.method, resp.Header.Get(fiber.HeaderCacheControl))
		}
		newsSampleCheck(t, step.method, path, resp, step.status)
	}
	draft, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	newsSampleCheck(t, fiber.MethodPut, path, newsSampleCall(t, e, "yk", fiber.MethodPut, "/v1/news/"+draft+"/short-link", ""), 409)

	measures := func() {
		t.Helper()
		e.at(time.Since(newsNow))
		newsSampleCheck(t, fiber.MethodGet, "/news/{id}/measures", newsSampleCall(t, e, "leader", fiber.MethodGet, "/v1/news/"+id+"/measures", ""), 200)
		newsSampleCheck(t, fiber.MethodGet, "/news/measures", newsSampleCall(t, e, "leader", fiber.MethodGet, "/v1/news/measures?ids="+id, ""), 200)
	}
	slug := e.slugOf(id)
	e.hop(slug, aPhone)
	measures()
	for range 11 {
		e.hop(slug+"/ig", aPhone)
	}
	measures()
}
