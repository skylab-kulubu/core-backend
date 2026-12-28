package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// serviceLogging is another core whose lines go to logf.
func (e *newsEnv) serviceLogging(logf func(string, ...any)) *news.Service {
	e.t.Helper()
	e.logf = logf
	defer func() { e.logf = nil }()
	return e.service(nil)
}

// newsPublishingEnv is a News env whose service publishes to a fake
// inscribed with the publisher's token.
func newsPublishingEnv(t *testing.T) (*newsEnv, *fakeInscribed, *fakeTokens) {
	t.Helper()
	fake := newFakeInscribed(t)
	tokens := &fakeTokens{current: "fresh", next: "fresh"}
	return newNewsEnvWith(t, news.ModeOn, fake.client(tokens)), fake, tokens
}

// publish runs one publisher pass, the clock moved ahead by shift.
func (e *newsEnv) publish(shift time.Duration) news.PublisherReport {
	e.t.Helper()
	e.clock.Lock()
	e.shift = shift
	e.clock.Unlock()
	if e.pub == nil {
		e.pub = e.service(nil)
	}
	report, err := e.pub.PublishPass(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return report
}

type newsJob struct {
	op, reason, state, outcome, lastError string
	attempts                              int
	nextAttempt                           time.Time
}

// newsJobs are a News's publisher jobs, oldest first.
func (e *newsEnv) newsJobs(id string) []newsJob {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT op, reason, state, COALESCE(outcome, ''), COALESCE(last_error, ''), attempts,
		next_attempt_at FROM news_publications WHERE news_id = $1 ORDER BY seq`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []newsJob
	for rows.Next() {
		var j newsJob
		if err := rows.Scan(&j.op, &j.reason, &j.state, &j.outcome, &j.lastError, &j.attempts, &j.nextAttempt); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, j)
	}
	return out
}

func lastJob(t *testing.T, jobs []newsJob) newsJob {
	t.Helper()
	if len(jobs) == 0 {
		t.Fatal("no job")
	}
	return jobs[len(jobs)-1]
}

// inscribedOf is the News's inscribed side as core keeps it.
func (e *newsEnv) inscribedOf(id string) map[string]any {
	e.t.Helper()
	i, _ := e.doc(id)["inscribed"].(map[string]any)
	return i
}

func (e *newsEnv) slugOf(id string) string {
	e.t.Helper()
	slug, _ := e.doc(id)["slug"].(string)
	if slug == "" {
		e.t.Fatalf("%s has no slug", id)
	}
	return slug
}

func wantCalls(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: calls %q, want %q", name, got, want)
	}
}

// The publisher writes the live version whole (spec §4.2, §9.1): the first
// PUT names no version, the next ones the version core last saw; the
// record carries the byline, the Teams' codes, the surfaces, the canonical
// address, coreId and coreVersion, and no workflow field and no person.
// Unpublishing archives it (DELETE with the version); a new approval
// restores it and writes it again; a job whose record did not change
// writes nothing.
func TestNewsPublisherWritesTheRecord(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, `{"kind":"haber","title":"Yapay zekâ atölyesi","summary":"Kısa özet","body":"<p>Gövde</p>",
		"tags":["ai"],"links":[{"url":"https://example.test/a","label":"Kaynak"}],"seasonId":"`+e.season.String()+`"}`)
	slug := e.slugOf(id)
	if r := e.publish(0); r.Written != 1 {
		t.Fatalf("first pass %+v", r)
	}
	wantCalls(t, "first write", fake.takeCalls(), "PUT "+slug+" version=-")
	rec := fake.record(slug)
	if rec == nil || rec.version != 1 {
		t.Fatalf("inscribed %+v", rec)
	}
	d := rec.data
	for key, want := range map[string]any{"coreId": id, "coreVersion": float64(1), "kind": "haber", "title": "Yapay zekâ atölyesi",
		"summary": "Kısa özet", "body": "<p>Gövde</p>", "author": "AIRLAB · Yapay Zekâ", "ownerTeam": "AIRLAB",
		"ownerTeamName": "AIRLAB · Yapay Zekâ", "audience": news.AudienceEveryone, "featured": false, "seasonId": e.season.String(),
		"seasonName": "2026-2027", "canonicalUrl": "https://yildizskylab.com/haberler/" + slug} {
		if fmt.Sprint(d[key]) != fmt.Sprint(want) {
			t.Errorf("%s = %v, want %v", key, d[key], want)
		}
	}
	if fmt.Sprint(d["surfaces"]) != "[ana-site uygulama arge]" || fmt.Sprint(d["tags"]) != "[ai]" ||
		fmt.Sprint(d["links"]) != "[map[href:https://example.test/a label:Kaynak]]" {
		t.Errorf("lists %v %v %v", d["surfaces"], d["tags"], d["links"])
	}
	if at, err := time.Parse(time.RFC3339, fmt.Sprint(d["publishedAt"])); err != nil || !strings.HasSuffix(fmt.Sprint(d["publishedAt"]), "Z") || at.IsZero() {
		t.Errorf("publishedAt %v", d["publishedAt"])
	}
	// No workflow field, no person (ADR 0099, spec §4.2).
	raw, _ := json.Marshal(d)
	for key := range d {
		if !newsV3Fields[key] {
			t.Errorf("a field off the definition: %s", key)
		}
	}
	for _, key := range []string{"state", "approval", "submittedBy", "decidedBy", "selfApproved", "email", "changeNote", "note",
		"createdBy", "approvedSurfaces", "decisionNote"} {
		if _, ok := d[key]; ok {
			t.Errorf("a workflow field went out: %s", key)
		}
	}
	for name, person := range e.people {
		if strings.Contains(string(raw), person.String()) {
			t.Errorf("the record names %s", name)
		}
	}
	if i := e.inscribedOf(id); i["state"] != news.InscribedLive || i["version"] != float64(1) || i["publishedSlug"] != slug ||
		i["failingSince"] != nil {
		t.Errorf("core's side %v", i)
	}
	if !slices.Contains(e.kinds(id), news.EventSynced) {
		t.Errorf("no synced row: %v", e.kinds(id))
	}
	if r := e.publish(0); r != (news.PublisherReport{}) {
		t.Errorf("nothing waits, yet %+v", r)
	}

	// A new version: written with the version core saw.
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"title":"Yapay zekâ atölyesi (güncel)","changeNote":"başlık"}`)
	e.mustAction("leader", id, "submit", "")
	if r := e.approve("yk", id, ""); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	e.publish(0)
	wantCalls(t, "an update", fake.takeCalls(), "PUT "+slug+" version=1")
	if rec := fake.record(slug); rec.version != 2 || rec.data["coreVersion"] != float64(2) || rec.data["title"] != "Yapay zekâ atölyesi (güncel)" {
		t.Errorf("updated %+v", rec)
	}

	// Unpublished: archived with the version; then approved again:
	// restored and written.
	e.mustAction("leader", id, "unpublish", `{"note":"geri çekildi"}`)
	if r := e.publish(0); r.Archived != 1 {
		t.Errorf("unpublish pass %+v", r)
	}
	wantCalls(t, "unpublish", fake.takeCalls(), "DELETE "+slug+" version=2")
	if rec := fake.record(slug); !rec.archived {
		t.Error("not archived in inscribed")
	}
	if i := e.inscribedOf(id); i["state"] != news.InscribedArchived {
		t.Errorf("core's side %v", i)
	}
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"summary":"Yeniden","changeNote":"yeniden yayın"}`)
	e.mustAction("leader", id, "submit", "")
	e.approve("yk", id, "")
	e.publish(0)
	wantCalls(t, "back", fake.takeCalls(), "POST "+slug+" restore version=2", "PUT "+slug+" version=2")
	if rec := fake.record(slug); rec.archived || rec.data["summary"] != "Yeniden" || rec.version != 3 {
		t.Errorf("back %+v", rec)
	}

	// A Team renamed (or anything else asking for a refresh) writes only
	// what changed: here nothing, so nothing is sent; a Season renamed
	// since changes the record.
	// Its job waits for the Team reads to forget the old name.
	ctx := context.Background()
	e.service(nil).TeamsChanged(ctx)
	if r := e.publish(0); r != (news.PublisherReport{}) {
		t.Errorf("a Team's job before its time %+v", r)
	}
	if r := e.publish(2 * time.Minute); r.Unchanged != 1 || r.Written != 0 {
		t.Errorf("an unchanged record %+v", r)
	}
	wantCalls(t, "unchanged", fake.takeCalls())
	if _, err := e.pool.Exec(ctx, `UPDATE seasons SET name = '2026-2027 Güz' WHERE id = $1`, e.season); err != nil {
		t.Fatal(err)
	}
	e.service(nil).TeamsChanged(ctx)
	e.publish(4 * time.Minute)
	wantCalls(t, "a renamed Season", fake.takeCalls(), "PUT "+slug+" version=3")
	if fake.record(slug).data["seasonName"] != "2026-2027 Güz" {
		t.Errorf("seasonName %v", fake.record(slug).data["seasonName"])
	}
}

// An answer lost: the write went through, the publisher tries again and
// finds the same data there (done, nothing written twice). A record
// someone else wrote (drift): core's data wins, written over it with the
// version read, and the record says so.
func TestNewsPublisherLostAnswerAndDrift(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	fake.set(func(f *fakeInscribed) { f.lose = 1 })
	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	if r := e.publish(0); r.Retried != 1 || r.Written != 0 {
		t.Fatalf("lost answer pass %+v", r)
	}
	j := lastJob(t, e.newsJobs(id))
	if j.state != news.JobPending || j.attempts != 1 || j.lastError != news.FailServer {
		t.Errorf("job after a lost answer %+v", j)
	}
	if i := e.inscribedOf(id); i["state"] != news.InscribedNone {
		t.Errorf("core thinks %v", i)
	}
	if r := e.publish(10 * time.Second); r != (news.PublisherReport{}) {
		t.Errorf("tried again before its time: %+v", r)
	}
	fake.takeCalls()
	if r := e.publish(2 * time.Minute); r.Written != 1 {
		t.Fatalf("retry %+v", r)
	}
	wantCalls(t, "the retry", fake.takeCalls(), "PUT "+slug+" version=-", "GET "+slug)
	if j := lastJob(t, e.newsJobs(id)); j.outcome != news.OutcomeLostResponse || fake.record(slug).version != 1 {
		t.Errorf("lost answer: %+v, version %d", j, fake.record(slug).version)
	}

	// Someone else writes the record; core narrows the News.
	fake.write(slug, func(d map[string]any) { d["title"] = "Başkası yazdı" })
	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site"]}`)
	r := e.publish(2 * time.Minute)
	if r.Drifts != 1 || r.Written != 1 {
		t.Fatalf("drift pass %+v", r)
	}
	wantCalls(t, "drift", fake.takeCalls(), "PUT "+slug+" version=1", "GET "+slug, "PUT "+slug+" version=2")
	if rec := fake.record(slug); rec.data["title"] != "Yapay zekâ atölyesi" || fmt.Sprint(rec.data["surfaces"]) != "[ana-site]" || rec.version != 3 {
		t.Errorf("core's data did not win: %+v", rec)
	}
	if !slices.Contains(e.kinds(id), news.EventSyncDrift) {
		t.Errorf("no drift row: %v", e.kinds(id))
	}
	// What was found is kept: its version and digest on the row, its data
	// with the job; YK is told.
	var foundVersion float64
	var overwritten string
	if err := e.pool.QueryRow(context.Background(), `SELECT (sync->>'foundVersion')::float8 FROM news_events
		WHERE news_id = $1 AND kind = 'sync_drift'`, id).Scan(&foundVersion); err != nil || foundVersion != 2 {
		t.Errorf("the drift row's found version %v %v", foundVersion, err)
	}
	if err := e.pool.QueryRow(context.Background(), `SELECT overwritten->>'title' FROM news_publications
		WHERE news_id = $1 AND outcome = 'drift'`, id).Scan(&overwritten); err != nil || overwritten != "Başkası yazdı" {
		t.Errorf("the job's overwritten record %q %v", overwritten, err)
	}
	if notes := newsNoticesOf(t, e, id); !slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(n, news.NoticeSyncDrift+"/approvers") }) {
		t.Errorf("YK not told of the drift: %v", notes)
	}
	if m := e.pub.Prometheus(); !strings.Contains(m, `skylab_news_publications_total{outcome="drift"} 1`) ||
		!strings.Contains(m, `skylab_news_publications_total{outcome="written"} 2`) {
		t.Errorf("metrics %s", m)
	}
}

