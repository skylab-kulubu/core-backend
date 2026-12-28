package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// off takes the News id off a site.
func (e *newsEnv) off(as, id, surface, body string) {
	e.t.Helper()
	wantStatus(e.t, as+" takes it off "+surface, e.action(as, id, "surfaces/"+surface+"/remove", body).rawResponse, 204, "")
}

// toldRemoved are the people told that the News id left a site.
func (e *newsEnv) toldRemoved(id string) []string {
	e.t.Helper()
	var out []string
	for _, n := range newsNoticesOf(e.t, e, id) {
		rest, ok := strings.CutPrefix(n, "decided/person/")
		if !ok || !strings.HasSuffix(rest, "/"+news.EventSurfaceRemoved) {
			continue
		}
		who := strings.TrimSuffix(rest, "/"+news.EventSurfaceRemoved)
		for name, person := range e.people {
			if person.String() == who {
				who = name
			}
		}
		out = append(out, who)
	}
	return out
}

// requestState is the state and the note of version's request for surface.
func (e *newsEnv) requestState(version, surface string) (state, note string) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT state, COALESCE(note, '') FROM news_surface_requests
		WHERE version_id = $1 AND surface = $2`, version, surface).Scan(&state, &note); err != nil {
		e.t.Fatal(err)
	}
	return state, note
}

// edits writes patch over the News id as who and submits it; it answers the
// version waiting.
func (e *newsEnv) edits(who, id, patch string) string {
	e.t.Helper()
	etag := e.send(who, fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(e.t, who+" edits", e.patch(who, id, etag, patch).rawResponse, 200, "")
	e.mustAction(who, id, "submit", "")
	return e.pending(id)
}

// Whoever sent the version YK approved is told each time a site takes the
// News off, not who narrowed it before: another site, YK, or the scheduler
// leaving a site out.
func TestNewsOffTheSiteTellsWhoSentTheNews(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	approved := func(surfaces, extra string) string {
		id, v := e.asks("webLeader", surfaces)
		wantStatus(t, "ARTLAB accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
		if strings.Contains(surfaces, "yildizjam") {
			wantStatus(t, "YILDIZJAM accepts", e.answer("yk", id, "yildizjam", "accept", v).rawResponse, 200, "")
		}
		wantStatus(t, "approves", e.approve("yk", id, extra).rawResponse, 200, "")
		return id
	}

	id := approved(`["ana-site","artlab","yildizjam"]`, "")
	e.off("artLeader", id, "artlab", "")
	e.off("yk", id, "yildizjam", "")
	if got := e.toldRemoved(id); !slices.Equal(got, []string{"webLeader", "webLeader"}) {
		t.Errorf("two sites one after the other tell %v", got)
	}

	id = approved(`["ana-site","uygulama","artlab"]`, "")
	wantStatus(t, "YK narrows", e.action("yk", id, "restrict", `{"surfaces":["ana-site","artlab"]}`).rawResponse, 200, "")
	e.off("artLeader", id, "artlab", "")
	if got := e.toldRemoved(id); !slices.Equal(got, []string{"webLeader"}) {
		t.Errorf("after YK's narrowing: %v", got)
	}

	id = approved(`["ana-site","artlab","yildizjam"]`, `,"publishAt":"`+at(newsNow.Add(24*time.Hour))+`"`)
	e.off("artLeader", id, "artlab", "")
	if r := e.pass(25 * time.Hour); r.Published != 1 {
		t.Fatalf("its time: %+v", r)
	}
	if got := e.liveSurfaces(id); got != "[ana-site yildizjam]" {
		t.Fatalf("live on %s", got)
	}
	e.off("yk", id, "yildizjam", "")
	if got := e.toldRemoved(id); !slices.Equal(got, []string{"webLeader", "webLeader"}) {
		t.Errorf("published by the scheduler: %v", got)
	}
}

// A site without a Team has nobody to ask: what YK put on it, in the draft or
// live, goes on through a Leader's edit and YK decides; a Leader adds none. A
// site with a Team is asked, whoever chose it.
func TestNewsSiteWithoutATeamIsYKs(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, _ := e.mustCreate("webLeader", newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site"]}`)
	etag := e.send("yk", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "YK adds them", e.patch("yk", id, etag, `{"surfaces":["ana-site","skydays","artlab"]}`).rawResponse, 200, "")
	v := e.edits("webLeader", id, `{"title":"Liderin düzeltmesi"}`)
	if got := e.requests("yk"); !slices.Equal(got, []string{id + "/artlab/waiting/true"}) {
		t.Errorf("asked %v", got)
	}
	wantStatus(t, "ARTLAB accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
	r := e.approve("yk", id, "")
	wantStatus(t, "approves", r.rawResponse, 200, "")
	if doc := newsDoc(t, r); doc["warnings"] != nil {
		t.Errorf("warnings %v", doc["warnings"])
	}
	if got := e.liveSurfaces(id); got != "[ana-site skydays artlab]" {
		t.Errorf("live on %s", got)
	}

	// Live there: the next version keeps it, ARTLAB is asked again.
	e.edits("webLeader", id, `{"title":"İkinci düzeltme","changeNote":"başlık"}`)
	if got := e.requests("yk"); !slices.Equal(got, []string{id + "/artlab/waiting/true"}) {
		t.Errorf("the second version asks %v", got)
	}
	wantStatus(t, "approves the second", e.approve("yk", id, "").rawResponse, 200, "")
	if got := e.liveSurfaces(id); got != "[ana-site skydays]" {
		t.Errorf("the second is live on %s", got)
	}
	etag = e.send("webLeader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "a Leader adds another", e.patch("webLeader", id, etag, `{"surfaces":["ana-site","skydays","yildizjam"]}`).rawResponse, 200, "")
	other, _ := e.mustCreate("webLeader", newsWeblab, fullHaber)
	etag = e.send("webLeader", fiber.MethodGet, "/v1/news/"+other, "").etag
	wantStatus(t, "a Leader adds one without a Team", e.patch("webLeader", other, etag, `{"surfaces":["skydays"]}`).rawResponse,
		422, news.CodeSurfaceNotAllowed)
}

// A News taken off a site does not come back with the version its Leader had
// accepted before: the request is declined with the reason. They may accept
// it again.
func TestNewsOffTheSiteDeclinesTheNextVersion(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	for _, c := range []struct {
		name        string
		answered    bool
		note, says  string
		acceptAgain bool
		live        string
	}{
		{"accepted", true, `{"note":"yer yok"}`, "yer yok", false, "[ana-site]"},
		{"waiting", false, "", "", false, "[ana-site]"},
		{"accepted again", true, `{"note":"yer yok"}`, "yer yok", true, "[ana-site artlab]"},
	} {
		id, v := e.asks("webLeader", `["ana-site","artlab"]`)
		wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
		wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
		v = e.edits("yk", id, `{"title":"İkinci","changeNote":"başlık"}`)
		// YK's own asks nobody: its Leader sends the third.
		if got := e.requests("artLeader"); len(got) != 0 {
			t.Fatalf("%s: YK's own asks %v", c.name, got)
		}
		wantStatus(t, "returns", e.action("yk", id, "return", `{"versionId":"`+v+`","note":"düzelt"}`).rawResponse, 200, "")
		v = e.edits("both", id, `{"title":"Üçüncü","changeNote":"başlık"}`)
		if !c.answered {
			if _, err := e.pool.Exec(context.Background(), `UPDATE news_surface_requests SET state = 'waiting', decided_by = NULL, decided_at = NULL
				WHERE version_id = $1`, v); err != nil {
				t.Fatal(err)
			}
		}
		e.off("artLeader", id, "artlab", c.note)
		if state, note := e.requestState(v, "artlab"); state != news.RequestDeclined || note != c.says {
			t.Errorf("%s: the next version's request is %s, %q", c.name, state, note)
		}
		// Another person sent the one waiting: they are told of theirs.
		if got := newsNoticesOf(t, e, id); !slices.Contains(got, "decided/person/"+e.people["both"].String()+"/"+news.EventSurfaceDeclined) ||
			!slices.Equal(e.toldRemoved(id), []string{"webLeader"}) {
			t.Errorf("%s: told %v", c.name, got)
		}
		if c.acceptAgain {
			wantStatus(t, "accepts again", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
		}
		wantStatus(t, "approves the next", e.approve("yk", id, "").rawResponse, 200, "")
		if got := e.liveSurfaces(id); got != c.live {
			t.Errorf("%s: live on %s, want %s", c.name, got, c.live)
		}
	}
}

// Nor does it come back with a version that goes to the site without asking:
// the owner Team's own site, or YK's version. The Leaders, or YK in their
// place, may accept it again, a site without a Team too.
func TestNewsOffTheSiteDeclinesTheVersionThatAskedNobody(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	for _, c := range []struct{ name, team, author, editor, again, live string }{
		{"the owner Team's own site", newsAirlab, "leader", "leader", "", "[ana-site]"},
		{"YK's version", newsWeblab, "yk", "yk", "", "[ana-site]"},
		{"accepted again by the Leader", newsAirlab, "leader", "leader", "artLeader", "[ana-site artlab]"},
		{"accepted again by YK", newsWeblab, "yk", "yk", "yk", "[ana-site artlab]"},
	} {
		id, _ := e.mustCreate(c.author, c.team, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site","artlab"]}`)
		e.mustAction(c.author, id, "submit", "")
		wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
		v := e.edits(c.editor, id, `{"title":"İkinci","changeNote":"başlık"}`)
		if got := e.requests("artLeader"); len(got) != 0 {
			t.Fatalf("%s: asked %v", c.name, got)
		}
		e.off("artLeader", id, "artlab", "")
		if got := e.liveSurfaces(id); got != "[ana-site]" {
			t.Fatalf("%s: off it is live on %s", c.name, got)
		}
		if c.again != "" {
			wantStatus(t, "accepts again", e.answer(c.again, id, "artlab", "accept", v).rawResponse, 200, "")
		}
		r := e.approve("yk", id, "")
		wantStatus(t, "approves the next", r.rawResponse, 200, "")
		if got := e.liveSurfaces(id); got != c.live {
			t.Errorf("%s: live on %s, want %s", c.name, got, c.live)
		}
		if warned := strings.Contains(fmt.Sprint(newsDoc(t, r)["warnings"]), news.WarnSurfacesDropped); warned != (c.again == "") {
			t.Errorf("%s: warned %v", c.name, warned)
		}
	}

	id, _ := e.mustCreate("yk", newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site","skydays"]}`)
	e.mustAction("yk", id, "submit", "")
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	v := e.edits("yk", id, `{"title":"İkinci","changeNote":"başlık"}`)
	e.off("yk", id, "skydays", "")
	if state, note := e.requestState(v, "skydays"); state != news.RequestDeclined || note != "" {
		t.Errorf("skydays is %s, %q", state, note)
	}
	wantStatus(t, "YK accepts it again", e.answer("yk", id, "skydays", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves the next", e.approve("yk", id, "").rawResponse, 200, "")
	if got := e.liveSurfaces(id); got != "[ana-site skydays]" {
		t.Errorf("without a Team: live on %s", got)
	}
}

// turning is the directory of a caller who becomes the Team's Leader between
// two reads of one request: turn runs before the read number at.
type turning struct {
	news.Directory
	reads atomic.Int32
	at    int32
	turn  func()
}

func (d *turning) WorkspaceManagesVia(ctx context.Context, userID uuid.UUID, g identity.WorkspaceGroup) (string, error) {
	if d.reads.Add(1) == d.at {
		d.turn()
	}
	return d.Directory.WorkspaceManagesVia(ctx, userID, g)
}

// The sites to ask are read before the record is locked: a submission or a
// forward decided on other grounds than they were read on is refused, never
// sent to YK without asking.
func TestNewsAsksAreForTheGroundsTheyWereReadOn(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	wantStatus(t, "open", e.setting("webLeader", newsWeblab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	leaders, person := e.ids[newsWeblab+"/LIDERLER"], e.people["outsider"]
	run := func(at int32, do func(svc *news.Service, p authz.Principal) error) error {
		t.Helper()
		dir := &turning{Directory: e.delegation, at: at, turn: func() {
			if err := e.dir.AddMember(context.Background(), leaders, person); err != nil {
				t.Error(err)
			}
			e.delegation.ForgetAll()
		}}
		svc, err := news.NewService(news.Options{Mode: news.ModeOn, Store: news.NewPostgresStore(e.pool), Dir: dir,
			Authz: authz.NewAuthorizer(policy), Events: event.NewPostgresStore(e.pool), Seasons: season.NewPostgresStore(e.pool),
			Surfaces: surfaces, Outbox: &e.outbox, Logf: t.Logf, Now: e.now})
		if err != nil {
			t.Fatal(err)
		}
		err = do(svc, authz.Principal{ID: person.String()})
		if err := e.dir.RemoveMember(context.Background(), leaders, person); err != nil {
			t.Fatal(err)
		}
		e.delegation.ForgetAll()
		return err
	}
	changed := func(what string, err error) {
		t.Helper()
		var refused *news.ProblemError
		if !errors.As(err, &refused) || refused.Status != 409 || refused.Code != news.CodeVersionChanged {
			t.Errorf("%s: %v", what, err)
		}
	}
	id, _ := e.mustCreate("outsider", newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site","artlab"]}`)
	newsID := uuid.MustParse(id)
	revision := int64(e.doc(id)["revision"].(float64))
	// submittableMedia reads first, then the sites, then the transition.
	changed("submits", run(3, func(svc *news.Service, p authz.Principal) error {
		_, err := svc.Submit(context.Background(), p, newsID, revision, news.SubmitInput{})
		return err
	}))
	if got := e.doc(id)["state"]; got != news.StateDraft {
		t.Fatalf("refused, yet %v", got)
	}
	e.mustAction("outsider", id, "submit", "")
	version := uuid.MustParse(e.pending(id))
	changed("forwards", run(2, func(svc *news.Service, p authz.Principal) error {
		_, err := svc.Forward(context.Background(), p, newsID, news.ForwardInput{VersionID: version})
		return err
	}))
	if got := e.doc(id)["pendingState"]; got != news.StateLeaderReview {
		t.Fatalf("refused, yet %v", got)
	}
}

// A version that reached YK without asking (sent on by the release before) is
// not accepted by the site it never asked; YK's own asks nobody.
func TestNewsSentOnWithoutAskingIsNotAccepted(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	forget := func(version string) {
		t.Helper()
		if _, err := e.pool.Exec(context.Background(), `DELETE FROM news_surface_requests WHERE version_id = $1`, version); err != nil {
			t.Fatal(err)
		}
	}
	id, v := e.asks("webLeader", `["ana-site","arge","artlab"]`)
	forget(v)
	r := e.approve("yk", id, "")
	wantStatus(t, "approves", r.rawResponse, 200, "")
	if w := fmt.Sprint(newsDoc(t, r)["warnings"]); !strings.Contains(w, news.WarnSurfacesDropped) || !strings.Contains(w, "artlab") {
		t.Errorf("warnings %s", w)
	}
	if got := e.liveSurfaces(id); got != "[ana-site arge]" {
		t.Errorf("live on %s", got)
	}
	// YK may answer for the site it never asked; its Leaders have no request.
	id, v = e.asks("webLeader", `["ana-site","artlab"]`)
	forget(v)
	wantStatus(t, "ARTLAB was not asked", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 404, "")
	wantStatus(t, "a site it does not go to", e.answer("yk", id, "yildizjam", "accept", v).rawResponse, 404, "")
	wantStatus(t, "YK accepts", e.answer("yk", id, "artlab", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	if got := e.liveSurfaces(id); got != "[ana-site artlab]" {
		t.Errorf("YK accepted in their place, live on %s", got)
	}
	only, v := e.asks("webLeader", `["artlab"]`)
	forget(v)
	wantStatus(t, "nothing accepted", e.approve("yk", only, "").rawResponse, 409, news.CodeSurfaceNotAccepted)
	own, _ := e.asks("yk", `["ana-site","artlab"]`)
	wantStatus(t, "YK's own", e.approve("yk", own, "").rawResponse, 200, "")
	if got := e.liveSurfaces(own); got != "[ana-site artlab]" {
		t.Errorf("YK's own is live on %s", got)
	}
}

// A site's answer and its pins are not the News's: whoever edits it goes on.
func TestNewsSiteAnswersKeepTheOpenEdit(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab"]`)
	read := func() (string, any) {
		r := e.send("webLeader", fiber.MethodGet, "/v1/news/"+id, "")
		return r.etag, newsDoc(t, r)["updatedAt"]
	}
	etag, updated := read()
	same := func(what string, r newsResponse, status int) {
		t.Helper()
		wantStatus(t, what, r.rawResponse, status, "")
		if now, at := read(); now != etag || at != updated {
			t.Errorf("%s: the News is %s of %v, was %s of %v", what, now, at, etag, updated)
		}
	}
	same("declines", e.answer("artLeader", id, "artlab", "decline", v), 200)
	same("accepts", e.answer("artLeader", id, "artlab", "accept", v), 200)
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	etag, updated = read()
	pin := "/v1/news/" + id + "/surfaces/artlab/pin"
	same("pins", e.send("artLeader", fiber.MethodPut, pin, `{"until":"`+at(newsNow.Add(time.Hour))+`"}`), 204)
	same("unpins", e.send("artLeader", fiber.MethodDelete, pin, ""), 204)
	wantStatus(t, "the open edit is saved", e.patch("webLeader", id, etag, `{"title":"Yeni başlık"}`).rawResponse, 200, "")
}

// YK approves without a site by hand: nothing asks there any more.
func TestNewsApprovedWithoutTheSiteByHand(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab","yildizjam"]`)
	wantStatus(t, "YILDIZJAM accepts", e.answer("yk", id, "yildizjam", "accept", v).rawResponse, 200, "")
	r := e.approve("yk", id, `,"surfaces":["ana-site"]`)
	wantStatus(t, "approves", r.rawResponse, 200, "")
	if doc := newsDoc(t, r); doc["warnings"] != nil {
		t.Errorf("YK's own choice warns: %v", doc["warnings"])
	}
	for _, surface := range []string{"artlab", "yildizjam"} {
		// YK's answer now: the acceptance's note is not shown as YK's.
		if state, note := e.requestState(v, surface); state != news.RequestDropped || note != "" {
			t.Errorf("%s's request is %s with the note %q", surface, state, note)
		}
	}
	if !slices.Contains(e.kinds(id), news.EventSurfaceDropped) {
		t.Errorf("audit rows %v", e.kinds(id))
	}
	var open int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND decision = 'site' AND done_at IS NULL`,
		id).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d notices still ask (%v)", open, err)
	}
}

// The history shows a version as it went out: without the site that took it
// off before its time, once it is live or replaced too.
func TestNewsHistoryWithoutTheSiteTakenOff(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	id, v := e.asks("webLeader", `["ana-site","artlab"]`)
	wantStatus(t, "accepts", e.answer("artLeader", id, "artlab", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves for later", e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(24*time.Hour))+`"`).rawResponse, 200, "")
	e.off("artLeader", id, "artlab", "")
	check := func(when string) {
		t.Helper()
		for _, item := range newsDoc(t, e.send("webLeader", fiber.MethodGet, "/v1/news/"+id+"/versions", ""))["items"].([]any) {
			if got := fmt.Sprint(item.(map[string]any)["surfaces"]); got != "[ana-site]" {
				t.Errorf("%s: version %v on %s", when, item.(map[string]any)["number"], got)
			}
		}
		doc := newsDoc(t, e.send("webLeader", fiber.MethodGet, "/v1/news/"+id+"/versions/1", ""))
		if got := fmt.Sprint(doc["terms"].(map[string]any)["surfaces"]); got != "[ana-site]" {
			t.Errorf("%s: the version's terms on %s", when, got)
		}
	}
	check("waiting")
	if r := e.pass(25 * time.Hour); r.Published != 1 {
		t.Fatalf("its time: %+v", r)
	}
	check("published")
	diff := newsDoc(t, e.send("webLeader", fiber.MethodGet, "/v1/news/"+id+"/diff?from=1&to=2", ""))
	for _, c := range diff["changes"].([]any) {
		if c.(map[string]any)["field"] == "surfaces" {
			t.Errorf("the two versions differ by %v", c)
		}
	}
}

// The Leader of the Team above the site's answers for it as its own Leader
// does; the record says through which Team.
func TestNewsSiteOfTheTeamBelow(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	// The Team of the site yildizjam is under ARTLAB, with no Leader of its own.
	e.dir.PutGroup(identity.Group{ID: e.ids[newsYildizjam], Name: "YILDIZJAM", Path: newsArtlab + "/YILDIZJAM"})
	e.delegation.ForgetAll()

	id, v := e.asks("webLeader", `["ana-site","yildizjam"]`)
	if got := e.requests("artLeader"); !slices.Equal(got, []string{id + "/yildizjam/waiting/true"}) {
		t.Fatalf("asked %v", got)
	}
	// A Leader beside the site's Team is asked nothing.
	if got := e.requests("artSub"); len(got) != 0 {
		t.Errorf("a Leader beside it is asked %v", got)
	}
	wantStatus(t, "beside it", e.answer("artSub", id, "yildizjam", "accept", v).rawResponse, 403, news.CodeSiteNotAllowed)
	wantStatus(t, "accepts", e.answer("artLeader", id, "yildizjam", "accept", v).rawResponse, 200, "")
	wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
	pin := e.send("artLeader", fiber.MethodPut, "/v1/news/"+id+"/surfaces/yildizjam/pin", `{"until":"`+at(newsNow.Add(time.Hour))+`"}`)
	wantStatus(t, "pins", pin.rawResponse, 204, "")
	e.off("artLeader", id, "yildizjam", "")
	rows := 0
	for _, row := range newsEventsOf(t, e.pool, id) {
		if row.kind == news.EventSurfaceAccepted || row.kind == news.EventSurfacePinned || row.kind == news.EventSurfaceRemoved {
			rows++
			if row.actor != e.people["artLeader"].String() || row.basis != news.BasisLeader || row.via != e.ids[newsArtlab] {
				t.Errorf("the row %+v", row)
			}
		}
	}
	if rows != 3 {
		t.Errorf("%d rows of the Leader above", rows)
	}
}
