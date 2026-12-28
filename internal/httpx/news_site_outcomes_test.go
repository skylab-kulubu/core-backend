package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

// outcomesIn are the surfaceOutcomes of a waiting version, nil without the
// field.
func outcomesIn(t *testing.T, pending any) []news.SurfaceOutcome {
	t.Helper()
	version, ok := pending.(map[string]any)
	if !ok {
		t.Fatalf("no version waits: %v", pending)
	}
	raw, err := json.Marshal(version["surfaceOutcomes"])
	if err != nil {
		t.Fatal(err)
	}
	var out []news.SurfaceOutcome
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// outcomes are the waiting version's as who reads the News id.
func (e *newsEnv) outcomes(who, id string) []news.SurfaceOutcome {
	e.t.Helper()
	r := e.send(who, fiber.MethodGet, "/v1/news/"+id, "")
	wantStatus(e.t, who+" reads", r.rawResponse, 200, "")
	return outcomesIn(e.t, newsDoc(e.t, r)["pending"])
}

func outcomeOf(t *testing.T, list []news.SurfaceOutcome, key string) news.SurfaceOutcome {
	t.Helper()
	i := slices.IndexFunc(list, func(o news.SurfaceOutcome) bool { return o.Surface == key })
	if i < 0 {
		t.Fatalf("no outcome of %s in %+v", key, list)
	}
	return list[i]
}

// reaches submits a News of the Team owner ("": the club's) for surfaces YK
// chose in its draft, as who.
func (e *newsEnv) reaches(who, owner, title string, surfaces ...string) (id, version string) {
	e.t.Helper()
	id, _ = e.mustCreate(who, owner, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site"]}`)
	etag := e.send("yk", fiber.MethodGet, "/v1/news/"+id, "").etag
	patch := fmt.Sprintf(`{"title":%q,"surfaces":["%s"]}`, title, strings.Join(surfaces, `","`))
	wantStatus(e.t, "YK chooses the surfaces", e.patch("yk", id, etag, patch).rawResponse, 200, "")
	e.mustAction(who, id, "submit", "")
	return id, e.pending(id)
}

// What the News says before YK's approval is what the approval does: every
// answer, with and without a Team asked, on another Team's site, one whose
// Team was closed since, one without a Team and those the owner Team chooses by
// itself (AIRLAB artlab, GAMELAB yildizjam, SKYSEC skydays; arge, an area's,
// no Team), sent by a Leader and by YK, and the club's.
func TestNewsOutcomesAreWhatTheApprovalDoes(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	ctx := context.Background()
	const gamelab, skysec = "/UYELER/ARGE/GAMELAB", "/UYELER/ARGE/SKYSEC"
	for _, team := range []string{gamelab, skysec} {
		for _, path := range []string{team, team + "/LIDERLER"} {
			g := identity.Group{ID: uuid.NewString(), Name: path[strings.LastIndex(path, "/")+1:], Path: path}
			e.ids[path] = g.ID
			e.dir.PutGroup(g)
		}
		if err := e.dir.AddMember(ctx, e.ids[team+"/LIDERLER"], e.people["webLeader"]); err != nil {
			t.Fatal(err)
		}
	}
	e.delegation.ForgetAll()
	type row struct {
		sender, owner, site, state string
		// asked: the request names the Team asked.
		asked       bool
		answer      string
		drops       bool
		id, version string
	}
	var rows []*row
	all := []string{"artlab", "yildizjam", "skydays", "arge"}
	for _, by := range []struct {
		sender, owner string
		own, sites    []string
	}{
		{"webLeader", newsWeblab, []string{"arge"}, all},
		{"leader", newsAirlab, []string{"arge", "artlab"}, all},
		{"webLeader", gamelab, []string{"arge", "yildizjam"}, []string{"yildizjam"}},
		{"webLeader", skysec, []string{"arge", "skydays"}, []string{"skydays"}},
		{"yk", newsWeblab, []string{"arge"}, all},
		{"yk", "", nil, all},
	} {
		for _, site := range by.sites {
			none := news.AnswerNotAsked
			if slices.Contains(by.own, site) {
				none = news.AnswerNotNeeded
			}
			// Only a site with a Team a Leader's version never asked is left
			// out without an answer.
			rows = append(rows, &row{sender: by.sender, owner: by.owner, site: site, answer: none,
				drops: by.sender != "yk" && site == "artlab" && none == news.AnswerNotAsked})
			for _, state := range []string{news.RequestWaiting, news.RequestAccepted, news.RequestDeclined} {
				for _, asked := range []bool{true, false} {
					gone := asked && site != "artlab"
					rows = append(rows, &row{sender: by.sender, owner: by.owner, site: site, state: state, asked: asked, answer: state,
						drops: state != news.RequestAccepted || gone})
				}
			}
		}
	}
	for i, c := range rows {
		c.id, c.version = e.reaches(c.sender, c.owner, fmt.Sprintf("Haber %d", i), "ana-site", c.site)
		if _, err := e.pool.Exec(ctx, `DELETE FROM news_surface_requests WHERE version_id = $1`, c.version); err != nil {
			t.Fatal(err)
		}
		if c.state == "" {
			continue
		}
		var team *string
		if c.asked {
			id := uuid.NewString()
			team = &id
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO news_surface_requests (news_id, version_id, surface, state, team_group_id, asked_at, decided_at)
			VALUES ($1, $2, $3, $4, $5, now(), CASE WHEN $4 = 'waiting' THEN NULL ELSE now() END)`, c.id, c.version, c.site, c.state, team); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.dir.DeleteGroup(ctx, e.ids[newsYildizjam]); err != nil {
		t.Fatal(err)
	}
	e.delegation.ForgetAll()

	queue := map[string][]news.SurfaceOutcome{}
	for cursor, more := "", true; more; {
		page := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news?view=queue&limit=100&cursor="+cursor, ""))
		for _, item := range page["items"].([]any) {
			m := item.(map[string]any)
			queue[m["id"].(string)] = outcomesIn(t, m["pending"])
		}
		cursor, more = page["nextCursor"].(string)
	}
	for _, c := range rows {
		name := fmt.Sprintf("%s's of %q on %s, %q, asked %v", c.sender, c.owner, c.site, c.state, c.asked)
		got := e.outcomes("yk", c.id)
		want := []news.SurfaceOutcome{{Surface: "ana-site", Answer: news.AnswerNotNeeded},
			{Surface: c.site, Answer: c.answer, Drops: c.drops, CanAnswer: true}}
		if !slices.Equal(got, want) {
			t.Errorf("%s: says %+v, want %+v", name, got, want)
		}
		if !slices.Equal(queue[c.id], got) {
			t.Errorf("%s: the queue says %+v, the News %+v", name, queue[c.id], got)
		}
		var kept []string
		for _, o := range got {
			if !o.Drops {
				kept = append(kept, o.Surface)
			}
		}
		r := e.approve("yk", c.id, "")
		wantStatus(t, name+" approved", r.rawResponse, 200, "")
		if live := e.liveSurfaces(c.id); live != fmt.Sprint(kept) {
			t.Errorf("%s: live on %s, said %v", name, live, kept)
		}
		if warned := strings.Contains(fmt.Sprint(newsDoc(t, r)["warnings"]), news.WarnSurfacesDropped); warned != c.drops {
			t.Errorf("%s: warned %v", name, warned)
		}
	}

	// Every surface left out: the approval is refused.
	id, _ := e.asks("webLeader", `["artlab"]`)
	if got := e.outcomes("yk", id); !slices.Equal(got, []news.SurfaceOutcome{{Surface: "artlab", Answer: news.RequestWaiting, Drops: true, CanAnswer: true}}) {
		t.Errorf("alone and waiting: %+v", got)
	}
	wantStatus(t, "nothing is left", e.approve("yk", id, "").rawResponse, 409, news.CodeSurfaceNotAccepted)
}

// canAnswer is whether accept answers the reader. The site's own Leader still
// does not read the News.
func TestNewsOutcomesSayWhoMayAnswer(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	surfaces := []string{"ana-site", "uygulama", "arge", "artlab", "yildizjam", "skydays"}
	for _, sender := range []string{"webLeader", "yk"} {
		id, v := e.reaches(sender, newsWeblab, "Kim yanıtlar", surfaces...)
		wantStatus(t, "the site's Leader reads the News", e.send("artLeader", fiber.MethodGet, "/v1/news/"+id, "").rawResponse, 404, "")
		for _, c := range []struct {
			who string
			can []string
		}{
			{"dkOnly", nil},
			{"webLeader", nil},
			{"both", []string{"artlab"}},
			{"admin", []string{"arge", "artlab", "yildizjam", "skydays"}},
			{"yk", []string{"arge", "artlab", "yildizjam", "skydays"}},
		} {
			// YK's version asks nobody: a Leader has no request to answer.
			if sender == "yk" && c.who == "both" {
				c.can = nil
			}
			list := e.outcomes(c.who, id)
			if len(list) != len(surfaces) {
				t.Fatalf("%s reads %+v", c.who, list)
			}
			for i, key := range surfaces {
				o := list[i]
				if o.Surface != key || o.CanAnswer != slices.Contains(c.can, key) {
					t.Errorf("%s's version, %s on %s: %+v", sender, c.who, key, o)
				}
				if r := e.answer(c.who, id, key, "accept", v); (r.status == 200) != o.CanAnswer {
					t.Errorf("%s's version, %s on %s: said %v, accept is %d %s", sender, c.who, key, o.CanAnswer, r.status, r.body)
				}
			}
		}
	}
}

// A site that takes the News off declines the version waiting: the outcome
// says so, for a version that asked nobody too.
func TestNewsOutcomesAfterTheSiteTookItOff(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	for _, sender := range []string{"both", "yk"} {
		id, _ := e.asks(sender, `["ana-site","artlab"]`)
		wantStatus(t, "approves", e.approve("yk", id, "").rawResponse, 200, "")
		v := e.edits(sender, id, `{"title":"İkinci","changeNote":"başlık"}`)
		before := news.SurfaceOutcome{Surface: "artlab", Answer: news.RequestAccepted, CanAnswer: true}
		if sender == "yk" {
			before.Answer = news.AnswerNotAsked
		}
		if got := outcomeOf(t, e.outcomes("yk", id), "artlab"); got != before {
			t.Errorf("%s: before %+v", sender, got)
		}
		e.off("artLeader", id, "artlab", "")
		if got := outcomeOf(t, e.outcomes("yk", id), "artlab"); got != (news.SurfaceOutcome{Surface: "artlab", Answer: news.RequestDeclined,
			Drops: true, CanAnswer: true}) {
			t.Errorf("%s: after %+v", sender, got)
		}
		wantStatus(t, "accepts again", e.answer("yk", id, "artlab", "accept", v).rawResponse, 200, "")
		if got := outcomeOf(t, e.outcomes("yk", id), "artlab"); got.Answer != news.RequestAccepted || got.Drops {
			t.Errorf("%s: accepted again %+v", sender, got)
		}
		wantStatus(t, "approves the next", e.approve("yk", id, "").rawResponse, 200, "")
		if got := e.liveSurfaces(id); got != "[ana-site artlab]" {
			t.Errorf("%s: live on %s", sender, got)
		}
	}
}

// Only a version waiting for YK has outcomes: one waiting for its Leader asked
// nobody yet, an approved one is decided. The write that sends it on to YK
// answers them too.
func TestNewsOutcomesOnlyWhileYKDecides(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	wantStatus(t, "open", e.setting("webLeader", newsWeblab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	id, _ := e.mustCreate("outsider", newsWeblab, strings.TrimSuffix(fullHaber, "}")+`,"surfaces":["ana-site","artlab"]}`)
	if got := outcomesIn(t, e.mustAction("outsider", id, "submit", "")["pending"]); got != nil {
		t.Errorf("waiting for its Leader: %+v", got)
	}
	v := e.pending(id)
	sent := outcomesIn(t, e.mustAction("webLeader", id, "review/forward", `{"versionId":"`+v+`"}`)["pending"])
	want := []news.SurfaceOutcome{{Surface: "ana-site", Answer: news.AnswerNotNeeded}, {Surface: "artlab", Answer: news.RequestWaiting, Drops: true}}
	if !slices.Equal(sent, want) || !slices.Equal(e.outcomes("outsider", id), want) {
		t.Errorf("sent on: %+v", sent)
	}
	r := e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(24*time.Hour))+`"`)
	wantStatus(t, "approves for later", r.rawResponse, 200, "")
	if got := outcomesIn(t, newsDoc(t, r)["pending"]); got != nil {
		t.Errorf("approved: %+v", got)
	}
}

// siteReads counts the reads of the sites' Teams, failing them while down and
// not answering them while hangs.
type siteReads struct {
	news.Directory
	n           atomic.Int32
	down, hangs bool
}

func (d *siteReads) TeamWithCode(ctx context.Context, code string) (string, error) {
	d.n.Add(1)
	switch {
	case d.down:
		return "", errKeycloakDown
	case d.hangs:
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Minute):
			return "", errKeycloakDown
		}
	}
	return d.Directory.TeamWithCode(ctx, code)
}

// A list reads no more for many versions than for one. When the sites' Teams
// cannot be read, or not in time, the News, a list and a write answer without
// the outcomes, a list trying once; YK's approval is refused.
func TestNewsOutcomesReads(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.withSites()
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	queries := &queryCount{}
	config := e.pool.Config()
	config.ConnConfig.Tracer = queries
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	dir := &siteReads{Directory: e.delegation}
	service := func(dir news.Directory) *news.Service {
		t.Helper()
		svc, err := news.NewService(news.Options{Mode: news.ModeOn, Store: news.NewPostgresStore(pool), Dir: dir,
			Authz: authz.NewAuthorizer(policy), Events: event.NewPostgresStore(pool), Seasons: season.NewPostgresStore(pool),
			Surfaces: surfaces, Outbox: &e.outbox, Logf: t.Logf, Now: e.now})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := service(dir)
	ctx, leader := context.Background(), authz.Principal{ID: e.people["webLeader"].String()}
	yk := authz.Principal{ID: e.people["yk"].String(), Groups: []string{"/UYELER/YK"}}
	list := func(p authz.Principal, view string, items, outcomes int) (sites int32, sql int64) {
		t.Helper()
		dir.n.Store(0)
		queries.n.Store(0)
		page, err := svc.List(ctx, p, news.ListParams{View: view})
		if err != nil || len(page.Items) != items {
			t.Fatalf("%d items, %v", len(page.Items), err)
		}
		for _, item := range page.Items {
			if len(item.Pending.SurfaceOutcomes) != outcomes {
				t.Errorf("%s: %+v", item.ID, item.Pending.SurfaceOutcomes)
			}
		}
		return dir.n.Load(), queries.n.Load()
	}
	id, version := e.asks("webLeader", `["ana-site","artlab","yildizjam"]`)
	oneSites, oneSQL := list(leader, news.ViewTeam, 1, 3)
	for range 4 {
		e.asks("webLeader", `["ana-site","artlab","yildizjam"]`)
	}
	if sites, sql := list(leader, news.ViewTeam, 5, 3); sites != oneSites || sql != oneSQL {
		t.Errorf("five versions read %d sites in %d queries, one %d in %d", sites, sql, oneSites, oneSQL)
	}
	club, clubVersion := e.reaches("yk", "", "Kulübün haberi", "ana-site", "artlab", "yildizjam")

	dir.down = true
	get := func(p authz.Principal, id string, requests int) {
		t.Helper()
		dir.n.Store(0)
		view, err := svc.Get(ctx, p, uuid.MustParse(id))
		if err != nil || view.Pending == nil || view.Pending.SurfaceOutcomes != nil || len(view.Pending.SurfaceRequests) != requests {
			t.Errorf("%s without its sites' Teams: %v, %+v", id, err, view.Pending)
		}
		if n := dir.n.Load(); n != 1 {
			t.Errorf("%s: %d reads", id, n)
		}
	}
	get(leader, id, 2)
	get(yk, club, 0)
	if sites, _ := list(yk, news.ViewQueue, 6, 0); sites != 1 {
		t.Errorf("a list tries %d times", sites)
	}
	for id, version := range map[string]string{id: version, club: clubVersion} {
		if _, err := svc.Approve(ctx, yk, uuid.MustParse(id), news.ApproveInput{VersionID: uuid.MustParse(version)}); !errors.Is(err, news.ErrUnavailable) {
			t.Errorf("YK approves %s without the sites' Teams: %v", id, err)
		}
	}
	etag := e.send("webLeader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "starts a draft", e.patch("webLeader", id, etag, `{"title":"Yeni"}`).rawResponse, 200, "")
	revision := int64(e.doc(id)["revision"].(float64))
	view, err := svc.PatchDraft(ctx, leader, uuid.MustParse(id), revision, []byte(`{"title":"Daha yeni"}`))
	if err != nil || view.Draft == nil || view.Draft.Title != "Daha yeni" || view.Pending == nil || view.Pending.SurfaceOutcomes != nil {
		t.Errorf("the saved draft answers %v, %+v", err, view.Pending)
	}

	dir.down, dir.hangs = false, true
	start := time.Now()
	if sites, _ := list(yk, news.ViewQueue, 6, 0); sites != 1 {
		t.Errorf("a list waits %d times", sites)
	}
	if waited := time.Since(start); waited > 20*time.Second {
		t.Errorf("a list waits %s for Keycloak", waited)
	}

	// The realm's Groups answer after the first request gave up: it is
	// without the outcomes, the next one has them from the same read.
	slow := &slowGroups{Memory: e.dir, answer: make(chan struct{})}
	svc = service(identity.NewTeamDelegation(policy, slow, slow, identity.TeamDelegationOptions{}))
	pending := func() []news.SurfaceOutcome {
		t.Helper()
		view, err := svc.Get(ctx, yk, uuid.MustParse(id))
		if err != nil || view.Pending == nil {
			t.Fatalf("%v, %+v", err, view.Pending)
		}
		return view.Pending.SurfaceOutcomes
	}
	if got := pending(); got != nil {
		t.Errorf("before Keycloak answered: %+v", got)
	}
	close(slow.answer)
	if got := pending(); len(got) != 3 {
		t.Errorf("after it: %+v", got)
	}
	if n := slow.n.Load(); n != 1 {
		t.Errorf("%d reads of the realm's Groups", n)
	}
}

// slowGroups lists the realm's Groups once answer is closed.
type slowGroups struct {
	*identity.Memory
	n      atomic.Int32
	answer chan struct{}
}

func (d *slowGroups) ListGroups(ctx context.Context) ([]identity.Group, error) {
	d.n.Add(1)
	select {
	case <-d.answer:
		return d.Memory.ListGroups(ctx)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
