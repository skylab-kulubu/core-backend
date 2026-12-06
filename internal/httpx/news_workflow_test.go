package httpx_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/clamd"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// newsOutbox records the publisher's jobs (ticket 10's Outbox) and checks,
// in the job's own transaction, that the version may go out.
type newsOutbox struct {
	mu   sync.Mutex
	jobs []news.Publication
	// failFor fails every job of this News (the scheduler's isolation).
	failFor string
}

func (o *newsOutbox) Enqueue(ctx context.Context, tx pgx.Tx, job news.Publication) error {
	o.mu.Lock()
	fail := o.failFor != "" && o.failFor == job.NewsID.String()
	o.mu.Unlock()
	if fail {
		return fmt.Errorf("the outbox refuses %s", job.NewsID)
	}
	if job.VersionID != nil {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT news_version_publishable($1)`, *job.VersionID).Scan(&ok); err != nil {
			return err
		}
		if !ok && job.Op == news.PublishUpsert {
			return fmt.Errorf("a job for a version that may not go out: %+v", job)
		}
	}
	// core's own outbox too: the database checks the job (ticket 10's
	// guard) and the publisher takes it.
	if err := (news.PostgresOutbox{}).Enqueue(ctx, tx, job); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.jobs = append(o.jobs, job)
	return nil
}

func (o *newsOutbox) of(id string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, j := range o.jobs {
		if j.NewsID.String() == id {
			out = append(out, j.Op+":"+j.Reason)
		}
	}
	return out
}

// A News ready to submit: a title, a summary, a body.
const fullHaber = `{"kind":"haber","title":"Yapay zekâ atölyesi","summary":"Kısa özet","body":"<p>Gövde metni</p>"}`

func (e *newsEnv) action(as, id, action, body string) newsResponse {
	e.t.Helper()
	return e.send(as, fiber.MethodPost, "/v1/news/"+id+"/"+action, body)
}

func (e *newsEnv) actionIfMatch(as, id, action, body string) newsResponse {
	e.t.Helper()
	etag := e.send("yk", fiber.MethodGet, "/v1/news/"+id, "").etag
	return e.sendToken(e.token(as), fiber.MethodPost, "/v1/news/"+id+"/"+action, body, map[string]string{"If-Match": etag})
}

func (e *newsEnv) doc(id string) map[string]any {
	e.t.Helper()
	r := e.send("yk", fiber.MethodGet, "/v1/news/"+id, "")
	if r.status != 200 {
		e.t.Fatalf("read %s: %d %s", id, r.status, r.body)
	}
	return newsDoc(e.t, r)
}

// pending is the id of the version waiting.
func (e *newsEnv) pending(id string) string {
	e.t.Helper()
	p, ok := e.doc(id)["pending"].(map[string]any)
	if !ok {
		e.t.Fatalf("no version waits in %s", id)
	}
	return p["id"].(string)
}

func (e *newsEnv) mustAction(as, id, action, body string) map[string]any {
	e.t.Helper()
	var r newsResponse
	if action == "submit" {
		r = e.actionIfMatch(as, id, action, body)
	} else {
		r = e.action(as, id, action, body)
	}
	if r.status != 200 {
		e.t.Fatalf("%s %s: %d %s", as, action, r.status, r.body)
	}
	return newsDoc(e.t, r)
}

func (e *newsEnv) approve(as, id, extra string) newsResponse {
	e.t.Helper()
	return e.action(as, id, "approve", `{"versionId":"`+e.pending(id)+`"`+extra+`}`)
}

// livePublished creates, submits and approves a News of team as YK: live.
func (e *newsEnv) livePublished(team, body string) string {
	e.t.Helper()
	id, _ := e.mustCreate("leader", team, body)
	e.mustAction("leader", id, "submit", "")
	if r := e.approve("yk", id, ""); r.status != 200 {
		e.t.Fatalf("approve: %d %s", r.status, r.body)
	}
	return id
}

func (e *newsEnv) kinds(id string) []string {
	e.t.Helper()
	var out []string
	for _, r := range newsEventsOf(e.t, e.pool, id) {
		out = append(out, r.kind)
	}
	return out
}

func at(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// The member → Leader → YK chain (spec §7.1, ADR 0099 karar 6–7): with
// the Team's setting open, a member's version waits for the Leader (not in
// YK's queue; YK's approval is 409); the Leader forwards it; YK narrows the
// surfaces and approves; it goes live, its slug fixed. Every step is an
// audit row with its basis and the Team it was done for, and the notices
// are queued for the right people.
func TestNewsMemberLeaderYKChain(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	wantStatus(t, "open the setting", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	id, _ := e.mustCreate("member", newsAirlab, fullHaber)
	v := e.mustAction("member", id, "submit", `{"note":"lütfen bakın"}`)
	if v["pendingState"] != news.StateLeaderReview || v["state"] != news.StateLeaderReview {
		t.Fatalf("after the member's submission: %v %v", v["state"], v["pendingState"])
	}
	version := e.pending(id)
	wantStatus(t, "YK approves before the Leader", e.approve("yk", id, "").rawResponse, 409, news.CodeNotPending)
	queue := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news?view=queue", ""))
	if len(queue["items"].([]any)) != 0 {
		t.Errorf("YK's queue holds a member's version before the Leader: %v", queue["items"])
	}
	review := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news?view=review", ""))
	if items := review["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Errorf("the Leader's review queue: %v", items)
	}
	// The member, a Sub-team's Leader and another Team's Leader do not
	// forward; the coordinator does.
	for _, c := range []struct {
		as     string
		status int
		code   string
	}{{"member", 403, news.CodeNotReviewer}, {"webLeader", 404, ""}, {"dkOnly", 403, news.CodeNotReviewer}} {
		wantStatus(t, c.as+" forwards", e.action(c.as, id, "review/forward", `{"versionId":"`+version+`"}`).rawResponse, c.status, c.code)
	}
	wantStatus(t, "a stale version", e.action("coord", id, "review/forward", `{"versionId":"`+uuid.NewString()+`"}`).rawResponse,
		409, news.CodeVersionChanged)
	e.mustAction("coord", id, "review/forward", `{"versionId":"`+version+`","note":"uygun"}`)
	if got := e.doc(id)["pendingState"]; got != news.StateInReview {
		t.Fatalf("forwarded: %v", got)
	}
	queue = newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news?view=queue", ""))
	if len(queue["items"].([]any)) != 1 {
		t.Errorf("YK's queue after the Leader: %v", queue["items"])
	}
	wantStatus(t, "YK adds a surface", e.approve("yk", id, `,"surfaces":["ana-site","skydays"]`).rawResponse, 422, news.CodeSurfaceNotAllowed)
	got := newsDoc(t, e.approve("yk", id, `,"surfaces":["ana-site"],"note":"tamam"`))
	if got["publication"] != news.PublicationLive || got["slug"] != "yapay-zeka-atolyesi" {
		t.Fatalf("approved: publication %v slug %v", got["publication"], got["slug"])
	}
	live := got["live"].(map[string]any)
	if live["approval"] != news.ApprovalApproved || live["selfApproved"] != false || fmt.Sprint(live["approvedSurfaces"]) != "[ana-site]" {
		t.Errorf("the live version %v", live)
	}
	preview := newsDoc(t, e.send("member", fiber.MethodGet, "/v1/news/"+id+"/preview?version=live", ""))
	if s := preview["surfaces"].([]any); len(s) != 1 || s[0].(map[string]any)["key"] != "ana-site" {
		t.Errorf("the preview shows what YK kept: %v", s)
	}
	rows := newsEventsOf(t, e.pool, id)
	want := []string{news.EventCreated, news.EventSubmitted, news.EventForwarded, news.EventApproved, news.EventPublished}
	if len(rows) != len(want) {
		t.Fatalf("audit rows %+v", rows)
	}
	for i, r := range rows {
		if r.kind != want[i] || r.owner != e.ids[newsAirlab] {
			t.Errorf("row %d: %+v, want %s", i, r, want[i])
		}
	}
	if rows[1].basis != news.BasisMember || rows[1].via != e.ids[newsAirlab] || rows[1].actor != e.people["member"].String() {
		t.Errorf("the submission's row %+v", rows[1])
	}
	if rows[2].basis != news.BasisLeader || rows[2].via != e.ids[newsAirlab] || rows[2].actor != e.people["coord"].String() {
		t.Errorf("the forward's row %+v", rows[2])
	}
	if rows[3].basis != news.BasisApprover || rows[3].via != "" || rows[3].actor != e.people["yk"].String() {
		t.Errorf("the approval's row %+v", rows[3])
	}
	if got := e.outbox.of(id); fmt.Sprint(got) != "[upsert:published]" {
		t.Errorf("publisher's jobs %v", got)
	}
	notices := newsNoticesOf(t, e, id)
	wantNotices := []string{
		"review_requested/leaders/" + e.ids[newsAirlab], "approval_requested/approvers",
		"decided/person/" + e.people["member"].String() + "/forwarded",
		"decided/person/" + e.people["member"].String() + "/approved", "published/person/" + e.people["member"].String(),
	}
	if fmt.Sprint(notices) != fmt.Sprint(wantNotices) {
		t.Errorf("notices %v\nwant %v", notices, wantNotices)
	}
	events := newsDoc(t, e.send("member", fiber.MethodGet, "/v1/news/"+id+"/events", ""))
	items := events["items"].([]any)
	if len(items) != 5 {
		t.Errorf("GET events %v", items)
	}
	for _, item := range items {
		if row := item.(map[string]any); row["kind"] == news.EventApproved && row["emailDecision"] != news.EmailDecisionNone {
			t.Errorf("the approval's e-mail decision %v", row)
		}
	}
	wantStatus(t, "an outsider reads the events", e.send("webLeader", fiber.MethodGet, "/v1/news/"+id+"/events", "").rawResponse, 404, "")
	wantStatus(t, "DK reads the events", e.send("dkOnly", fiber.MethodGet, "/v1/news/"+id+"/events", "").rawResponse, 200, "")
}

// newsNoticesOf lists a News's notices: kind/audience/team-or-person
// (/decision).
func newsNoticesOf(t *testing.T, e *newsEnv, id string) []string {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT kind, audience, COALESCE(team_group_id::text, ''),
		COALESCE(person_id::text, ''), COALESCE(decision, '') FROM news_notices WHERE news_id = $1 ORDER BY created_at, kind`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind, audience, team, person, decision string
		if err := rows.Scan(&kind, &audience, &team, &person, &decision); err != nil {
			t.Fatal(err)
		}
		s := kind + "/" + audience
		for _, part := range []string{team, person, decision} {
			if part != "" {
				s += "/" + part
			}
		}
		out = append(out, s)
	}
	return out
}