// A record gone from inscribed (a backup restored) is written again and
// the record says so; an archived one is restored first; a token refused
// once is renewed; a refusal of the publisher (403) stops the job, marks
// the News failing and tells YK, and YK's re-apply takes its place.
func TestNewsPublisherRecreatesRestoresAndStops(t *testing.T) {
	t.Parallel()
	e, fake, tokens := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	e.publish(0)
	fake.takeCalls()

	fake.set(func(f *fakeInscribed) { delete(f.items, slug) })
	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site","uygulama"]}`)
	if r := e.publish(0); r.Recreated != 1 {
		t.Errorf("recreate pass %+v", r)
	}
	if rec := fake.record(slug); rec == nil || rec.version != 1 || !slices.Contains(e.kinds(id), news.EventSyncRecreated) {
		t.Errorf("recreated %+v %v", rec, e.kinds(id))
	}

	fake.set(func(f *fakeInscribed) { f.items[slug].archived = true })
	e.mustAction("leader", id, "restrict", `{"expiresAt":"`+at(newsNow.Add(240*time.Hour))+`"}`)
	fake.takeCalls()
	if r := e.publish(0); r.Written != 1 {
		t.Errorf("archived pass %+v", r)
	}
	wantCalls(t, "archived in inscribed", fake.takeCalls(), "PUT "+slug+" version=1", "POST "+slug+" restore version=1", "PUT "+slug+" version=1")
	if rec := fake.record(slug); rec.archived || rec.data["expiresAt"] == nil {
		t.Errorf("restored %+v", rec)
	}

	// A token inscribed refuses: renewed once.
	tokens.mu.Lock()
	tokens.current, tokens.next = "stale", "fresh"
	tokens.mu.Unlock()
	e.mustAction("leader", id, "restrict", `{"surfaces":["ana-site"]}`)
	if r := e.publish(0); r.Written != 1 || tokens.invalidated != 1 {
		t.Errorf("renewed token pass %+v, invalidated %d", r, tokens.invalidated)
	}

	// The publisher refused: the job stops.
	fake.set(func(f *fakeInscribed) { f.forbid = true })
	e.mustAction("leader", id, "unpublish", "")
	if r := e.publish(0); r.Stopped != 1 {
		t.Fatalf("forbidden pass %+v", r)
	}
	if j := lastJob(t, e.newsJobs(id)); j.state != news.JobStopped || j.lastError != news.FailForbidden {
		t.Errorf("stopped job %+v", j)
	}
	if i := e.inscribedOf(id); i["failingSince"] == nil {
		t.Errorf("not failing: %v", i)
	}
	if notes := newsNoticesOf(t, e, id); !slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(n, news.NoticeSyncFailing+"/approvers") }) {
		t.Errorf("YK not told: %v", notes)
	}
	if !slices.Contains(e.kinds(id), news.EventSyncStopped) {
		t.Errorf("no stopped row: %v", e.kinds(id))
	}
	if r := e.publish(3 * time.Hour); r != (news.PublisherReport{}) {
		t.Errorf("a stopped job ran again: %+v", r)
	}

	// Fixed; YK re-applies core's state.
	fake.set(func(f *fakeInscribed) { f.forbid = false })
	got := e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", `{"reapply":true}`)
	if got.status != 200 {
		t.Fatalf("re-apply: %d %s", got.status, got.body)
	}
	report := newsDoc(t, got)
	if report["reapplied"] != float64(1) || !strings.Contains(string(got.body), `"kind":"live_in_inscribed"`) {
		t.Errorf("report %s", got.body)
	}
	if r := e.publish(3 * time.Hour); r.Archived != 1 || r.Superseded != 1 {
		t.Errorf("re-applied pass %+v", r)
	}
	if rec := fake.record(slug); !rec.archived {
		t.Error("still live in inscribed")
	}
	if i := e.inscribedOf(id); i["failingSince"] != nil || i["state"] != news.InscribedArchived {
		t.Errorf("after the re-apply %v", i)
	}
	if !slices.Contains(e.kinds(id), news.EventReapplied) {
		t.Errorf("no re-applied row: %v", e.kinds(id))
	}
}

