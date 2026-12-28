//go:build inscribedit

package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/testinscribed"
)

// The News collection of a real inscribed (docs/ci.md "Inscribed"): only
// core's publisher writes it, and it holds only what is published. Opt-in, behind the inscribedit build tag (Docker, Linux):
//
//	go test -tags inscribedit -run '^TestInscribed' ./internal/httpx/

const inscribedNews = "/collections/news"

// publisherToken is the publisher's, as Keycloak gives its client.
func publisherToken(t *testing.T, srv *testinscribed.Server) string {
	t.Helper()
	return srv.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "azp": "core-news-publisher",
		"roles": []string{"content:read", "content:write"}})
}

// inscribedWrite is a write path of the collection.
type inscribedWrite struct {
	name, method, path, body string
	// refused is the answer to an editor who is not the publisher,
	// publisher the publisher's.
	refused, publisher int
}

// inscribedWrites is every write path of the collection. The records are at
// version 1: "duran" and "silinecek" live, "arsivdeki" archived.
func inscribedWrites() []inscribedWrite {
	const data = `"data":{"title":"Başlık","body":"<p>Gövde</p>","kind":"haber"}`
	return []inscribedWrite{
		// The collection's slugs are its writer's: inscribed refuses a
		// record without one before it asks who sends it, the publisher's
		// too.
		{"create", http.MethodPost, "/", `{` + data + `}`, 400, 400},
		{"write a new slug", http.MethodPut, "/yeni", `{` + data + `}`, 403, 200},
		{"write a record", http.MethodPut, "/duran", `{` + data + `,"version":1}`, 403, 200},
		// Slugs do not change in this collection.
		{"rename", http.MethodPut, "/duran/slug", `{"slug":"tasinan","version":1}`, 403, 400},
		{"archive", http.MethodDelete, "/silinecek?version=1", "", 403, 200},
		{"restore", http.MethodPost, "/arsivdeki/restore?version=1", "", 403, 200},
		{"draft of a new record", http.MethodPost, "/drafts", `{` + data + `}`, 403, 204},
		{"draft of a record", http.MethodPut, "/duran/draft", `{` + data + `}`, 403, 204},
		// A draft is its writer's: an editor discards their own, here none,
		// and never the publisher's.
		{"discard the draft of a new record", http.MethodDelete, "/drafts", "", 204, 204},
		{"discard the draft of a record", http.MethodDelete, "/duran/draft", "", 204, 204},
		// No slug changed, so none left an alias to release.
		{"release an alias", http.MethodDelete, "/duran/alias", "", 404, 404},
	}
}