// The Team's setting closed again: a member's draft is no longer submitted
// (403); what already waits for the Leader stays, and the Leader decides.
func TestNewsMemberSubmissionClosed(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	waiting, _ := e.mustCreate("member", newsAirlab, fullHaber)
	e.mustAction("member", waiting, "submit", "")
	draft, _ := e.mustCreate("member", newsAirlab, fullHaber)
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"leaders"}`)
	wantStatus(t, "the member submits", e.actionIfMatch("member", draft, "submit", "").rawResponse, 403, news.CodeMemberAuthoringOff)
	e.mustAction("leader", waiting, "review/forward", `{"versionId":"`+e.pending(waiting)+`"}`)
	// Its submitter still takes it back.
	e.mustAction("member", waiting, "withdraw", "")
	if d := e.doc(waiting); d["pending"] != nil || d["draft"] == nil {
		t.Errorf("withdrawn: pending %v draft %v", d["pending"], d["draft"])
	}
}

// YK approves its own submission (Yusuf S2): the version and its audit row
// say selfApproved. A Leader's, YK's, ADMIN's submission goes to YK at
// once; a DK member who leads the Team submits as its Leader but does not
// approve (ADR-0077 karar 7).
func TestNewsSelfApprovalAndDirectSubmission(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	for _, as := range []string{"leader", "yk", "admin", "dk"} {
		id, _ := e.mustCreate(as, newsAirlab, fullHaber)
		if got := e.mustAction(as, id, "submit", "")["pendingState"]; got != news.StateInReview {
			t.Errorf("%s's submission: %v", as, got)
		}
		if as == "dk" {
			wantStatus(t, "DK approves", e.approve("dk", id, "").rawResponse, 403, news.CodeNotApprover)
		}
	}
	id, _ := e.mustCreate("yk", "", fullHaber)
	e.mustAction("yk", id, "submit", "")
	got := newsDoc(t, e.approve("yk", id, ""))
	if got["live"].(map[string]any)["selfApproved"] != true {
		t.Errorf("self approval: %v", got["live"])
	}
	var self bool
	if err := e.pool.QueryRow(context.Background(), `SELECT self_approved FROM news_events WHERE news_id = $1 AND kind = 'approved'`, id).
		Scan(&self); err != nil || !self {
		t.Errorf("the audit row: %v %v", self, err)
	}
	// Its own decision tells nobody: no decided notice to itself.
	for _, n := range newsNoticesOf(t, e, id) {
		if strings.HasPrefix(n, "decided/") || strings.HasPrefix(n, "published/") {
			t.Errorf("a notice to the approver itself: %s", n)
		}
	}
	// ADMIN approves another's.
	other, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", other, "submit", "")
	if got := newsDoc(t, e.approve("admin", other, ""))["live"].(map[string]any); got["selfApproved"] != false {
		t.Errorf("ADMIN's approval %v", got)
	}
}

// Every transition refuses DK as DK (403; DK reads the News), an outsider
// (404), a service account and a caller without a token; a member does
// not decide.
func TestNewsTransitionsRefused(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	live := e.livePublished(newsAirlab, fullHaber)
	waiting, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", waiting, "submit", "")
	version := e.pending(waiting)
	decision := `{"versionId":"` + version + `","note":"neden"}`
	for _, c := range []struct{ id, action, body, code string }{
		{waiting, "withdraw", "", news.CodeNotWithdrawable}, {waiting, "approve", decision, news.CodeNotApprover},
		{waiting, "return", decision, news.CodeNotApprover}, {waiting, "reject", decision, news.CodeNotApprover},
		{waiting, "review/forward", decision, news.CodeNotReviewer}, {waiting, "review/return", decision, news.CodeNotReviewer},
		{waiting, "review/reject", decision, news.CodeNotReviewer}, {live, "restrict", `{"endFeatured":true}`, news.CodeRestrictNotAllowed},
		{live, "unpublish", "", news.CodeRestrictNotAllowed}, {live, "archive", "", news.CodeArchiveNotAllowed},
		{live, "unarchive", "", news.CodeArchiveNotAllowed},
	} {
		wantStatus(t, "DK "+c.action, e.action("dkOnly", c.id, c.action, c.body).rawResponse, 403, c.code)
		wantStatus(t, "an outsider "+c.action, e.action("webLeader", c.id, c.action, c.body).rawResponse, 404, "")
		wantStatus(t, "a service "+c.action, e.action("service", c.id, c.action, c.body).rawResponse, 404, "")
		wantStatus(t, "no token "+c.action, e.action("", c.id, c.action, c.body).rawResponse, 401, "")
	}
	wantStatus(t, "DK submits", e.actionIfMatch("dkOnly", live, "submit", "").rawResponse, 403, news.CodeNotWritable)
	wantStatus(t, "a Leader approves", e.action("leader", waiting, "approve", decision).rawResponse, 403, news.CodeNotApprover)
	wantStatus(t, "a Leader returns as YK", e.action("leader", waiting, "return", decision).rawResponse, 403, news.CodeNotApprover)
	wantStatus(t, "a Leader archives", e.action("leader", live, "archive", "").rawResponse, 403, news.CodeArchiveNotAllowed)
	wantStatus(t, "submit without If-Match", e.action("leader", live, "submit", "").rawResponse, 428, news.CodeIfMatchRequired)
	wantStatus(t, "submit a stale revision", e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+live+"/submit", "",
		map[string]string{"If-Match": `"1"`}).rawResponse, 412, news.CodeVersionConflict)
	wantStatus(t, "submit with no draft", e.actionIfMatch("leader", live, "submit", "").rawResponse, 409, news.CodeNoDraft)
	wantStatus(t, "an unknown field", e.action("yk", waiting, "approve", `{"versionId":"`+version+`","x":1}`).rawResponse, 400, "invalid_body")
	// Nothing changed: no row beyond the ones written.
	if got := e.kinds(waiting); fmt.Sprint(got) != "[created submitted]" {
		t.Errorf("refusals wrote rows: %v", got)
	}
}

// Two YK approvals of one version at once: one 200, the other 409 (the
// record is locked and decided once).
func TestNewsConcurrentApprovals(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id, "submit", "")
	body := `{"versionId":"` + e.pending(id) + `"}`
	results := make(chan newsResponse, 2)
	var wg sync.WaitGroup
	for _, as := range []string{"yk", "admin"} {
		wg.Add(1)
		go func(as string) {
			defer wg.Done()
			results <- e.action(as, id, "approve", body)
		}(as)
	}
	wg.Wait()
	close(results)
	statuses := map[int]int{}
	for r := range results {
		statuses[r.status]++
		if r.status == 409 {
			wantStatus(t, "the second approval", r.rawResponse, 409, news.CodeNotPending)
		}
	}
	if statuses[200] != 1 || statuses[409] != 1 {
		t.Errorf("statuses %v", statuses)
	}
	if got := e.kinds(id); fmt.Sprint(got) != "[created submitted approved published]" {
		t.Errorf("rows %v", got)
	}
}

// Returning and rejecting need a note; the version comes back as the
// draft with its note on the News (lastDecided); the author edits and
// submits again. The Leader returns and rejects a member's version the
// same way.
func TestNewsReturnRejectWithdraw(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id, "submit", "")
	version := e.pending(id)
	wantStatus(t, "return without a note", e.action("yk", id, "return", `{"versionId":"`+version+`"}`).rawResponse, 422, news.CodeNoteRequired)
	e.mustAction("yk", id, "return", `{"versionId":"`+version+`","note":"başlığı kısalt"}`)
	d := e.doc(id)
	last, _ := d["lastDecided"].(map[string]any)
	if d["state"] != news.StateDraft || d["pending"] != nil || last["state"] != news.StateReturned || last["decisionNote"] != "başlığı kısalt" {
		t.Fatalf("returned: state %v last %v", d["state"], last)
	}
	if d["draft"].(map[string]any)["title"] != "Yapay zekâ atölyesi" {
		t.Errorf("the draft lost the text: %v", d["draft"])
	}
	e.mustAction("leader", id, "submit", "")
	e.mustAction("yk", id, "reject", `{"versionId":"`+e.pending(id)+`","note":"uygun değil"}`)
	if last := e.doc(id)["lastDecided"].(map[string]any); last["state"] != news.StateRejected {
		t.Errorf("rejected: %v", last)
	}
	// The Leader's own decisions on a member's version.
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	m, _ := e.mustCreate("member", newsAirlab, fullHaber)
	e.mustAction("member", m, "submit", "")
	wantStatus(t, "the Leader returns without a note", e.action("leader", m, "review/return", `{"versionId":"`+e.pending(m)+`"}`).rawResponse,
		422, news.CodeNoteRequired)
	e.mustAction("leader", m, "review/return", `{"versionId":"`+e.pending(m)+`","note":"görsel ekle"}`)
	e.mustAction("member", m, "submit", "")
	e.mustAction("leader", m, "review/reject", `{"versionId":"`+e.pending(m)+`","note":"hayır"}`)
	if got := e.kinds(m); fmt.Sprint(got) != "[created submitted leader_returned submitted leader_rejected]" {
		t.Errorf("rows %v", got)
	}
	// Another's version: only its submitter or the Team's Leaders take it
	// back.
	e.mustAction("member", m, "submit", "")
	wantStatus(t, "the coordinator withdraws", e.action("coord", m, "withdraw", "").rawResponse, 200, "")
	e.mustAction("member", m, "submit", "")
	wantStatus(t, "a Sub-team's Leader withdraws", e.action("cvLeader", m, "withdraw", "").rawResponse, 404, "")
	wantStatus(t, "withdraw twice", e.action("member", m, "withdraw", "").rawResponse, 200, "")
	wantStatus(t, "nothing waits", e.action("member", m, "withdraw", "").rawResponse, 409, news.CodeNotPending)
	// A submission is complete: a summary, a body, a cover's alt.
	bare, _ := e.mustCreate("leader", newsAirlab, haber)
	wantStatus(t, "no summary", e.actionIfMatch("leader", bare, "submit", "").rawResponse, 422, news.CodeIncomplete)
}

// A change to the live News (spec §7.3, ADR 0099 karar 8): what only
// narrows (a surface off, the e-mail withdrawn, the featuring ended) goes
// live at once without YK; anything else goes to YK while the live
// version stays. A change needs a change note; a change that is no change
// is refused.
func TestNewsRestrictiveAndExpansiveChanges(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	first := e.doc(id)["live"].(map[string]any)["id"]
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "an edit of the live News", e.patch("leader", id, etag, `{"surfaces":["ana-site","uygulama"]}`).rawResponse, 200, "")
	wantStatus(t, "no change note", e.actionIfMatch("leader", id, "submit", "").rawResponse, 422, news.CodeChangeNoteRequired)
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"changeNote":"artlab'dan çıkarıldı"}`)
	got := e.mustAction("leader", id, "submit", "")
	live := got["live"].(map[string]any)
	if got["pending"] != nil || live["approval"] != news.ApprovalRestricted || live["id"] == first ||
		fmt.Sprint(live["approvedSurfaces"]) != "[ana-site uygulama]" || live["restrictedFromVersionId"] != first {
		t.Fatalf("a restrictive change: pending %v live %v", got["pending"], live)
	}
	// A new title goes to YK; the live version stays.
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"title":"Yeni başlık","changeNote":"başlık"}`)
	got = e.mustAction("leader", id, "submit", "")
	if got["pendingState"] != news.StateInReview || got["live"].(map[string]any)["title"] != "Yapay zekâ atölyesi" || got["publication"] != news.PublicationLive {
		t.Fatalf("an expansive change: %v %v", got["pendingState"], got["live"])
	}
	// The same as live: no change.
	e.mustAction("leader", id, "withdraw", "")
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"title":"Yapay zekâ atölyesi"}`)
	wantStatus(t, "no change", e.actionIfMatch("leader", id, "submit", "").rawResponse, 409, news.CodeNoChange)
	// /restrict: those who restrict; only narrowing.
	wantStatus(t, "restrict to no surface", e.action("leader", id, "restrict", `{"surfaces":[]}`).rawResponse, 422, news.CodeSurfaceNotAllowed)
	wantStatus(t, "restrict to a new surface", e.action("leader", id, "restrict", `{"surfaces":["ana-site","artlab"]}`).rawResponse,
		422, news.CodeNotRestrictive)
	wantStatus(t, "restrict nothing", e.action("leader", id, "restrict", `{"endFeatured":true}`).rawResponse, 409, news.CodeNoChange)
	got = newsDoc(t, e.action("leader", id, "restrict", `{"surfaces":["ana-site"],"note":"uygulamadan çek"}`))
	if s := got["live"].(map[string]any)["approvedSurfaces"]; fmt.Sprint(s) != "[ana-site]" {
		t.Errorf("restricted: %v", s)
	}
	if got := e.kinds(id); fmt.Sprint(got) != "[created submitted approved published restricted submitted withdrawn restricted]" {
		t.Errorf("rows %v", got)
	}
	if got := e.outbox.of(id); fmt.Sprint(got) != "[upsert:published upsert:restricted upsert:restricted]" {
		t.Errorf("jobs %v", got)
	}
	// A member author does not restrict (spec §6.1).
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	wantStatus(t, "a member restricts", e.action("member", id, "restrict", `{"surfaces":["ana-site"]}`).rawResponse, 404, "")
	// YK's restriction digest waits for the morning.
	if n := newsNoticesOf(t, e, id); !strings.Contains(fmt.Sprint(n), "restricted/approvers/restricted") {
		t.Errorf("notices %v", n)
	}
}