// A call that times out is tried again 1, 2, 5, … minutes later; after an
// hour of failures the News is failing and YK is told once; inscribed back,
// it goes out once. Two transitions before a pass: only the newest job
// runs (the record's state now), the older one is superseded: a News
// published and unpublished before inscribed ever had it costs no write.
func TestNewsPublisherTimeoutsAndOrder(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	fake.set(func(f *fakeInscribed) { f.hang = 10 * time.Second })
	id := e.livePublished(newsAirlab, fullHaber)
	if r := e.publish(0); r.Retried != 1 {
		t.Fatalf("timeout pass %+v", r)
	}
	j := lastJob(t, e.newsJobs(id))
	if j.lastError != news.FailTimeout || j.attempts != 1 {
		t.Errorf("job %+v", j)
	}
	first := j.nextAttempt
	e.publish(time.Minute + 30*time.Second)
	if j := lastJob(t, e.newsJobs(id)); j.attempts != 2 || j.nextAttempt.Sub(first) < 2*time.Minute {
		t.Errorf("second attempt %+v", j)
	}
	if i := e.inscribedOf(id); i["failingSince"] != nil {
		t.Errorf("failing after minutes: %v", i)
	}
	e.publish(65 * time.Minute)
	if i := e.inscribedOf(id); i["failingSince"] == nil {
		t.Errorf("not failing after an hour: %v", i)
	}
	e.publish(3 * time.Hour)
	if notes := newsNoticesOf(t, e, id); strings.Count(strings.Join(notes, ","), news.NoticeSyncFailing) != 1 {
		t.Errorf("YK told %v", notes)
	}
	fake.set(func(f *fakeInscribed) { f.hang = 0 })
	fake.takeCalls()
	if r := e.publish(6 * time.Hour); r.Written != 1 {
		t.Errorf("back pass %+v", r)
	}
	if i := e.inscribedOf(id); i["failingSince"] != nil || i["state"] != news.InscribedLive {
		t.Errorf("after %v", i)
	}

	// Published and unpublished before a pass.
	other := e.livePublished(newsAirlab, `{"kind":"haber","title":"Kısa ömür","summary":"s","body":"<p>b</p>"}`)
	e.mustAction("leader", other, "unpublish", "")
	fake.takeCalls()
	if r := e.publish(6 * time.Hour); r.Superseded != 1 || r.Unchanged != 1 || r.Written != 0 {
		t.Errorf("order pass %+v", r)
	}
	wantCalls(t, "never written", fake.takeCalls(), "GET "+e.slugOf(other))
	jobs := e.newsJobs(other)
	if len(jobs) != 2 || jobs[0].state != news.JobSuperseded || jobs[1].op != news.PublishArchive || jobs[1].state != news.JobDone {
		t.Errorf("jobs %+v", jobs)
	}
}

