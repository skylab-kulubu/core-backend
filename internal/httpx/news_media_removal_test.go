package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// "Görseli kaldır" (docs/news-workflow.md "Media"): YK takes a
// Media off a live News at once, without approval. The live version is read
// without it (its record is written again), the body's img leaves what
// readers get, the links go and the Media detaches for its 7 days, and it
// never comes back to the News, from its uploader either. A Leader, DK
// and a member do not remove; a Media the News does not link is 404, one
// removed already 409. A narrowing afterwards still passes the database's
// check, and an archived News's Media is removed too.
func TestNewsMediaRemovalHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	ctx := context.Background()
	cover, photo, shown, extra := e.image("leader"), e.image("leader"), e.image("leader"), e.image("leader")
	page := shown.Sizes["page"].URL
	body := `<p>Metin</p><img src="` + page + `" alt="Sahne">`
	id, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"Hack","summary":"Özet","body":`+jsonString(body)+`,
		"cover":{"mediaId":"`+cover.ID+`","alt":"Takım"},"gallery":[{"mediaId":"`+photo.ID+`","alt":"Salon"},{"mediaId":"`+extra.ID+`","alt":"Fuaye"}],
		"bodyImages":["`+shown.ID+`"],"seo":{"ogImageMediaId":"`+cover.ID+`"}}`)
	e.mustAction("leader", id, "submit", "")
	if r := e.approve("yk", id, ""); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	remove := func(as, mediaID, payload string) newsResponse {
		t.Helper()
		return e.send(as, fiber.MethodPost, "/v1/news/"+id+"/media/"+mediaID+"/remove", payload)
	}

	for _, who := range []string{"leader", "member", "dkOnly"} {
		got := remove(who, photo.ID, "")
		switch who {
		case "member":
			// The member reads nothing of a Leader's News.
			wantStatus(t, who, got.rawResponse, 404, "")
		default:
			wantStatus(t, who, got.rawResponse, 403, news.CodeMediaRemoveNotAllowed)
		}
	}
	if can := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id, ""))["can"].(map[string]any); can["removeMedia"] != false {
		t.Errorf("the Leader's can: %v", can)
	}
	if can := e.doc(id)["can"].(map[string]any); can["removeMedia"] != true {
		t.Errorf("YK's can: %v", can)
	}
	// Who removes reads every Media the versions link, with its roles; no
	// one else does.
	linked := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		list, _ := e.doc(id)["media"].([]any)
		for _, m := range list {
			ref := m.(map[string]any)
			out[ref["mediaId"].(string)] = fmt.Sprint(ref["roles"])
		}
		return out
	}
	if got := linked(); got[cover.ID] != "[cover og]" || got[photo.ID] != "[gallery]" || got[shown.ID] != "[body]" || len(got) != 4 {
		t.Errorf("YK's media %v", got)
	}
	if _, ok := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id, ""))["media"]; ok {
		t.Error("the Leader reads the media list")
	}
	wantStatus(t, "a Media the News does not link", remove("yk", uuid.NewString(), "").rawResponse, 404, news.CodeMediaNotFound)
	wantStatus(t, "no Media id", remove("yk", "x", "").rawResponse, 400, "invalid_id")
	wantStatus(t, "a long note", remove("yk", photo.ID, `{"note":"`+strings.Repeat("a", 2001)+`"}`).rawResponse, 422, news.CodeFieldInvalid)

	// YK removes the gallery photo: gone from the live version at once.
	got := remove("yk", photo.ID, `{"note":"kişinin isteği"}`)
	wantStatus(t, "YK removes the photo", got.rawResponse, 200, "")
	live := newsDoc(t, got)["live"].(map[string]any)
	if g, _ := live["gallery"].([]any); len(g) != 1 || g[0].(map[string]any)["mediaId"] != extra.ID {
		t.Errorf("the live gallery: %v", live["gallery"])
	}
	if _, ok := linked()[photo.ID]; ok {
		t.Error("the removed photo is still in the media list")
	}
	if c, _ := live["cover"].(map[string]any); c["mediaId"] != cover.ID {
		t.Errorf("the cover went too: %v", live["cover"])
	}
	if jobs := e.outbox.of(id); fmt.Sprint(jobs) != "[upsert:published upsert:media_removed]" {
		t.Errorf("jobs %v", jobs)
	}
	if kinds := e.kinds(id); !slices.Contains(kinds, news.EventMediaRemoved) {
		t.Errorf("rows %v", kinds)
	}
	var removedBy, reason string
	if err := e.pool.QueryRow(ctx, `SELECT removed_by::text, reason FROM news_media_removals WHERE news_id = $1 AND media_id = $2`,
		id, photo.ID).Scan(&removedBy, &reason); err != nil || removedBy != e.people["yk"].String() || reason != "kişinin isteği" {
		t.Errorf("the removal: %s %q %v", removedBy, reason, err)
	}
	var links int
	var status string
	var inDays float64
	if err := e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM news_version_media WHERE media_id = $1), status,
		EXTRACT(EPOCH FROM expires_at - now()) / 86400 FROM media WHERE id = $1`, photo.ID).Scan(&links, &status, &inDays); err != nil {
		t.Fatal(err)
	}
	if links != 0 || status != "detached" || inDays < 6.9 || inDays > 7.01 {
		t.Errorf("the removed photo: %d links, %s, purged in %.2f days", links, status, inDays)
	}
	wantStatus(t, "removed again", remove("yk", photo.ID, "").rawResponse, 409, news.CodeMediaRemoved)

	// The body image: readers' body leaves its img out; the record keeps
	// the cover.
	wantStatus(t, "ADMIN removes the body image", remove("admin", shown.ID, "").rawResponse, 200, "")
	preview := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news/"+id+"/preview?version=live", ""))
	if b := preview["body"].(string); strings.Contains(b, "<img") || !strings.Contains(b, "Metin") {
		t.Errorf("readers' body: %s", b)
	}
	if c, _ := preview["cover"].(map[string]any); c["mediaId"] != cover.ID {
		t.Errorf("readers' cover: %v", preview["cover"])
	}
	// The answers show the live body without it too; the version keeps its
	// frozen text.
	if b := e.doc(id)["live"].(map[string]any)["body"].(string); strings.Contains(b, "<img") {
		t.Errorf("the answer's live body: %s", b)
	}
	var frozen string
	if err := e.pool.QueryRow(ctx, `SELECT v.body FROM news n JOIN news_versions v ON v.id = n.live_version_id WHERE n.id = $1`, id).
		Scan(&frozen); err != nil || !strings.Contains(frozen, page) {
		t.Errorf("the frozen body: %s %v", frozen, err)
	}

	// The uploader cannot bring the photo back.
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "the uploader names the removed photo",
		e.patch("leader", id, etag, `{"gallery":[{"mediaId":"`+photo.ID+`","alt":"Salon"}]}`).rawResponse, 422, news.CodeMediaInvalid)
	// A draft from the live version that only drops the other photo: its
	// body keeps the removed image's img as the live version's (answers
	// leave it out), so the submission only narrows and goes live at once.
	patched := e.patch("leader", id, etag, `{"gallery":[],"changeNote":"Fuaye fotoğrafı çıkarıldı"}`)
	draft := draftOf(t, patched)
	if strings.Contains(draft["body"].(string), page) {
		t.Errorf("the answer's draft body: %s", draft["body"])
	}
	if w, _ := newsDoc(t, patched)["warnings"].([]any); len(w) != 0 {
		t.Errorf("the draft's warnings: %v", w)
	}
	var draftBody string
	if err := e.pool.QueryRow(ctx, `SELECT v.body FROM news n JOIN news_versions v ON v.id = n.draft_version_id WHERE n.id = $1`, id).
		Scan(&draftBody); err != nil || draftBody != frozen {
		t.Errorf("the draft's body %q, the live one's %q: %v", draftBody, frozen, err)
	}
	submitted := e.mustAction("leader", id, "submit", "")
	if l, _ := submitted["live"].(map[string]any); submitted["pending"] != nil || l["approval"] != news.ApprovalRestricted {
		t.Errorf("the narrowing waits: pending %v, live %v", submitted["pending"], submitted["live"])
	}

	// A narrowing afterwards passes the database's check.
	wantStatus(t, "the Leader narrows", e.action("leader", id, "restrict", `{"surfaces":["ana-site"]}`).rawResponse, 200, "")
	// An archived News's Media is removed too.
	e.mustAction("yk", id, "archive", "")
	wantStatus(t, "YK removes the archived News's cover", remove("yk", cover.ID, "").rawResponse, 200, "")
	if c := e.doc(id)["live"].(map[string]any)["cover"]; c != nil {
		t.Errorf("the archived News's cover: %v", c)
	}
}