// Unpublishing (spec §7.2) is the Team's Leaders' and YK's, without
// approval; archiving YK's from any state; a News archived is read but not
// edited; unarchived, a published News comes back unpublished.
func TestNewsUnpublishAndArchive(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	got := e.mustAction("coord", id, "unpublish", `{"note":"hata var"}`)
	if got["publication"] != news.PublicationUnpublished {
		t.Fatalf("unpublished: %v", got["publication"])
	}
	wantStatus(t, "twice", e.action("leader", id, "unpublish", "").rawResponse, 409, news.CodeNotPublished)
	// Bringing it back is a submission and YK's approval.
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"changeNote":"düzeltildi"}`)
	e.mustAction("leader", id, "submit", "")
	if got := newsDoc(t, e.approve("yk", id, "")); got["publication"] != news.PublicationLive {
		t.Fatalf("republished: %v", got["publication"])
	}
	got = e.mustAction("yk", id, "archive", `{"note":"eski"}`)
	if got["publication"] != news.PublicationArchived {
		t.Fatalf("archived: %v", got["publication"])
	}
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	wantStatus(t, "edit the archived", e.patch("leader", id, etag, `{"title":"x"}`).rawResponse, 409, news.CodeArchived)
	wantStatus(t, "archive twice", e.action("yk", id, "archive", "").rawResponse, 409, news.CodeArchived)
	got = e.mustAction("admin", id, "unarchive", "")
	if got["publication"] != news.PublicationUnpublished {
		t.Errorf("unarchived: %v", got["publication"])
	}
	wantStatus(t, "unarchive twice", e.action("yk", id, "unarchive", "").rawResponse, 409, news.CodeNotArchived)
	if got := e.outbox.of(id); fmt.Sprint(got) != "[upsert:published archive:unpublished upsert:published archive:archived]" {
		t.Errorf("jobs %v", got)
	}
	// Archiving a News waiting for YK gives the version back as the draft.
	waiting, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", waiting, "submit", "")
	got = e.mustAction("yk", waiting, "archive", "")
	if got["pending"] != nil || got["draft"] == nil {
		t.Errorf("archived while waiting: %v %v", got["pending"], got["draft"])
	}
}

// YK's terms (spec §7.2): a later time waits approved ("scheduled") and the
// scheduler puts it live then, never before; an approved version waiting
// for its time is dropped by a newer submission; a time beyond 90 days, a
// featuring beyond 30 days and an e-mail YK adds are refused; at most five
// News are featured at once.
func TestNewsApprovalTerms(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id, "submit", "")
	wantStatus(t, "100 days ahead", e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(100*24*time.Hour))+`"`).rawResponse,
		422, news.CodeScheduleInvalid)
	wantStatus(t, "featured 40 days", e.approve("yk", id, `,"featuredUntil":"`+at(newsNow.Add(40*24*time.Hour))+`"`).rawResponse,
		422, news.CodeScheduleInvalid)
	wantStatus(t, "an e-mail not asked", e.approve("yk", id, `,"email":{"approved":true}`).rawResponse, 422, news.CodeEmailNotRequested)
	later := newsNow.Add(2 * time.Hour)
	got := newsDoc(t, e.approve("yk", id, `,"publishAt":"`+at(later)+`"`))
	if got["publication"] != news.PublicationScheduled || got["pendingState"] != news.StateApproved || got["slug"] == nil {
		t.Fatalf("scheduled: %v %v %v", got["publication"], got["pendingState"], got["slug"])
	}
	if jobs := e.outbox.of(id); len(jobs) != 0 {
		t.Fatalf("a job before the time: %v", jobs)
	}
	// A newer submission drops the approval.
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"summary":"Yeni özet"}`)
	e.mustAction("leader", id, "submit", "")
	if got := e.kinds(id); fmt.Sprint(got) != "[created submitted approved approval_dropped submitted]" {
		t.Errorf("rows %v", got)
	}
	e.approve("yk", id, `,"publishAt":"`+at(later)+`"`)
	e.pass(time.Hour)
	if e.doc(id)["publication"] != news.PublicationScheduled {
		t.Fatal("published before its time")
	}
	e.pass(2*time.Hour + time.Minute)
	if d := e.doc(id); d["publication"] != news.PublicationLive {
		t.Fatalf("at its time: %v", d["publication"])
	}
	if got := e.outbox.of(id); fmt.Sprint(got) != "[upsert:published]" {
		t.Errorf("jobs %v", got)
	}

	// At most five featured at once.
	for i := 0; i < 6; i++ {
		f, _ := e.mustCreate("yk", "", fullHaber)
		e.mustAction("yk", f, "submit", "")
		r := e.approve("yk", f, `,"featuredUntil":"`+at(newsNow.Add(10*24*time.Hour))+`"`)
		if i < 5 {
			wantStatus(t, fmt.Sprintf("featured %d", i+1), r.rawResponse, 200, "")
		} else {
			wantStatus(t, "the sixth featured", r.rawResponse, 409, news.CodeFeaturedLimit)
		}
	}
}

// pass runs the scheduler once with the clock moved ahead by shift.
func (e *newsEnv) pass(shift time.Duration) news.SchedulerReport {
	e.t.Helper()
	e.clock.Lock()
	e.shift = shift
	e.clock.Unlock()
	report, err := e.service(nil).Pass(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return report
}

// service is another core on the same database (a second replica), with
// the env's clock and outbox.
func (e *newsEnv) service(notifier news.Notifier) *news.Service {
	e.t.Helper()
	return e.serviceIn(news.ModeOn, notifier)
}

func (e *newsEnv) serviceIn(mode news.Mode, notifier news.Notifier) *news.Service {
	e.t.Helper()
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		e.t.Fatal(err)
	}
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	store := news.NewPostgresStore(e.pool)
	logf := e.t.Logf
	if e.logf != nil {
		logf = e.logf
	}
	svc, err := news.NewService(news.Options{Mode: mode, Store: store,
		Dir: newsDirectory{e.delegation, &e.down}, Authz: authz.NewAuthorizer(policy), Events: event.NewPostgresStore(e.pool),
		Seasons: season.NewPostgresStore(e.pool), Surfaces: surfaces, Outbox: &e.outbox, Notifier: notifier, Logf: logf, Now: e.now,
		Media:     news.MediaLookup{Media: e.mediaStore, Linked: store, Addresses: media.Addresses{Base: newsCDN}},
		Inscribed: e.inscribed})
	if err != nil {
		e.t.Fatal(err)
	}
	return svc
}

// The scheduler's other sweeps: a version whose time passed while it
// waited stays waiting (never out without YK), and goes live at once when
// approved, its submitter told it was late; a published News past its end
// leaves the surfaces (an archive job); its featuring ends (an upsert); a
// version waiting 48 hours is reminded once and after seven days goes back
// to its author.
func TestNewsSchedulerSweeps(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	soon := newsNow.Add(time.Hour)
	late, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"Geç","summary":"s","body":"<p>b</p>","publishAt":"`+at(soon)+`"}`)
	e.mustAction("leader", late, "submit", "")
	e.pass(3 * time.Hour)
	if d := e.doc(late); d["pendingState"] != news.StateInReview || d["live"] != nil {
		t.Fatalf("out without YK: %v %v", d["pendingState"], d["live"])
	}
	if d := newsDoc(t, e.approve("yk", late, "")); d["publication"] != news.PublicationLive {
		t.Fatalf("approved late: %v", d["publication"])
	}
	var lateFlag bool
	if err := e.pool.QueryRow(context.Background(), `SELECT late FROM news_notices WHERE news_id = $1 AND kind = 'decided'`, late).Scan(&lateFlag); err != nil || !lateFlag {
		t.Errorf("the late notice: %v %v", lateFlag, err)
	}

	end := newsNow.Add(30 * time.Hour)
	duyuru, _ := e.mustCreate("yk", "", `{"kind":"duyuru","title":"Duyuru","summary":"s","body":"<p>b</p>","expiresAt":"`+at(end)+`"}`)
	e.mustAction("yk", duyuru, "submit", "")
	e.approve("yk", duyuru, `,"featuredUntil":"`+at(newsNow.Add(20*time.Hour))+`"`)
	waiting, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", waiting, "submit", "")

	e.pass(21 * time.Hour)
	if got := e.outbox.of(duyuru); fmt.Sprint(got) != "[upsert:published upsert:featured_ended]" {
		t.Errorf("featuring's end: %v", got)
	}
	e.pass(31 * time.Hour)
	if d := e.doc(duyuru); d["publication"] != news.PublicationExpired {
		t.Errorf("past its end: %v", d["publication"])
	}
	if got := e.outbox.of(duyuru); fmt.Sprint(got) != "[upsert:published upsert:featured_ended archive:expired]" {
		t.Errorf("end: %v", got)
	}
	e.pass(50 * time.Hour)
	e.pass(51 * time.Hour)
	reminders := 0
	for _, n := range newsNoticesOf(t, e, waiting) {
		if strings.HasPrefix(n, "reminder/") {
			reminders++
		}
	}
	if reminders != 1 {
		t.Errorf("reminders %d", reminders)
	}
	e.pass(8 * 24 * time.Hour)
	d := e.doc(waiting)
	if d["pending"] != nil || d["draft"] == nil || d["lastDecided"].(map[string]any)["state"] != news.StateDropped {
		t.Errorf("dropped: %v %v", d["pending"], d["lastDecided"])
	}
	if got := e.kinds(waiting); fmt.Sprint(got) != "[created submitted dropped]" {
		t.Errorf("rows %v", got)
	}
}