// Whoever is not core's publisher writes nothing, whatever roles they hold:
// after each write path the collection, the publisher's drafts included, is
// as it was. The same requests go through with the publisher's token.
func TestInscribedRefusesEveryoneButThePublisher(t *testing.T) {
	srv := testinscribed.Start(t)
	publisher := publisherToken(t, srv)
	for _, slug := range []string{"duran", "silinecek", "arsivdeki"} {
		status, body := srv.Do(t, publisher, http.MethodPut, inscribedNews+"/"+slug, `{"data":{"title":"`+slug+`","body":"<p>b</p>","kind":"haber"}}`)
		if status != 200 {
			t.Fatalf("seeding %s: %d %s", slug, status, body)
		}
	}
	if status, body := srv.Do(t, publisher, http.MethodDelete, inscribedNews+"/arsivdeki?version=1", ""); status != 200 {
		t.Fatalf("archiving: %d %s", status, body)
	}
	const draft = "taslakmetni"
	for _, w := range []struct{ method, path string }{{http.MethodPost, "/drafts"}, {http.MethodPut, "/duran/draft"}} {
		if status, body := srv.Do(t, publisher, w.method, inscribedNews+w.path, `{"data":{"title":"`+draft+`"}}`); status != 204 {
			t.Fatalf("the publisher's draft at %s: %d %s", w.path, status, body)
		}
	}
	// What the publisher reads: the records, the archived ones and its
	// drafts.
	collection := func() string {
		out := ""
		for _, archived := range []string{"false", "true"} {
			status, body := srv.Do(t, publisher, http.MethodGet, inscribedNews+"?limit=100&archived="+archived, "")
			if status != 200 {
				t.Fatalf("listing: %d %s", status, body)
			}
			out += body + "\n"
		}
		return out
	}
	before := collection()
	if strings.Count(before, `"slug":"`) < 3 || strings.Count(before, draft) != 2 {
		t.Fatalf("the seeded records and drafts are not listed: %s", before)
	}

	person := func(azp string, roles ...string) string {
		return srv.Token(t, jwt.MapClaims{"sub": uuid.NewString(), "azp": azp, "roles": roles,
			"email": "yk@example.test", "groups": []string{"/UYELER/YK"}})
	}
	for _, who := range []struct {
		name, token string
		// all is the one answer to every path (0: the path's refused).
		all int
	}{
		{"an editor on the panel", person("frontend-main", "content:read", "content:write"), 0},
		{"an editor on SkyApp", person("skyapp", "content:read", "content:write"), 0},
		{"inscribed's admin", person("frontend-main", "content:read", "content:write", "client:admin", "service:admin"), 0},
		{"the publisher's client without the role", srv.Token(t, jwt.MapClaims{"sub": uuid.NewString(),
			"azp": "core-news-publisher", "roles": []string{"content:read"}}), 403},
		{"nobody", "", 401},
	} {
		for _, w := range inscribedWrites() {
			want := w.refused
			if who.all != 0 {
				want = who.all
			}
			if status, _ := srv.Do(t, who.token, w.method, inscribedNews+w.path, w.body); status != want {
				t.Errorf("%s, %s: %d, want %d", who.name, w.name, status, want)
			}
			if after := collection(); after != before {
				t.Errorf("%s, %s: the collection changed", who.name, w.name)
				before = after
			}
		}
	}

	for _, w := range inscribedWrites() {
		if status, body := srv.Do(t, publisher, w.method, inscribedNews+w.path, w.body); status != w.publisher {
			t.Errorf("the publisher, %s: %d, want %d: %s", w.name, status, w.publisher, body)
		}
	}

	if after := collection(); strings.Contains(after, "draftData") {
		t.Errorf("the publisher's drafts are still there: %s", after)
	}

	// The publisher writes News and nothing else: neither a Team's page
	// nor a site's blocks.
	for _, w := range []struct{ name, path, body string }{
		{"a Team's page", "/collections/teams/airlab", `{"data":{"desc":"d","recruiting":false}}`},
		{"a site's blocks", "/content", `{"slug":"ana-sayfa","blocks":[]}`},
	} {
		if status, body := srv.Do(t, publisher, http.MethodPut, w.path, w.body); status != 403 {
			t.Errorf("the publisher, %s: %d, want 403: %s", w.name, status, body)
		}
	}
}

// inscribedTokens gives the publisher a token of the test's.
type inscribedTokens struct{ token string }

func (k inscribedTokens) Token(context.Context) (string, error) { return k.token, nil }
func (inscribedTokens) Invalidate()                             {}

// hidden is in every text of a version readers must not get.
const hidden = "gizlisurum"

// inscribedReader reads the collection as a site does: without a token.
type inscribedReader struct {
	t   *testing.T
	srv *testinscribed.Server
}

type publicRecord struct {
	Slug string         `json:"slug"`
	Data map[string]any `json:"data"`
}

// list is every record of the collection by its coreId, and the answer.
func (r inscribedReader) list() (map[string]publicRecord, string) {
	r.t.Helper()
	status, raw := r.srv.Do(r.t, "", http.MethodGet, inscribedNews+"?limit=100", "")
	var page struct {
		Items []publicRecord `json:"items"`
		Total int            `json:"total"`
	}
	if err := json.Unmarshal([]byte(raw), &page); status != 200 || err != nil || page.Total != len(page.Items) {
		r.t.Fatalf("list: %d %v %s", status, err, raw)
	}
	out := map[string]publicRecord{}
	for _, item := range page.Items {
		out[fmt.Sprint(item.Data["coreId"])] = item
	}
	return out, raw
}