// GET /v1/news/featured: the News the five-at-once limit counts, for
// those who read every News; GET /v1/news/surfaces: the register for any
// signed-in caller.
func TestNewsFeaturedAndSurfacesHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	list := func(as string) map[string]any {
		t.Helper()
		r := e.send(as, fiber.MethodGet, "/v1/news/featured", "")
		if r.status != 200 {
			t.Fatalf("%s reads the featured: %d %s", as, r.status, r.body)
		}
		return newsDoc(t, r)
	}
	if got := list("yk"); got["limit"] != float64(news.MaxFeaturedAtOnce) || len(got["items"].([]any)) != 0 {
		t.Fatalf("none featured: %v", got)
	}
	first, _ := e.mustCreate("yk", "", fullHaber)
	e.mustAction("yk", first, "submit", "")
	wantStatus(t, "featured live", e.approve("yk", first, `,"featuredUntil":"`+at(newsNow.Add(5*24*time.Hour))+`"`).rawResponse, 200, "")
	second, _ := e.mustCreate("yk", "", fullHaber)
	e.mustAction("yk", second, "submit", "")
	wantStatus(t, "featured later", e.approve("yk", second, `,"publishAt":"`+at(newsNow.Add(2*time.Hour))+`","featuredUntil":"`+
		at(newsNow.Add(3*24*time.Hour))+`"`).rawResponse, 200, "")
	plain, _ := e.mustCreate("yk", "", fullHaber)
	e.mustAction("yk", plain, "submit", "")
	wantStatus(t, "not featured", e.approve("yk", plain, "").rawResponse, 200, "")

	items := list("dkOnly")["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("featured %v", items)
	}
	soon, later := items[0].(map[string]any), items[1].(map[string]any)
	if soon["id"] != second || soon["publication"] != news.PublicationScheduled || later["id"] != first ||
		later["publication"] != news.PublicationLive || later["kind"] != "haber" || later["title"] == "" {
		t.Errorf("featured %v", items)
	}
	// Ending the featuring takes it out of the count.
	wantStatus(t, "end the featuring", e.action("yk", first, "restrict", `{"endFeatured":true}`).rawResponse, 200, "")
	if items := list("admin")["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != second {
		t.Errorf("after the end: %v", items)
	}
	for _, who := range []string{"leader", "member", "service"} {
		wantStatus(t, who+" reads the featured", e.send(who, fiber.MethodGet, "/v1/news/featured", "").rawResponse, 403,
			news.CodeViewNotAllowed)
	}
	wantStatus(t, "no token", e.send("", fiber.MethodGet, "/v1/news/featured", "").rawResponse, 401, "")

	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"member", "outsider"} {
		r := e.send(who, fiber.MethodGet, "/v1/news/surfaces", "")
		if r.status != 200 {
			t.Fatalf("%s reads the surfaces: %d %s", who, r.status, r.body)
		}
		got := newsDoc(t, r)["items"].([]any)
		if len(got) != len(surfaces) {
			t.Fatalf("surfaces %v", got)
		}
		for i, x := range surfaces {
			item := got[i].(map[string]any)
			if item["key"] != x.Key || item["name"] != x.Name {
				t.Errorf("surface %d: %v, want %s %s", i, item, x.Key, x.Name)
			}
		}
	}
	wantStatus(t, "no token", e.send("", fiber.MethodGet, "/v1/news/surfaces", "").rawResponse, 401, "")
}