// Two cores run the scheduler at once: each due record is taken by one,
// so a version goes live once (one audit row, one job).
func TestNewsSchedulerTwoCores(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	var ids []string
	for i := 0; i < 4; i++ {
		id, _ := e.mustCreate("yk", "", fmt.Sprintf(`{"kind":"haber","title":"Haber %d","summary":"s","body":"<p>b</p>"}`, i))
		e.mustAction("yk", id, "submit", "")
		e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(time.Hour))+`"`)
		ids = append(ids, id)
	}
	e.clock.Lock()
	e.shift = 2 * time.Hour
	e.clock.Unlock()
	a, b := e.service(nil), e.service(nil)
	var wg sync.WaitGroup
	reports := make([]news.SchedulerReport, 2)
	for i, svc := range []*news.Service{a, b} {
		wg.Add(1)
		go func(i int, svc *news.Service) {
			defer wg.Done()
			r, err := svc.Pass(context.Background())
			if err != nil {
				t.Error(err)
			}
			reports[i] = r
		}(i, svc)
	}
	wg.Wait()
	if reports[0].Published+reports[1].Published != 4 {
		t.Errorf("published %d + %d", reports[0].Published, reports[1].Published)
	}
	for _, id := range ids {
		if got := e.outbox.of(id); fmt.Sprint(got) != "[upsert:published]" {
			t.Errorf("%s jobs %v", id, got)
		}
		n := 0
		for _, k := range e.kinds(id) {
			if k == news.EventPublished {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s published %d times", id, n)
		}
	}
}