// inscribed down: the transitions go on (core's state is the truth), the
// jobs wait; back, they drain once and in order, two cores taking each
// News once.
func TestNewsPublisherDrainsAfterAnOutage(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	fake.set(func(f *fakeInscribed) { f.down = true })
	var ids []string
	for i := range 3 {
		ids = append(ids, e.livePublished(newsAirlab, fmt.Sprintf(`{"kind":"haber","title":"Haber %d","summary":"s","body":"<p>b</p>"}`, i)))
	}
	e.mustAction("leader", ids[0], "restrict", `{"surfaces":["ana-site"]}`)
	if r := e.publish(0); r.Retried != 3 {
		t.Fatalf("down pass %+v", r)
	}
	fake.set(func(f *fakeInscribed) { f.down = false })
	fake.takeCalls()
	e.clock.Lock()
	e.shift = 10 * time.Minute
	e.clock.Unlock()
	var wg sync.WaitGroup
	reports := make([]news.PublisherReport, 2)
	for i := range reports {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := e.service(nil).PublishPass(context.Background())
			if err != nil {
				t.Error(err)
			}
			reports[i] = r
		}()
	}
	wg.Wait()
	if reports[0].Written+reports[1].Written != 3 {
		t.Errorf("two cores wrote %+v %+v", reports[0], reports[1])
	}
	calls := fake.takeCalls()
	for _, id := range ids {
		if n := slices.Index(calls, "PUT "+e.slugOf(id)+" version=-"); n < 0 || strings.Count(strings.Join(calls, "\n"), "PUT "+e.slugOf(id)+" ") != 1 {
			t.Errorf("%s written %v", id, calls)
		}
	}
	if fmt.Sprint(fake.record(e.slugOf(ids[0])).data["surfaces"]) != "[ana-site]" {
		t.Errorf("the newest state did not go out: %v", fake.record(e.slugOf(ids[0])).data["surfaces"])
	}
}