// record is the record at slug (ok: there is one), and the answer.
func (r inscribedReader) record(slug string) (rec publicRecord, raw string, ok bool) {
	r.t.Helper()
	status, raw := r.srv.Do(r.t, "", http.MethodGet, inscribedNews+"/"+url.PathEscape(slug), "")
	switch status {
	case 200:
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			r.t.Fatalf("%s: %v", raw, err)
		}
		return rec, raw, true
	case 404:
		return rec, raw, false
	}
	r.t.Fatalf("read %s: %d %s", slug, status, raw)
	return rec, raw, false
}

// found is how many records the collection's two searches find for word.
func (r inscribedReader) found(word string) int {
	r.t.Helper()
	n := 0
	for _, path := range []string{"?q=", "/lookup?q="} {
		status, raw := r.srv.Do(r.t, "", http.MethodGet, inscribedNews+path+word, "")
		var page struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal([]byte(raw), &page); status != 200 || err != nil {
			r.t.Fatalf("search %s: %d %v %s", word, status, err, raw)
		}
		n += page.Total
	}
	return n
}

// republish gives the News a job, whatever its state: the publisher alone
// then decides what inscribed gets.
func (e *newsEnv) republish(id string) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO news_publications (id, news_id, op, reason, created_at, next_attempt_at)
		VALUES ($1, $2, 'archive', 'reapplied', $3, $3)`, uuid.New(), id, newsNow); err != nil {
		e.t.Fatal(err)
	}
}

// revise writes a draft over the News's live version.
func (e *newsEnv) revise(as, id, body string) {
	e.t.Helper()
	etag := e.send(as, fiber.MethodGet, "/v1/news/"+id, "").etag
	if r := e.patch(as, id, etag, body); r.status != 200 {
		e.t.Fatalf("%s revises %s: %d %s", as, id, r.status, r.body)
	}
}

// Readers without a token get what is published and nothing else: not a
// version in any state before that, of a new News or over a live one, even
// when its News has a publisher's job; not a News taken off or past its
// end. What they get names no person and nothing of the workflow.
func TestInscribedShowsOnlyWhatIsPublished(t *testing.T) {
	srv := testinscribed.Start(t)
	reader := inscribedReader{t, srv}
	publisher := publisherToken(t, srv)
	e := newNewsEnvWith(t, news.ModeOn, &news.HTTPInscribed{BaseURL: srv.CMS, Tokens: inscribedTokens{publisher}, HTTP: http.DefaultClient})
	wantStatus(t, "open the setting", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")

	// The dropped versions wait eight days; the others are written after,
	// and one of them is approved for two hours later.
	const later = 8 * 24 * time.Hour
	due := newsNow.Add(later + 2*time.Hour)
	submit := func(as, id string) { e.mustAction(as, id, "submit", `{"note":"`+hidden+` gönderim notu"}`) }
	decide := func(id, action string) {
		submit("leader", id)
		e.mustAction("yk", id, action, `{"versionId":"`+e.pending(id)+`","note":"`+hidden+` karar notu"}`)
	}
	type hiddenNews struct {
		state, id, title string
		// live is the title readers have meanwhile ("": none).
		live string
	}
	var all []hiddenNews
	for _, c := range []struct {
		state, author string
		reach         func(id string)
	}{
		{news.StateDropped, "leader", func(id string) { submit("leader", id) }},
		{news.StateDraft, "leader", func(string) {}},
		{news.StateLeaderReview, "member", func(id string) { submit("member", id) }},
		{news.StateInReview, "leader", func(id string) { submit("leader", id) }},
		{news.StateApproved, "leader", func(id string) {
			submit("leader", id)
			if r := e.approve("yk", id, `,"publishAt":"`+at(due)+`"`); r.status != 200 {
				t.Fatalf("approve for later: %d %s", r.status, r.body)
			}
		}},
		{news.StateReturned, "leader", func(id string) { decide(id, "return") }},
		{news.StateRejected, "leader", func(id string) { decide(id, "reject") }},
	} {
		title := "Gizlisurum " + strings.ReplaceAll(c.state, "_", " ")
		text := func(title string) string {
			return `"title":"` + title + `","summary":"` + hidden + ` özet","body":"<p>` + hidden + ` gövde</p>"`
		}
		fresh, _ := e.mustCreate(c.author, newsAirlab, `{"kind":"haber",`+text(title)+`}`)
		c.reach(fresh)

		// Over a live version.
		live := "Yayında " + c.state
		over, _ := e.mustCreate(c.author, newsAirlab, `{"kind":"haber","title":"`+live+`","summary":"s","body":"<p>b</p>"}`)
		e.mustAction(c.author, over, "submit", "")
		if c.author == "member" {
			e.mustAction("leader", over, "review/forward", `{"versionId":"`+e.pending(over)+`"}`)
		}
		if r := e.approve("yk", over, ""); r.status != 200 {
			t.Fatalf("approve: %d %s", r.status, r.body)
		}
		e.revise(c.author, over, `{`+text(title+" yeni")+`,"changeNote":"`+hidden+` değişiklik"}`)
		c.reach(over)

		if c.state == news.StateDropped {
			e.pass(later)
		}
		for _, id := range []string{fresh, over} {
			var n int
			if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_versions WHERE news_id = $1 AND state = $2`,
				id, c.state).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s: %d versions in that state, %v", c.state, n, err)
			}
		}
		all = append(all, hiddenNews{c.state, fresh, title, ""}, hiddenNews{c.state, over, title + " yeni", live})
	}
	if len(all) != 14 {
		t.Fatalf("%d News", len(all))
	}
	check := func(when string) {
		t.Helper()
		list, raw := reader.list()
		if strings.Contains(strings.ToLower(raw), hidden) {
			t.Errorf("%s: the list has a hidden version's text", when)
		}
		if n := reader.found(hidden); n != 0 {
			t.Errorf("%s: the searches find %d hidden records", when, n)
		}
		published := 0
		for _, h := range all {
			slug := news.Slugify(h.title)
			if core, _ := e.doc(h.id)["slug"].(string); core != "" {
				slug = core
			}
			rec, answer, ok := reader.record(slug)
			if strings.Contains(strings.ToLower(answer), hidden) && ok {
				t.Errorf("%s: %s: its record has the hidden version's text", when, h.state)
			}
			if h.live == "" {
				if _, listed := list[h.id]; ok || listed {
					t.Errorf("%s: a new News %s is out: read %t, listed %t", when, h.state, ok, listed)
				}
				continue
			}
			published++
			if !ok || rec.Data["title"] != h.live || rec.Data["coreVersion"] != float64(1) || list[h.id].Data["title"] != h.live {
				t.Errorf("%s: %s over a live version: readers get %v (read %t)", when, h.state, rec.Data["title"], ok)
			}
		}
		if len(list) != published {
			t.Errorf("%s: %d records, want the %d published", when, len(list), published)
		}
	}
	e.publish(later)
	check("after the transitions")
	for _, h := range all {
		e.republish(h.id)
	}
	if r := e.publish(later); r.Retried != 0 || r.Stopped != 0 {
		t.Errorf("republishing: %+v", r)
	}
	check("after a job for each")

	// At its hour the approved one is out: until then it was only hidden.
	e.pass(later + 3*time.Hour)
	e.publish(later + 3*time.Hour)
	for _, h := range all {
		if h.state != news.StateApproved {
			continue
		}
		if rec, _, ok := reader.record(e.slugOf(h.id)); !ok || rec.Data["title"] != h.title {
			t.Errorf("approved for later, at its hour: %v (read %t)", rec.Data["title"], ok)
		}
	}

	t.Run("what is taken off", func(t *testing.T) {
		const expired = later + 24*time.Hour
		off := map[string]func(id string){
			"unpublished": func(id string) { e.mustAction("leader", id, "unpublish", `{"note":"geri"}`) },
			"archived":    func(id string) { e.mustAction("yk", id, "archive", `{"note":"kaldır"}`) },
			"expired":     func(string) { e.pass(expired + time.Hour) },
		}
		for _, name := range []string{"unpublished", "archived", "expired"} {
			word := "kalkan" + name
			id := e.livePublished(newsAirlab, `{"kind":"haber","title":"`+word+`","summary":"s","body":"<p>b</p>","expiresAt":"`+at(newsNow.Add(expired))+`"}`)
			shift := later + 3*time.Hour
			e.publish(shift)
			slug := e.slugOf(id)
			if _, _, ok := reader.record(slug); !ok || reader.found(word) != 2 {
				t.Fatalf("%s: not out before", name)
			}
			off[name](id)
			if name == "expired" {
				shift = expired + time.Hour
			}
			e.publish(shift)
			list, raw := reader.list()
			_, listed := list[id]
			if _, _, ok := reader.record(slug); ok || listed || strings.Contains(raw, word) || reader.found(word) != 0 {
				t.Errorf("%s: still out: read %t, listed %t", name, ok, listed)
			}
			// inscribed keeps it, archived, for its editors.
			if status, body := srv.Do(t, publisher, http.MethodGet, inscribedNews+"/"+slug, ""); status != 200 || !strings.Contains(body, `"isArchived":true`) {
				t.Errorf("%s: the publisher reads %d %s", name, status, body)
			}
		}
		if status, _ := srv.Do(t, "", http.MethodGet, inscribedNews+"?archived=true", ""); status != 403 {
			t.Errorf("the archived records without a token: %d, want 403", status)
		}
	})

	t.Run("what a record says", func(t *testing.T) {
		id, _ := e.mustCreate("member", newsAirlab, `{"kind":"duyuru","title":"Herkese açık","summary":"s","body":"<p>b</p>","tags":["ai"],
			"links":[{"url":"https://example.test/a","label":"Kaynak"}],"seasonId":"`+e.season.String()+`","credits":"Emeği geçenler",
			"expiresAt":"`+at(newsNow.Add(30*24*time.Hour))+`","changeNote":"`+hidden+`"}`)
		submit("member", id)
		e.mustAction("leader", id, "review/forward", `{"versionId":"`+e.pending(id)+`","note":"`+hidden+`"}`)
		if r := e.approve("yk", id, `,"note":"`+hidden+`"`); r.status != 200 {
			t.Fatalf("approve: %d %s", r.status, r.body)
		}
		e.publish(later + 26*time.Hour)
		_, raw, ok := reader.record(e.slugOf(id))
		if !ok {
			t.Fatal("not out")
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatal(err)
		}
		for key := range record {
			if !slices.Contains([]string{"id", "collectionKey", "slug", "data", "version", "createdAt", "updatedAt", "locale",
				"translationGroupId", "translations"}, key) {
				t.Errorf("the record has %s", key)
			}
		}
		data, _ := record["data"].(map[string]any)
		if data["coreId"] != id || data["credits"] != "Emeği geçenler" {
			t.Errorf("another record: %s", raw)
		}
		for key := range data {
			if !newsV3Fields[key] {
				t.Errorf("a field off the definition: %s", key)
			}
		}
		if strings.Contains(raw, hidden) {
			t.Error("the record has a note of the workflow")
		}
		for name, person := range e.people {
			if strings.Contains(raw, person.String()) || strings.Contains(raw, strings.ToLower(name)+"@example.test") {
				t.Errorf("the record names %s", name)
			}
		}
	})
}