// fakeNotifier records the batches Notify was given.
type fakeNotifier struct {
	mu      sync.Mutex
	batches []news.NoticeBatch
	fail    bool
}

func (f *fakeNotifier) NewsNotice(_ context.Context, _ string, b news.NoticeBatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return fmt.Errorf("notify down")
	}
	f.batches = append(f.batches, b)
	return nil
}

// The notices (spec §7.5): YK's queue notice waits 15 minutes and goes as
// one for every version that came meanwhile; the submitter's go at once;
// without Notify (before ticket 13) they are logged and counted unsent; a
// refusal is tried again.
func TestNewsNotices(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	for i := 0; i < 3; i++ {
		id, _ := e.mustCreate("leader", newsAirlab, fmt.Sprintf(`{"kind":"haber","title":"N %d","summary":"s","body":"<p>b</p>"}`, i))
		e.mustAction("leader", id, "submit", "")
	}
	notifier := &fakeNotifier{}
	svc := e.service(notifier)
	if r, err := svc.Pass(context.Background()); err != nil || r.NoticesSent != 0 {
		t.Fatalf("before 15 minutes: %+v %v", r, err)
	}
	e.clock.Lock()
	e.shift = 16 * time.Minute
	e.clock.Unlock()
	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(notifier.batches) != 1 || notifier.batches[0].Template != "news.approval-requested" || len(notifier.batches[0].Items) != 3 ||
		notifier.batches[0].Audience != news.AudienceApprovers {
		t.Fatalf("batches %+v", notifier.batches)
	}
	// Without Notify: unsent, counted.
	id, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id, "submit", "")
	e.clock.Lock()
	e.shift = 40 * time.Minute
	e.clock.Unlock()
	off := e.service(nil)
	if r, err := off.Pass(context.Background()); err != nil || r.NoticesUnsent != 1 {
		t.Fatalf("unsent: %+v %v", r, err)
	}
	if m := off.Prometheus(); !strings.Contains(m, `skylab_news_notices_total{kind="approval_requested",outcome="unsent"} 1`) {
		t.Errorf("metrics %s", m)
	}
	// A refusal waits and is tried again.
	failing := &fakeNotifier{fail: true}
	id2, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.mustAction("leader", id2, "submit", "")
	e.clock.Lock()
	e.shift = time.Hour
	e.clock.Unlock()
	if r, _ := e.service(failing).Pass(context.Background()); r.NoticesRetried != 1 {
		t.Errorf("retried %+v", r)
	}
	var attempts int
	if err := e.pool.QueryRow(context.Background(), `SELECT attempts FROM news_notices WHERE news_id = $1`, id2).Scan(&attempts); err != nil || attempts != 1 {
		t.Errorf("attempts %d %v", attempts, err)
	}
}