// The consistency check (spec §9.1): inscribed's records against core's.
// A record core never wrote (published while no publisher ran) and one
// core would write otherwise now (a Season renamed) are mended at once;
// a record someone changed, one live that core took off, one gone and one
// core does not know are reported (ids and slugs, no person); YK's
// re-apply mends every one core knows; the unknown one stays. Only YK
// runs it; DK reads the report.
func TestNewsConsistencyCheck(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	body := func(title string) string {
		return `{"kind":"haber","title":"` + title + `","summary":"s","body":"<p>b</p>","seasonId":"` + e.season.String() + `"}`
	}
	synced := e.livePublished(newsAirlab, body("Eşit"))
	changed := e.livePublished(newsAirlab, body("Değişen"))
	gone := e.livePublished(newsAirlab, body("Kayıp"))
	off := e.livePublished(newsAirlab, body("Kaldırılan"))
	e.publish(0)
	// Published while no publisher ran: no job, never written.
	ctx := context.Background()
	unwritten := e.livePublished(newsAirlab, body("Yazılmamış"))
	if _, err := e.pool.Exec(ctx, `DELETE FROM news_publications WHERE news_id = $1`, unwritten); err != nil {
		t.Fatal(err)
	}
	fake.write(e.slugOf(changed), func(d map[string]any) { d["summary"] = "elle" })
	fake.set(func(f *fakeInscribed) { delete(f.items, e.slugOf(gone)) })
	e.mustAction("leader", off, "unpublish", "")
	if _, err := e.pool.Exec(ctx, `DELETE FROM news_publications WHERE news_id = $1 AND state = 'pending'`, off); err != nil {
		t.Fatal(err)
	}
	fake.set(func(f *fakeInscribed) {
		f.items["eski-elle-yazilmis"] = &fakeRecord{data: map[string]any{"title": "Elle", "body": "<p>x</p>"}, version: 4}
	})

	wantStatus(t, "a Leader", e.send("leader", fiber.MethodPost, "/v1/news/consistency-check", "").rawResponse, 403, news.CodeNotManager)
	wantStatus(t, "DK runs it", e.send("dkOnly", fiber.MethodPost, "/v1/news/consistency-check", "").rawResponse, 403, news.CodeNotManager)
	wantStatus(t, "no report yet", e.send("dkOnly", fiber.MethodGet, "/v1/news/consistency-check", "").rawResponse, 404, "")
	// A Season renamed: the records core wrote read otherwise now.
	if _, err := e.pool.Exec(ctx, `UPDATE seasons SET name = 'Yeni ad' WHERE id = $1`, e.season); err != nil {
		t.Fatal(err)
	}
	got := e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", "")
	if got.status != 200 {
		t.Fatalf("check: %d %s", got.status, got.body)
	}
	var report news.ConsistencyReport
	if err := json.Unmarshal(got.body, &report); err != nil {
		t.Fatal(err)
	}
	kinds := map[string][]string{}
	for _, d := range report.Differences {
		key := d.Slug
		if d.NewsID != nil {
			key = d.NewsID.String()
		}
		kinds[key] = append(kinds[key], d.Kind)
	}
	for id, want := range map[string]string{
		synced: news.DiffStale, unwritten: news.DiffNotWritten, changed: news.DiffData + "," + news.DiffForeignWrite,
		gone: news.DiffMissing, off: news.DiffLiveThere, "eski-elle-yazilmis": news.DiffUnknown,
	} {
		got := kinds[id]
		slices.Sort(got)
		if strings.Join(got, ",") != want {
			t.Errorf("%s: %v, want %s", id, kinds[id], want)
		}
	}
	if report.Refreshed != 2 || report.Reapplied != 0 || report.Counts["checked"] != 5 || report.Counts["live"] != 4 {
		t.Errorf("report %s", got.body)
	}
	for name, person := range e.people {
		if strings.Contains(string(got.body), person.String()) {
			t.Errorf("the report names %s", name)
		}
	}
	if last := e.send("dkOnly", fiber.MethodGet, "/v1/news/consistency-check", ""); last.status != 200 ||
		!strings.Contains(string(last.body), report.ID.String()) {
		t.Errorf("DK reads the report: %d %s", last.status, last.body)
	}
	// The mended ones go out; then YK re-applies the rest.
	if r := e.publish(0); r.Written != 2 {
		t.Errorf("mending pass %+v", r)
	}
	got = e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", `{"reapply":true}`)
	if err := json.Unmarshal(got.body, &report); err != nil || report.Reapplied != 3 {
		t.Fatalf("re-apply %d %s", got.status, got.body)
	}
	e.publish(0)
	got = e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", "")
	if err := json.Unmarshal(got.body, &report); err != nil || len(report.Differences) != 1 || report.Differences[0].Kind != news.DiffUnknown {
		t.Errorf("after the re-apply %s", got.body)
	}
	if fake.record("eski-elle-yazilmis") == nil || fake.record("eski-elle-yazilmis").archived {
		t.Error("core took off a record it does not know")
	}
	if fake.record(e.slugOf(changed)).data["summary"] != "s" || fake.record(e.slugOf(off)) == nil || !fake.record(e.slugOf(off)).archived {
		t.Errorf("core's state did not win")
	}

	// A record changed by hand while core's is the same: the re-apply
	// writes it whatever core last wrote.
	fake.write(e.slugOf(synced), func(d map[string]any) { d["summary"] = "yine elle" })
	got = e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", `{"reapply":true}`)
	if err := json.Unmarshal(got.body, &report); err != nil || report.Reapplied != 1 {
		t.Fatalf("second re-apply %d %s", got.status, got.body)
	}
	if r := e.publish(0); r.Written != 1 || fake.record(e.slugOf(synced)).data["summary"] != "s" {
		t.Errorf("re-applied over a hand's write: %+v %v", r, fake.record(e.slugOf(synced)).data["summary"])
	}

	// A record brought back by hand after core took it off: the re-apply
	// takes it off again, though core last left it archived.
	fake.set(func(f *fakeInscribed) {
		r := f.items[e.slugOf(off)]
		r.archived = false
		r.version++
	})
	got = e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", `{"reapply":true}`)
	if err := json.Unmarshal(got.body, &report); err != nil || report.Reapplied != 1 || !strings.Contains(string(got.body), `"kind":"live_in_inscribed"`) {
		t.Fatalf("third re-apply %d %s", got.status, got.body)
	}
	if r := e.publish(0); r.Archived != 1 || !fake.record(e.slugOf(off)).archived {
		t.Errorf("brought back by hand, re-applied: %+v, archived %v", r, fake.record(e.slugOf(off)).archived)
	}

	// inscribed down: the check says so (503 with what it had).
	fake.set(func(f *fakeInscribed) { f.down = true })
	wantStatus(t, "inscribed down", e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", "").rawResponse, 503,
		news.CodeInscribedUnavailable)
}

