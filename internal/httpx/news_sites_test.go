package httpx_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	newsWeblab    = "/UYELER/ARGE/WEBLAB"
	newsArtlab    = "/UYELER/ORGANIZASYON/ARTLAB"
	newsYildizjam = "/UYELER/ORGANIZASYON/YILDIZJAM"
)

// withSites adds the event Teams whose sites others ask for: ARTLAB with its
// Leader (artLeader), a Sub-team with its own (artSub) and a member
// (artMember), YILDIZJAM without any Leader; SKYDAYS is no Team (closed).
// both leads WEBLAB and ARTLAB.
func (e *newsEnv) withSites() {
	e.t.Helper()
	for _, path := range []string{"/UYELER/ORGANIZASYON", newsArtlab, newsArtlab + "/LIDERLER", newsArtlab + "/TASARIM",
		newsArtlab + "/TASARIM/LIDERLER", newsYildizjam} {
		g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
		e.ids[path] = g.ID
		e.dir.PutGroup(g)
	}
	users := user.NewPostgresStore(e.pool)
	for name, paths := range map[string][]string{
		"artLeader": {newsArtlab + "/LIDERLER"}, "artSub": {newsArtlab + "/TASARIM/LIDERLER"}, "artMember": {newsArtlab},
		"both": {newsWeblab + "/LIDERLER", newsArtlab + "/LIDERLER"},
	} {
		id := uuid.New()
		e.people[name] = id
		e.dir.PutUser(identity.Person{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name, LastName: "K", Username: "u-" + name})
		if _, _, err := users.Upsert(context.Background(), user.User{ID: id, Email: strings.ToLower(name) + "@example.test", FirstName: name,
			LastName: "K", Username: "u-" + name}); err != nil {
			e.t.Fatal(err)
		}
		for _, path := range paths {
			if err := e.dir.AddMember(context.Background(), e.ids[path], id); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	e.delegation.ForgetAll()
}

// asks submits a News of WEBLAB for surfaces as who, and returns it with the
// version waiting for YK.
func (e *newsEnv) asks(who, surfaces string) (id, version string) {
	e.t.Helper()
	id, _ = e.mustCreate(who, newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":`+surfaces+`}`)
	e.mustAction(who, id, "submit", "")
	return id, e.pending(id)
}

func (e *newsEnv) answer(as, id, surface, verb, version string) newsResponse {
	e.t.Helper()
	return e.action(as, id, "surface-requests/"+surface+"/"+verb, `{"versionId":"`+version+`","note":"gerekçe"}`)
}

func (e *newsEnv) requests(as string) []string {
	e.t.Helper()
	r := e.send(as, fiber.MethodGet, "/v1/news/surface-requests", "")
	if r.status != 200 {
		e.t.Fatalf("%s lists the requests: %d %s", as, r.status, r.body)
	}
	out := []string{}
	for _, item := range newsDoc(e.t, r)["items"].([]any) {
		m := item.(map[string]any)
		out = append(out, m["newsId"].(string)+"/"+m["site"].(map[string]any)["key"].(string)+"/"+m["state"].(string)+"/"+fmt.Sprint(m["canAnswer"]))
	}
	return out
}

func (e *newsEnv) liveSurfaces(id string) string {
	e.t.Helper()
	live, ok := e.doc(id)["live"].(map[string]any)
	if !ok {
		e.t.Fatalf("%s is not live", id)
	}
	return fmt.Sprint(live["approvedSurfaces"])
}

// Another Team's site: its Leaders are asked when the version waits for YK,
// and it reaches their site only once they said yes. YK's approval leaves the
// others out, and says so.
func TestNewsAsksAnotherTeamsSite(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	e.withSites()
	wantStatus(t, "a closed Team's site", e.create("webLeader", newsWeblab, `{"kind":"haber","title":"x","surfaces":["skydays"]}`).rawResponse,
		422, news.CodeSurfaceNotAllowed)
	id, _ := e.mustCreate("webLeader", newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site","artlab","yildizjam"]}`)
	if got := e.requests("artLeader"); len(got) != 0 {
		t.Fatalf("a draft asks already: %v", got)
	}
	e.mustAction("webLeader", id, "submit", "")
	v := e.pending(id)

	// Who sees and answers: the list agrees with the decision.
	for _, c := range []struct {
		as     string
		listed []string
		status int
		code   string
	}{
		{"artLeader", []string{id + "/artlab/waiting/true"}, 200, ""},
		{"artSub", []string{}, 403, news.CodeSiteNotAllowed},
		{"artMember", []string{}, 403, news.CodeSiteNotAllowed},
		{"webLeader", []string{}, 403, news.CodeSiteNotAllowed},
		{"dkOnly", []string{id + "/artlab/waiting/false", id + "/yildizjam/waiting/false"}, 403, news.CodeSiteNotAllowed},
	} {
		if got := e.requests(c.as); !slices.Equal(got, c.listed) {
			t.Errorf("%s lists %v, want %v", c.as, got, c.listed)
		}
		if c.status != 200 {
			wantStatus(t, c.as+" accepts", e.answer(c.as, id, "artlab", "accept", v).rawResponse, c.status, c.code)
		}
	}
	wantStatus(t, "no token", e.send("", fiber.MethodGet, "/v1/news/surface-requests", "").rawResponse, 401, "")
	wantStatus(t, "a service account", e.send("service", fiber.MethodGet, "/v1/news/surface-requests", "").rawResponse, 403, "")
	// The site's Leader sees the version asked, never the News.
	wantStatus(t, "the preview", e.send("artLeader", fiber.MethodGet, "/v1/news/"+id+"/surface-requests/artlab/preview", "").rawResponse, 200, "")
	wantStatus(t, "another site's preview", e.send("artLeader", fiber.MethodGet, "/v1/news/"+id+"/surface-requests/yildizjam/preview", "").rawResponse,
		403, news.CodeSiteNotAllowed)
	for _, path := range []string{"", "/preview", "/events", "/versions"} {
		wantStatus(t, "the News itself "+path, e.send("artLeader", fiber.MethodGet, "/v1/news/"+id+path, "").rawResponse, 404, "")
	}
	wantStatus(t, "everyone's surface is no site", e.answer("artLeader", id, "ana-site", "accept", v).rawResponse, 404, "")
	wantStatus(t, "another version", e.answer("artLeader", id, "artlab", "accept", uuid.NewString()).rawResponse, 409, news.CodeVersionChanged)
	wantStatus(t, "no reason", e.action("artLeader", id, "surface-requests/artlab/decline", `{"versionId":"`+v+`"}`).rawResponse,
		422, news.CodeNoteRequired)

	// Declined, then accepted: the answer may change while YK has not decided.
	wantStatus(t, "declines", e.answer("artLeader", id, "artlab", "decline", v).rawResponse, 200, "")
	r := e.answer("artLeader", id, "artlab", "accept", v)
	wantStatus(t, "accepts", r.rawResponse, 200, "")
	if doc := newsDoc(t, r); doc["state"] != news.RequestAccepted || doc["decidedBy"] != e.people["artLeader"].String() ||
		strings.Contains(string(r.body), e.people["webLeader"].String()) {
		t.Errorf("the answer %s", r.body)
	}
	wantStatus(t, "accepts again", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
	// YK's queue shows the answers.
	queue := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news?view=queue", ""))["items"].([]any)
	if n := len(queue[0].(map[string]any)["pending"].(map[string]any)["surfaceRequests"].([]any)); n != 2 {
		t.Errorf("YK's queue shows %d requests", n)
	}

	r = e.approve("yk", id, "")
	wantStatus(t, "approves", r.rawResponse, 200, "")
	if w := fmt.Sprint(newsDoc(t, r)["warnings"]); !strings.Contains(w, news.WarnSurfacesDropped) || !strings.Contains(w, "yildizjam") {
		t.Errorf("warnings %s", w)
	}
	if got := e.liveSurfaces(id); got != "[ana-site artlab]" {
		t.Errorf("live on %s", got)
	}
	e.publish(0)
	if got := fmt.Sprint(fake.record(e.slugOf(id)).data["surfaces"]); got != "[ana-site artlab]" {
		t.Errorf("inscribed's surfaces %s", got)
	}
	want := []string{news.EventCreated, news.EventSubmitted, news.EventSurfaceRequested, news.EventSurfaceDeclined, news.EventSurfaceAccepted,
		news.EventApproved, news.EventPublished, news.EventSurfaceDropped, news.EventSynced}
	if got := e.kinds(id); !slices.Equal(got, want) {
		t.Errorf("audit rows %v\nwant %v", got, want)
	}
	for _, row := range newsEventsOf(t, e.pool, id) {
		if row.kind == news.EventSurfaceAccepted && (row.basis != news.BasisLeader || row.via != e.ids[newsArtlab] || row.owner != e.ids[newsWeblab]) {
			t.Errorf("the acceptance's row %+v", row)
		}
	}
	wantStatus(t, "after YK", e.answer("artLeader", id, "artlab", "decline", v).rawResponse, 409, news.CodeNotPending)
	if got := e.requests("artLeader"); len(got) != 0 {
		t.Errorf("decided, still listed: %v", got)
	}
}

// A new version asks again: the answer was given to the version read. The one
// live stays on the site until YK approves another.
func TestNewsNewVersionAsksTheSiteAgain(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab"]`)
	wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	etag := e.send("webLeader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "edits", e.patch("webLeader", id, etag, `{"title":"Başka başlık","changeNote":"başlık"}`).rawResponse, 200, "")
	e.mustAction("webLeader", id, "submit", "")
	if got := e.requests("artLeader"); !slices.Equal(got, []string{id + "/artlab/waiting/true"}) {
		t.Fatalf("the new version asks: %v", got)
	}
	if got := e.liveSurfaces(id); got != "[ana-site artlab]" {
		t.Errorf("the live version left the site meanwhile: %s", got)
	}
	wantStatus(t, "approves without the site", e.approve("yk", id, "").rawResponse, 200, "")
	if got := e.liveSurfaces(id); got != "[ana-site]" {
		t.Errorf("live on %s", got)
	}
	// Only the site was asked for, and it did not answer: nothing to approve.
	only, _ := e.asks("webLeader", `["artlab"]`)
	wantStatus(t, "nothing accepted", e.approve("yk", only, "").rawResponse, 409, news.CodeSurfaceNotAccepted)
	if got := e.doc(only)["pendingState"]; got != news.StateInReview {
		t.Errorf("refused, yet %v", got)
	}
}

// Who needs no answer: YK's own submission, the Team's own sites and one who
// leads both Teams (written down as self approved). A Team without Leaders is
// answered for by YK; one closed after it said yes shows nothing.
func TestNewsSiteWithoutItsLeader(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	yk, _ := e.asks("yk", `["artlab","skydays"]`)
	if got := e.requests("yk"); len(got) != 0 {
		t.Errorf("YK's own asks %v", got)
	}
	wantStatus(t, "YK's own", e.approve("yk", yk, "").rawResponse, 200, "")
	if got := e.liveSurfaces(yk); got != "[artlab skydays]" {
		t.Errorf("YK's own is live on %s", got)
	}

	self, _ := e.asks("both", `["artlab"]`)
	if got := e.requests("artLeader"); !slices.Equal(got, []string{self + "/artlab/accepted/true"}) {
		t.Errorf("one who leads both: %v", got)
	}
	var marked bool
	if err := e.pool.QueryRow(context.Background(), `SELECT self_approved FROM news_events WHERE news_id = $1 AND kind = 'surface_accepted'`,
		self).Scan(&marked); err != nil || !marked {
		t.Errorf("selfApproved %v %v", marked, err)
	}
	for _, n := range newsNoticesOf(t, e, self) {
		if strings.Contains(n, "leaders") {
			t.Errorf("a Leader is asked what they answered: %s", n)
		}
	}

	leaderless, v := e.asks("webLeader", `["yildizjam","artlab"]`)
	wantStatus(t, "YK in the Leader's place", e.answer("yk", leaderless, "yildizjam", "accept", v).rawResponse, 200, "")
	wantStatus(t, "accepts", e.answer("artLeader", leaderless, "artlab", "accept", v).rawResponse, 200, "")
	for _, row := range newsEventsOf(t, e.pool, leaderless) {
		if row.kind == news.EventSurfaceAccepted && row.actor == e.people["yk"].String() && (row.basis != news.BasisManager || row.via != "") {
			t.Errorf("YK's row %+v", row)
		}
	}
	if err := e.dir.DeleteGroup(context.Background(), e.ids[newsYildizjam]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()
	e.down.Store(true)
	wantStatus(t, "Keycloak down", e.approve2("yk", leaderless, v).rawResponse, 503, "directory_unavailable")
	e.down.Store(false)
	wantStatus(t, "the Team closed", e.approve("yk", leaderless, "").rawResponse, 200, "")
	if got := e.liveSurfaces(leaderless); got != "[artlab]" {
		t.Errorf("live on %s", got)
	}
}

// approve2 approves version without reading the News first.
func (e *newsEnv) approve2(as, id, version string) newsResponse {
	e.t.Helper()
	return e.action(as, id, "approve", `{"versionId":"`+version+`"}`)
}

// A member's version asks once its Leader sends it on.
func TestNewsMembersVersionAsksWhenForwarded(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	wantStatus(t, "open", e.setting("webLeader", newsWeblab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	id, v := e.asks("outsider", `["ana-site","artlab"]`)
	if got := e.requests("artLeader"); len(got) != 0 {
		t.Fatalf("asked before its Leader: %v", got)
	}
	e.mustAction("webLeader", id, "review/forward", `{"versionId":"`+v+`"}`)
	if got := e.requests("artLeader"); !slices.Equal(got, []string{id + "/artlab/waiting/true"}) {
		t.Fatalf("forwarded: %v", got)
	}
	if got := newsNoticesOf(t, e, id); !slices.Contains(got, "review_requested/leaders/"+e.ids[newsArtlab]+"/site") {
		t.Errorf("notices %v", got)
	}
	// Waiting two days, the site's Leaders are reminded with YK.
	e.pass(49 * time.Hour)
	if got := newsNoticesOf(t, e, id); !slices.Contains(got, "reminder/leaders/"+e.ids[newsArtlab]+"/site") {
		t.Errorf("reminded: %v", got)
	}
	wantStatus(t, "declines", e.answer("artLeader", id, "artlab", "decline", v).rawResponse, 200, "")
	if got := newsNoticesOf(t, e, id); !slices.Contains(got, "decided/person/"+e.people["outsider"].String()+"/surface_declined") {
		t.Errorf("the author is told: %v", got)
	}
}

// The site's Leader takes a News off their site alone: the live version is
// narrowed, the other sites and the owner Team's approval waiting for its
// time stay, and that one comes out without the site.
func TestNewsSiteLeaderTakesItOff(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab"]`)
	wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	etag := e.send("webLeader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "edits", e.patch("webLeader", id, etag, `{"title":"İkinci","changeNote":"başlık","publishAt":null}`).rawResponse, 200, "")
	e.mustAction("webLeader", id, "submit", "")
	wantStatus(t, "accepts the second", e.answer("artLeader", id, "artlab", "accept", e.pending(id)).rawResponse, 200, "")
	later := newsNow.Add(24 * time.Hour)
	wantStatus(t, "approves for later", e.approve("yk", id, `,"publishAt":"`+at(later)+`"`).rawResponse, 200, "")

	page := newsDoc(t, e.send("artLeader", fiber.MethodGet, "/v1/news/sites/artlab", ""))
	item := page["items"].([]any)[0].(map[string]any)
	if item["newsId"] != id || item["live"] != true || item["scheduledAt"] != at(later) || page["canManage"] != true {
		t.Errorf("the site's News %v", page)
	}
	remove := func(as, surface string) newsResponse {
		return e.action(as, id, "surfaces/"+surface+"/remove", `{"note":"yer yok"}`)
	}
	for _, as := range []string{"webLeader", "artSub", "dkOnly"} {
		wantStatus(t, as+" takes it off", remove(as, "artlab").rawResponse, 403, news.CodeSiteNotAllowed)
	}
	wantStatus(t, "off everyone's surface", remove("artLeader", "ana-site").rawResponse, 404, "")
	wantStatus(t, "off the site", remove("artLeader", "artlab").rawResponse, 204, "")
	if got := e.liveSurfaces(id); got != "[ana-site]" {
		t.Errorf("live on %s", got)
	}
	doc := e.doc(id)
	if doc["pendingState"] != news.StateApproved {
		t.Fatalf("the owner Team's approval dropped: %v", doc["pendingState"])
	}
	e.publish(0)
	if got := fmt.Sprint(fake.record(e.slugOf(id)).data["surfaces"]); got != "[ana-site]" {
		t.Errorf("inscribed's surfaces %s", got)
	}
	if items := newsDoc(t, e.send("artLeader", fiber.MethodGet, "/v1/news/sites/artlab", ""))["items"].([]any); len(items) != 0 {
		t.Errorf("still on the site: %v", items)
	}
	wantStatus(t, "twice", remove("artLeader", "artlab").rawResponse, 404, "")

	if r := e.pass(25 * time.Hour); r.Published != 1 {
		t.Fatalf("the approval's time: %+v", r)
	}
	doc = e.doc(id)
	if live := doc["live"].(map[string]any); live["title"] != "İkinci" || fmt.Sprint(live["approvedSurfaces"]) != "[ana-site]" {
		t.Errorf("the second, live: %v on %v", live["title"], live["approvedSurfaces"])
	}
	e.publish(25 * time.Hour)
	if got := fake.record(e.slugOf(id)).data; got["title"] != "İkinci" || fmt.Sprint(got["surfaces"]) != "[ana-site]" {
		t.Errorf("inscribed %v on %v", got["title"], got["surfaces"])
	}
	n := 0
	for _, row := range newsEventsOf(t, e.pool, id) {
		if row.kind == news.EventSurfaceRemoved {
			n++
			if row.basis != news.BasisLeader || row.via != e.ids[newsArtlab] || row.actor != e.people["artLeader"].String() {
				t.Errorf("the removal's row %+v", row)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d removal rows, want the live version's and the waiting one's", n)
	}
	if got := newsNoticesOf(t, e, id); !slices.Contains(got, "decided/person/"+e.people["webLeader"].String()+"/surface_removed") {
		t.Errorf("the submitter is told: %v", got)
	}
}

// A News that was only on the site: taken off, a live one is unpublished and
// one waiting for its time comes back as the draft.
func TestNewsTakenOffItsOnlySite(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	for _, scheduled := range []bool{false, true} {
		id, v := e.asks("webLeader", `["artlab"]`)
		wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
		extra, want := "", news.PublicationUnpublished
		if scheduled {
			extra, want = `,"publishAt":"`+at(newsNow.Add(24*time.Hour))+`"`, news.PublicationNone
		}
		wantStatus(t, "approves", e.approve("yk", id, extra).rawResponse, 200, "")
		wantStatus(t, "off the site", e.action("artLeader", id, "surfaces/artlab/remove", "").rawResponse, 204, "")
		doc := e.doc(id)
		if doc["publication"] != want || scheduled && doc["draft"] == nil {
			t.Errorf("scheduled %v: %v, draft %v", scheduled, doc["publication"], doc["draft"] != nil)
		}
	}
}

// The panel's hints: which sites a Team may ask and which the caller answers
// for.
func TestNewsSiteCapabilities(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	for as, want := range map[string][2]string{
		"webLeader": {"artlab,yildizjam", ""}, "artLeader": {"artlab,yildizjam", "artlab"}, "artSub": {"artlab,yildizjam", ""},
		"artMember": {"", ""}, "yk": {"", "artlab,yildizjam,skydays,arge"}, "dkOnly": {"", ""},
	} {
		c := newsDoc(t, e.send(as, fiber.MethodGet, "/v1/users/me/capabilities", ""))["news"].(map[string]any)
		keys := func(field string) string {
			var out []string
			for _, item := range c[field].([]any) {
				out = append(out, item.(map[string]any)["key"].(string))
			}
			return strings.Join(out, ",")
		}
		if got := [2]string{keys("requestableSurfaces"), keys("sites")}; got != want {
			t.Errorf("%s: %v, want %v", as, got, want)
		}
		for _, team := range c["writableTeams"].([]any) {
			if m := team.(map[string]any); m["code"] == "WEBLAB" && fmt.Sprint(m["surfaces"]) != "[ana-site uygulama arge]" {
				t.Errorf("WEBLAB's own surfaces %v", m["surfaces"])
			}
		}
	}
}

// The new routes' answers follow the document.
func TestOpenAPISampleNewsSites(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab"]`)
	post, get, base := fiber.MethodPost, fiber.MethodGet, "/v1/news/"+id
	newsSampleCheck(t, get, "/news/surface-requests", newsSampleCall(t, e, "artLeader", get, "/v1/news/surface-requests?surface=artlab", ""), 200)
	newsSampleCheck(t, get, "/news/surface-requests", newsSampleCall(t, e, "artLeader", get, "/v1/news/surface-requests?surface=ana-site", ""), 400)
	newsSampleCheck(t, get, "/news/{id}/surface-requests/{surface}/preview",
		newsSampleCall(t, e, "artLeader", get, base+"/surface-requests/artlab/preview", ""), 200)
	body := `{"versionId":"` + v + `","note":"gerekçe"}`
	newsSampleCheck(t, post, "/news/{id}/surface-requests/{surface}/decline",
		newsSampleCall(t, e, "artLeader", post, base+"/surface-requests/artlab/decline", body), 200)
	newsSampleCheck(t, post, "/news/{id}/surface-requests/{surface}/accept",
		newsSampleCall(t, e, "artLeader", post, base+"/surface-requests/artlab/accept", body), 200)
	newsSampleCheck(t, get, "/news/{id}", newsSampleCall(t, e, "webLeader", get, base, ""), 200)
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	newsSampleCheck(t, get, "/news/sites/{surface}", newsSampleCall(t, e, "artLeader", get, "/v1/news/sites/artlab?limit=1", ""), 200)
	newsSampleCheck(t, get, "/news/sites/{surface}", newsSampleCall(t, e, "webLeader", get, "/v1/news/sites/artlab", ""), 403)
	resp := newsSampleCall(t, e, "artLeader", post, base+"/surfaces/artlab/remove", "")
	documentedResponse(t, post, "/news/{id}/surfaces/{surface}/remove", resp)
	if resp.StatusCode != 204 {
		t.Errorf("remove: %d", resp.StatusCode)
	}
}