// Two first approvals of the same title at once: the slug's unique index
// refuses one, which takes the next (-2).
func TestNewsSlugCollision(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	var ids []string
	for i := 0; i < 2; i++ {
		id, _ := e.mustCreate("yk", "", fullHaber)
		e.mustAction("yk", id, "submit", "")
		ids = append(ids, id)
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if r := e.approve("yk", id, ""); r.status != 200 {
				t.Errorf("approve %s: %d %s", id, r.status, r.body)
			}
		}(id)
	}
	wg.Wait()
	slugs := map[string]bool{}
	for _, id := range ids {
		slugs[fmt.Sprint(e.doc(id)["slug"])] = true
	}
	if !slugs["yapay-zeka-atolyesi"] || !slugs["yapay-zeka-atolyesi-2"] {
		t.Errorf("slugs %v", slugs)
	}
}

// The history (spec §10.2): every version, one version with its terms, the
// difference between two with its classification, and a version restored
// as the draft (it goes to approval again).
func TestNewsHistory(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"title":"İkinci başlık","changeNote":"başlık"}`)
	e.mustAction("leader", id, "submit", "")
	e.approve("yk", id, "")
	// An edit of the published News keeps its date: no "late" notice.
	var late int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM news_notices WHERE news_id = $1 AND late`, id).Scan(&late); err != nil || late != 0 {
		t.Errorf("late notices %d %v", late, err)
	}
	list := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/versions", ""))["items"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["state"] != news.StateLive || list[1].(map[string]any)["state"] != news.StateSuperseded {
		t.Fatalf("versions %v", list)
	}
	one := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/versions/1", ""))
	if one["title"] != "Yapay zekâ atölyesi" || one["terms"] == nil {
		t.Errorf("version 1 %v", one)
	}
	wantStatus(t, "no version 9", e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/versions/9", "").rawResponse, 404, news.CodeVersionNotFound)
	diff := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/diff?from=1&to=2", ""))
	changes := diff["changes"].([]any)
	fields := []string{}
	for _, c := range changes {
		fields = append(fields, c.(map[string]any)["field"].(string))
	}
	if fmt.Sprint(fields) != "[title changeNote]" || fmt.Sprint(diff["classification"].(map[string]any)["expansive"]) != "[title]" {
		t.Errorf("diff %v %v", fields, diff["classification"])
	}
	wantStatus(t, "a bad diff", e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/diff?from=x&to=2", "").rawResponse, 400, "invalid_query")
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	r := e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+id+"/versions/1/restore", "", map[string]string{"If-Match": etag})
	if r.status != 200 {
		t.Fatalf("restore: %d %s", r.status, r.body)
	}
	if d := draftOf(t, r); d["title"] != "Yapay zekâ atölyesi" || d["number"].(float64) != 3 {
		t.Errorf("restored draft %v", d)
	}
	wantStatus(t, "restore without If-Match", e.action("leader", id, "versions/1/restore", "").rawResponse, 428, news.CodeIfMatchRequired)
	wantStatus(t, "DK restores", e.sendToken(e.token("dkOnly"), fiber.MethodPost, "/v1/news/"+id+"/versions/1/restore", "",
		map[string]string{"If-Match": e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag}).rawResponse, 403, news.CodeNotWritable)
	if got := e.kinds(id); got[len(got)-1] != news.EventVersionRestored {
		t.Errorf("rows %v", got)
	}
}