// GET /v1/news/featured?surface=: a surface's featured News, read signed
// in or out, the same to anyone. Only what is on the surface already: not
// a featuring approved for later, not one ended, not a News on other
// surfaces, not one the publisher has not written yet. A key the register
// does not have is 400; any cache may keep the answer.
func TestNewsPublicFeaturedHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	ctx := context.Background()
	featured := func(id, surfaces, extra string) {
		t.Helper()
		e.mustAction("yk", id, "submit", "")
		wantStatus(t, "approve "+id, e.approve("yk", id, `,"surfaces":`+surfaces+`,"featuredUntil":"`+
			at(newsNow.Add(5*24*time.Hour))+`"`+extra).rawResponse, 200, "")
	}
	live, _ := e.mustCreate("yk", "", fullHaber)
	featured(live, `["ana-site","uygulama"]`, "")
	later, _ := e.mustCreate("yk", "", fullHaber)
	featured(later, `["uygulama"]`, `,"publishAt":"`+at(newsNow.Add(2*time.Hour))+`"`)
	elsewhere, _ := e.mustCreate("yk", "", fullHaber)
	featured(elsewhere, `["ana-site"]`, "")
	unwritten, _ := e.mustCreate("yk", "", fullHaber)
	featured(unwritten, `["uygulama"]`, "")
	// The publisher wrote the records of three: their pages' slugs.
	for slug, id := range map[string]string{"canli": live, "baska-yer": elsewhere, "sonra": later} {
		if _, err := e.pool.Exec(ctx, `UPDATE news SET published_slug = $2, inscribed_state = 'live' WHERE id = $1`, id, slug); err != nil {
			t.Fatal(err)
		}
	}

	read := func(token, query string) (int, map[string]any, http.Header) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodGet, "/v1/news/featured"+query, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := e.app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var doc map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&doc)
		return resp.StatusCode, doc, resp.Header
	}
	for _, who := range []string{"", "member", "yk"} {
		status, doc, header := read(e.token(who), "?surface=uygulama")
		if status != 200 {
			t.Fatalf("%q reads the app's featured: %d %v", who, status, doc)
		}
		items := doc["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("%q: the app's featured %v", who, items)
		}
		item := items[0].(map[string]any)
		if item["id"] != live || item["slug"] != "canli" || item["publication"] != news.PublicationLive ||
			item["kind"] != "haber" || item["title"] != "Yapay zekâ atölyesi" || item["featuredUntil"] != at(newsNow.Add(5*24*time.Hour)) ||
			doc["limit"] != float64(news.MaxFeaturedAtOnce) {
			t.Errorf("%q: the app's featured %v", who, doc)
		}
		if got := header.Get(fiber.HeaderCacheControl); got != "public, max-age=300" {
			t.Errorf("%q: Cache-Control %q", who, got)
		}
		if header.Get(fiber.HeaderETag) == "" {
			t.Errorf("%q: no ETag", who)
		}
	}
	if _, doc, _ := read("", "?surface=ana-site"); len(doc["items"].([]any)) != 2 {
		t.Errorf("the main site's featured: %v", doc)
	}
	if _, doc, _ := read("", "?surface=artlab"); len(doc["items"].([]any)) != 0 {
		t.Errorf("ARTLAB's featured: %v", doc)
	}
	status, doc, _ := read("", "?surface=yok")
	if status != 400 || doc["code"] != "invalid_query" || doc["param"] != "surface" {
		t.Errorf("an unknown surface: %d %v", status, doc)
	}
	// YK's list on the same path still counts the scheduled one, kept by
	// no cache.
	if _, doc, header := read(e.token("yk"), ""); len(doc["items"].([]any)) != 4 || header.Get(fiber.HeaderCacheControl) != "no-store" {
		t.Errorf("YK's list: %v %v", doc, header)
	}
	// Ending the featuring takes it off the surface's list.
	wantStatus(t, "end the featuring", e.action("yk", live, "restrict", `{"endFeatured":true}`).rawResponse, 200, "")
	if _, doc, _ := read("", "?surface=uygulama"); len(doc["items"].([]any)) != 0 {
		t.Errorf("after the end: %v", doc)
	}
}