// The night's check runs once a night after its hour, whichever core
// starts it first.
func TestNewsNightlyCheckRunsOnce(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	ctx := context.Background()
	e.clock.Lock()
	e.shift = -8 * time.Hour // 04:00 in Istanbul
	e.clock.Unlock()
	if _, ran, err := e.service(nil).NightlyCheck(ctx); err != nil || ran {
		t.Fatalf("before its hour: %v %v", ran, err)
	}
	e.clock.Lock()
	e.shift = 0 // 12:00 in Istanbul
	e.clock.Unlock()
	var wg sync.WaitGroup
	var mu sync.Mutex
	runs := 0
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ran, err := e.service(nil).NightlyCheck(ctx)
			if err != nil {
				t.Error(err)
			}
			if ran {
				mu.Lock()
				runs++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if runs != 1 {
		t.Errorf("%d nightly runs", runs)
	}
}

// A file still being scanned when the version goes out is left out and
// looked for again: written once clean; a file the scan rejects is never
// written. Images go by their page-size address.
func TestNewsPublisherMedia(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	ctx := context.Background()
	clean := e.file("leader", "program.pdf", pdfFile(1000))
	infected := e.file("leader", "virus.pdf", append(pdfFile(1000), clamd.EICAR()...))
	photo := e.image("leader")
	if clean.status != 201 || infected.status != 201 {
		t.Fatalf("files %v %v", clean, infected)
	}
	id := e.livePublished(newsAirlab, `{"kind":"haber","title":"Ekli","summary":"s","body":"<p>b</p>",
		"cover":{"mediaId":"`+photo.ID+`","alt":"Takım"},
		"attachments":[{"mediaId":"`+clean.body["id"].(string)+`","label":"Program"},{"mediaId":"`+infected.body["id"].(string)+`","label":"Kötü"}]}`)
	slug := e.slugOf(id)
	e.publish(0)
	rec := fake.record(slug)
	if rec == nil || rec.data["attachments"] != nil || !strings.HasPrefix(fmt.Sprint(rec.data["heroImage"]), newsCDN) || rec.data["heroAlt"] != "Takım" {
		t.Fatalf("while scanning %+v", rec)
	}
	if j := lastJob(t, e.newsJobs(id)); j.reason != news.ReasonMediaReady || j.state != news.JobPending {
		t.Errorf("no follow-up: %+v", j)
	}
	if report, err := e.scans.Pass(ctx, func(err error) { t.Error(err) }); err != nil || report.Rejected != 1 {
		t.Fatalf("scan %+v %v", report, err)
	}
	if r := e.publish(5 * time.Minute); r.Written != 1 {
		t.Errorf("after the scan %+v", r)
	}
	rec = fake.record(slug)
	files, _ := rec.data["attachments"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["label"] != "Program" || files[0].(map[string]any)["type"] != "application/pdf" {
		t.Errorf("attachments %v", rec.data["attachments"])
	}
	if j := lastJob(t, e.newsJobs(id)); j.state != news.JobDone {
		t.Errorf("a follow-up after every scan ended: %+v", j)
	}
}

// The scheduler's pass that failed for one record still says what it did
// for the others.
func TestNewsSchedulerLogsWhatAFailedPassDid(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	var ids []string
	for i, h := range []int{1, 2} {
		id, _ := e.mustCreate("leader", newsAirlab, fmt.Sprintf(`{"kind":"haber","title":"Sıra %d","summary":"s","body":"<p>b</p>"}`, i))
		e.mustAction("leader", id, "submit", "")
		e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(time.Duration(h)*time.Hour))+`"`)
		ids = append(ids, id)
	}
	e.outbox.mu.Lock()
	e.outbox.failFor = ids[0]
	e.outbox.mu.Unlock()
	e.clock.Lock()
	e.shift = 3 * time.Hour
	e.clock.Unlock()
	var mu sync.Mutex
	var lines []string
	svc := e.serviceLogging(func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := svc.RunScheduler(ctx)
	deadline := time.Now().Add(20 * time.Second)
	for {
		mu.Lock()
		joined := strings.Join(lines, "\n")
		mu.Unlock()
		if strings.Contains(joined, "1 published") && strings.Contains(joined, "1 failed") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lines %q", joined)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
}

// A record restored and then not written (the PUT refused, timed out) is
// archived again at once: readers never get the old data back (ticket
// 10's review). The next attempt restores and writes it.
func TestNewsPublisherArchivesAgainWhenTheWriteFails(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	e.publish(0)
	e.mustAction("leader", id, "unpublish", "")
	e.publish(0)
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"summary":"Yeniden","changeNote":"yeniden yayın"}`)
	e.mustAction("leader", id, "submit", "")
	e.approve("yk", id, "")
	fake.takeCalls()
	fake.set(func(f *fakeInscribed) { f.refuse = 1 })
	if r := e.publish(0); r.Retried != 1 {
		t.Fatalf("refused pass %+v", r)
	}
	wantCalls(t, "restored, refused, archived again", fake.takeCalls(),
		"POST "+slug+" restore version=1", "PUT "+slug+" version=1", "DELETE "+slug+" version=1")
	if rec := fake.record(slug); !rec.archived || rec.data["summary"] != "Kısa özet" {
		t.Errorf("the old record is back: %+v", rec)
	}
	if r := e.publish(2 * time.Minute); r.Written != 1 {
		t.Errorf("the retry %+v", r)
	}
	if rec := fake.record(slug); rec.archived || rec.data["summary"] != "Yeniden" {
		t.Errorf("after the retry %+v", rec)
	}
}

// A record core never wrote that holds the slug (another's, live or
// archived) is never overwritten, restored or taken off: the job stops and
// a person looks.
func TestNewsPublisherNeverTakesAnotherRecord(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	for _, archived := range []bool{false, true} {
		id, _ := e.mustCreate("leader", newsAirlab, fmt.Sprintf(`{"kind":"haber","title":"Yabancı kayıt %t","summary":"s","body":"<p>b</p>"}`, archived))
		e.mustAction("leader", id, "submit", "")
		e.approve("yk", id, "")
		slug := e.slugOf(id)
		fake.set(func(f *fakeInscribed) {
			f.items[slug] = &fakeRecord{data: map[string]any{"title": "Elle", "body": "<p>x</p>"}, version: 3, archived: archived}
		})
		fake.takeCalls()
		if r := e.publish(0); r.Stopped != 1 || r.Written != 0 {
			t.Fatalf("archived %t: %+v", archived, r)
		}
		rec := fake.record(slug)
		if rec.version != 3 || rec.archived != archived || rec.data["title"] != "Elle" {
			t.Errorf("archived %t: another's record touched: %+v", archived, rec)
		}
		if j := lastJob(t, e.newsJobs(id)); j.state != news.JobStopped || j.lastError != news.FailTaken {
			t.Errorf("archived %t: job %+v", archived, j)
		}
		for _, call := range fake.takeCalls() {
			if strings.HasPrefix(call, "POST") || strings.HasPrefix(call, "DELETE") || strings.HasSuffix(call, "version=3") {
				t.Errorf("archived %t: %s", archived, call)
			}
		}
	}
}

// YK's re-apply is kept when a newer job takes its place before it runs:
// core's record is written whatever core last wrote. A write whose answer
// was lost in a job a newer one superseded is core's own, not drift.
func TestNewsPublisherKeepsAReapplyAndWhatItTried(t *testing.T) {
	t.Parallel()
	e, fake, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	slug := e.slugOf(id)
	e.publish(0)
	fake.write(slug, func(d map[string]any) { d["summary"] = "elle" })
	if got := e.send("yk", fiber.MethodPost, "/v1/news/consistency-check", `{"reapply":true}`); got.status != 200 {
		t.Fatalf("re-apply %d %s", got.status, got.body)
	}
	e.service(nil).TeamsChanged(context.Background())
	if r := e.publish(2 * time.Minute); r.Superseded != 1 || r.Written != 1 || r.Drifts != 1 {
		t.Errorf("the re-apply lost: %+v", r)
	}
	if fake.record(slug).data["summary"] != "Kısa özet" {
		t.Errorf("summary %v", fake.record(slug).data["summary"])
	}

	// An answer lost, then a newer change before the retry.
	other := e.livePublished(newsAirlab, `{"kind":"haber","title":"Kayıp yanıt","summary":"s","body":"<p>b</p>"}`)
	fake.set(func(f *fakeInscribed) { f.lose = 1 })
	if r := e.publish(2 * time.Minute); r.Retried != 1 {
		t.Fatalf("lost pass %+v", r)
	}
	e.mustAction("leader", other, "restrict", `{"surfaces":["ana-site"]}`)
	if r := e.publish(2 * time.Minute); r.Written != 1 || r.Drifts != 0 || r.Superseded != 1 {
		t.Errorf("own write taken for drift: %+v", r)
	}
	if fmt.Sprint(fake.record(e.slugOf(other)).data["surfaces"]) != "[ana-site]" {
		t.Errorf("surfaces %v", fake.record(e.slugOf(other)).data["surfaces"])
	}
}