// nameIn is the displayName people gives person ("" when none).
func nameIn(doc map[string]any, person uuid.UUID) string {
	people, _ := doc["people"].(map[string]any)
	p, _ := people[person.String()].(map[string]any)
	name, _ := p["displayName"].(string)
	return name
}

// The names the panel shows (bilet 15): a list's item carries the version
// waiting (who submitted it, which Leader forwarded it, what it asks for)
// and where the News stands with its readers; the list, the News, a
// transition's answer, its versions and its audit rows name their people
// by core's names, an account being erased as "Silinmiş kullanıcı", and
// no one core has no row of.
func TestNewsPeopleAndPendingSummary(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	member, coord, yk := e.people["member"], e.people["coord"], e.people["yk"]
	wantStatus(t, "open the setting", e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`).rawResponse, 200, "")
	id, _ := e.mustCreate("member", newsAirlab, fullHaber)
	etag := e.send("member", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("member", id, etag, `{"changeNote":"ilk sürüm"}`)
	submitted := e.mustAction("member", id, "submit", "")
	if nameIn(submitted, member) != "member K" {
		t.Fatalf("the submission's people %v", submitted["people"])
	}
	forwarded := e.mustAction("coord", id, "review/forward", `{"versionId":"`+e.pending(id)+`"}`)
	if nameIn(forwarded, coord) != "coord K" || nameIn(forwarded, member) != "member K" {
		t.Fatalf("the forward's people %v", forwarded["people"])
	}

	queue := newsDoc(t, e.send("yk", fiber.MethodGet, "/v1/news?view=queue", ""))
	items := queue["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("YK's queue %v", items)
	}
	item := items[0].(map[string]any)
	pending, ok := item["pending"].(map[string]any)
	if !ok || item["publication"] != news.PublicationNone {
		t.Fatalf("the queue's item %v", item)
	}
	if pending["state"] != news.StateInReview || pending["number"].(float64) != 1 || pending["title"] != "Yapay zekâ atölyesi" ||
		pending["changeNote"] != "ilk sürüm" || pending["emailRequested"] != false || pending["submittedBy"] != member.String() ||
		pending["leaderReviewedBy"] != coord.String() || pending["submittedAt"] == nil || pending["leaderReviewedAt"] == nil ||
		len(pending["surfaces"].([]any)) == 0 {
		t.Fatalf("pending %v", pending)
	}
	if people := queue["people"].(map[string]any); len(people) != 2 || nameIn(queue, member) != "member K" ||
		nameIn(queue, coord) != "coord K" {
		t.Fatalf("the queue's people %v", queue["people"])
	}

	if r := e.approve("yk", id, ""); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	mine := newsDoc(t, e.send("member", fiber.MethodGet, "/v1/news?view=mine", ""))
	item = mine["items"].([]any)[0].(map[string]any)
	if item["publication"] != news.PublicationLive || item["pending"] != nil || nameIn(mine, member) != "member K" {
		t.Fatalf("the member's list %v %v", item, mine["people"])
	}

	// The member's account is being erased: every answer names them
	// "Silinmiş kullanıcı" now.
	if _, err := user.NewPostgresStore(e.pool).RequestDeletion(context.Background(), member, nil); err != nil {
		t.Fatal(err)
	}
	doc := e.doc(id)
	if nameIn(doc, member) != user.DeletedDisplayName || nameIn(doc, coord) != "coord K" || nameIn(doc, yk) != "yk K" {
		t.Fatalf("the News's people %v", doc["people"])
	}
	versions := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/versions", ""))
	if nameIn(versions, member) != user.DeletedDisplayName || nameIn(versions, coord) != "coord K" || nameIn(versions, yk) != "yk K" {
		t.Fatalf("the versions' people %v", versions["people"])
	}
	events := newsDoc(t, e.send("leader", fiber.MethodGet, "/v1/news/"+id+"/events", ""))
	people := events["people"].(map[string]any)
	if len(people) != 3 || nameIn(events, member) != user.DeletedDisplayName || nameIn(events, coord) != "coord K" ||
		nameIn(events, yk) != "yk K" {
		t.Fatalf("the events' people %v", people)
	}
	// A list without anyone in it still answers people as {}.
	empty := newsDoc(t, e.send("outsider", fiber.MethodGet, "/v1/news?view=mine", ""))
	if p, ok := empty["people"].(map[string]any); !ok || len(p) != 0 {
		t.Fatalf("an empty page's people %v", empty["people"])
	}
}

// NEWS_WORKFLOW off serves none of the workflow's routes.
func TestNewsWorkflowOff(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOff)
	id := uuid.NewString()
	for _, action := range []string{"submit", "withdraw", "review/forward", "review/return", "review/reject", "approve", "return",
		"reject", "restrict", "unpublish", "archive", "unarchive", "versions/1/restore", "media/" + uuid.NewString() + "/remove"} {
		wantStatus(t, action, e.action("yk", id, action, `{}`).rawResponse, 404, "")
	}
	for _, path := range []string{"/versions", "/versions/1", "/diff?from=1&to=2", "/events"} {
		wantStatus(t, path, e.send("yk", fiber.MethodGet, "/v1/news/"+id+path, "").rawResponse, 404, "")
	}
	for _, path := range []string{"/v1/news/featured", "/v1/news/surfaces"} {
		wantStatus(t, path, e.send("yk", fiber.MethodGet, path, "").rawResponse, 404, "")
	}
	off := e.serviceIn(news.ModeOff, nil)
	if r, err := off.Pass(context.Background()); err != nil || r != (news.SchedulerReport{}) || off.Prometheus() != "" {
		t.Errorf("the scheduler: %+v %v", r, err)
	}
}

// A narrowing of the live News drops the approval waiting for its time
// (spec §7.4): the photo taken off does not come back at that time without
// YK.
func TestNewsRestrictDropsScheduledApproval(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+id, "").etag
	e.patch("leader", id, etag, `{"title":"Yeni başlık","changeNote":"başlık"}`)
	e.mustAction("leader", id, "submit", "")
	if r := e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(3*time.Hour))+`"`); r.status != 200 {
		t.Fatalf("scheduled: %d %s", r.status, r.body)
	}
	got := newsDoc(t, e.action("leader", id, "restrict", `{"surfaces":["ana-site"]}`))
	if got["pending"] != nil || got["live"].(map[string]any)["title"] != "Yapay zekâ atölyesi" {
		t.Fatalf("after the narrowing: pending %v live %v", got["pending"], got["live"])
	}
	if kinds := e.kinds(id); !strings.Contains(fmt.Sprint(kinds), "approval_dropped") {
		t.Errorf("rows %v", kinds)
	}
	e.pass(4 * time.Hour)
	if live := e.doc(id)["live"].(map[string]any); live["title"] != "Yapay zekâ atölyesi" || fmt.Sprint(live["approvedSurfaces"]) != "[ana-site]" {
		t.Errorf("the dropped approval came out: %v", live)
	}
}