// A News leaves the surface's featured list with the surface: taken off the
// readers (unpublished), archived, past its end (before the scheduler's
// pass and after it), and while its record in inscribed is archived, until
// the publisher restores it.
func TestNewsPublicFeaturedLeavesWithTheRecordHTTP(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	shown := func() []string {
		t.Helper()
		r := e.send("", fiber.MethodGet, "/v1/news/featured?surface=uygulama", "")
		if r.status != 200 {
			t.Fatalf("featured: %d %s", r.status, r.body)
		}
		ids := []string{}
		for _, item := range newsDoc(t, r)["items"].([]any) {
			ids = append(ids, item.(map[string]any)["id"].(string))
		}
		return ids
	}
	record := func(id, state string) {
		t.Helper()
		if _, err := e.pool.Exec(context.Background(), `UPDATE news SET published_slug = 'haber-' || id, inscribed_state = $2 WHERE id = $1`,
			id, state); err != nil {
			t.Fatal(err)
		}
	}
	featured := func(body string) string {
		t.Helper()
		id, _ := e.mustCreate("yk", "", body)
		e.mustAction("yk", id, "submit", "")
		wantStatus(t, "approve", e.approve("yk", id, `,"featuredUntil":"`+at(newsNow.Add(5*24*time.Hour))+`"`).rawResponse, 200, "")
		record(id, news.InscribedLive)
		if got := shown(); !slices.Equal(got, []string{id}) {
			t.Fatalf("featured %v, want %s", got, id)
		}
		return id
	}
	gone := func(name string) {
		t.Helper()
		if got := shown(); len(got) != 0 {
			t.Errorf("%s: featured %v", name, got)
		}
	}

	archived := featured(fullHaber)
	record(archived, news.InscribedArchived)
	gone("the record archived in inscribed")
	record(archived, news.InscribedLive)
	e.mustAction("yk", archived, "archive", "")
	gone("archived")
	e.mustAction("yk", featured(fullHaber), "unpublish", "")
	gone("unpublished")
	ends := newsNow.Add(24 * time.Hour)
	featured(strings.TrimSuffix(fullHaber, "}") + `,"expiresAt":"` + at(ends) + `"}`)
	e.clock.Lock()
	e.shift = 25 * time.Hour
	e.clock.Unlock()
	gone("past its end, before the scheduler")
	e.pass(25 * time.Hour)
	gone("expired")
}