// A record whose step fails is passed over: the next one goes out, the
// notices still go, the pass says what failed; the next pass takes it
// again.
func TestNewsSchedulerIsolatesFailures(t *testing.T) {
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
	report, err := e.service(nil).Pass(context.Background())
	if err == nil || report.Failed != 1 || report.Published != 1 || report.NoticesUnsent == 0 {
		t.Fatalf("report %+v, err %v", report, err)
	}
	if e.doc(ids[0])["publication"] != news.PublicationScheduled || e.doc(ids[1])["publication"] != news.PublicationLive {
		t.Errorf("publications %v %v", e.doc(ids[0])["publication"], e.doc(ids[1])["publication"])
	}
	e.outbox.mu.Lock()
	e.outbox.failFor = ""
	e.outbox.mu.Unlock()
	if report, err := e.service(nil).Pass(context.Background()); err != nil || report.Published != 1 {
		t.Errorf("the next pass %+v %v", report, err)
	}
}

// A version's Media through the workflow (ticket 11's check): a file the
// scan rejects after the version was submitted does not break the
// transitions that give the version back (the copy leaves it out); a
// draft naming a rejected file is not submitted; a Leader restores a
// member's version with the member's photo (another version of the News
// links it).
func TestNewsWorkflowMedia(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	ctx := context.Background()
	infected := e.file("leader", "virus.pdf", append(pdfFile(1000), clamd.EICAR()...))
	later := e.file("leader", "ikinci.pdf", append(pdfFile(1200), clamd.EICAR()...))
	if infected.status != 201 || later.status != 201 {
		t.Fatalf("files %v %v", infected, later)
	}
	withFile := func(fileID string) string {
		return `{"kind":"haber","title":"Ekli","summary":"s","body":"<p>b</p>","attachments":[{"mediaId":"` + fileID + `","label":"Ek"}]}`
	}
	id, _ := e.mustCreate("leader", newsAirlab, withFile(infected.body["id"].(string)))
	e.mustAction("leader", id, "submit", "")
	draftOnly, _ := e.mustCreate("leader", newsAirlab, withFile(later.body["id"].(string)))
	if report, err := e.scans.Pass(ctx, func(err error) { t.Error(err) }); err != nil || report.Rejected != 2 {
		t.Fatalf("scan %+v %v", report, err)
	}
	got := e.action("yk", id, "return", `{"versionId":"`+e.pending(id)+`","note":"dosya virüslü"}`)
	if got.status != 200 {
		t.Fatalf("return after the scan rejected the file: %d %s", got.status, got.body)
	}
	if d := draftOf(t, got); len(d["attachments"].([]any)) != 0 || d["title"] != "Ekli" {
		t.Errorf("the draft back %v", d)
	}
	// The file left out is told (ticket 10, from 09's review): a warning on
	// the answer and an audit row naming it.
	if w, _ := newsDoc(t, got)["warnings"].([]any); len(w) != 1 || w[0].(map[string]any)["code"] != news.WarnMediaLeftOut ||
		w[0].(map[string]any)["count"] != float64(1) {
		t.Errorf("warnings %v", newsDoc(t, got)["warnings"])
	}
	if !strings.Contains(strings.Join(e.kinds(id), ","), news.EventMediaLeftOut) {
		t.Errorf("no media_left_out row: %v", e.kinds(id))
	}
	var leftOut string
	if err := e.pool.QueryRow(ctx, `SELECT note FROM news_events WHERE news_id = $1 AND kind = 'media_left_out'`, id).Scan(&leftOut); err != nil ||
		!strings.Contains(leftOut, infected.body["id"].(string)) {
		t.Errorf("the row's note %q %v", leftOut, err)
	}
	e.mustAction("leader", id, "submit", "")
	wantStatus(t, "a draft naming a rejected file", e.actionIfMatch("leader", draftOnly, "submit", "").rawResponse, 422, news.CodeMediaRejected)

	// A member's photo, restored by the Leader.
	e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`)
	photo := e.image("member")
	m, _ := e.mustCreate("member", newsAirlab, `{"kind":"haber","title":"Üye","summary":"s","body":"<p>b</p>",
		"cover":{"mediaId":"`+photo.ID+`","alt":"Takım"}}`)
	e.mustAction("member", m, "submit", "")
	e.mustAction("leader", m, "review/return", `{"versionId":"`+e.pending(m)+`","note":"başlık"}`)
	etag := e.send("leader", fiber.MethodGet, "/v1/news/"+m, "").etag
	e.patch("leader", m, etag, `{"cover":null}`)
	etag = e.send("leader", fiber.MethodGet, "/v1/news/"+m, "").etag
	r := e.sendToken(e.token("leader"), fiber.MethodPost, "/v1/news/"+m+"/versions/1/restore", "", map[string]string{"If-Match": etag})
	if r.status != 200 {
		t.Fatalf("the Leader restores the member's version: %d %s", r.status, r.body)
	}
	if cover, _ := draftOf(t, r)["cover"].(map[string]any); cover == nil || cover["mediaId"] != photo.ID {
		t.Errorf("restored cover %v", draftOf(t, r)["cover"])
	}
}
