package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// newsTotals is SkyNotify's answer about every News, and which it was asked.
type newsTotals struct {
	answer mail.NewsSendTotals
	refuse error
	asked  []string
}

func (f *newsTotals) NewsSendTotals(_ context.Context, slug string) (mail.NewsSendTotals, error) {
	f.asked = append(f.asked, slug)
	return f.answer, f.refuse
}

// measure reads what is due, the clock moved ahead by shift, and answers
// which News were asked about.
func (e *newsEnv) measure(totals *newsTotals, shift time.Duration) []string {
	e.t.Helper()
	e.at(shift)
	totals.asked = nil
	svc, m := e.service(nil), e.mail()
	m.Totals = totals
	svc.SendMailWith(m)
	report, err := svc.MeasurePass(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	read, unanswered := len(totals.asked), false
	if totals.refuse != nil {
		read, unanswered = 0, len(totals.asked) > 0
	}
	if report.Read != read || (report.Unanswered != "") != unanswered {
		e.t.Fatalf("asked about %v: %+v", totals.asked, report)
	}
	return totals.asked
}

// emailOf is the News's email section, as YK reads it.
func (e *newsEnv) emailOf(id string) map[string]any {
	e.t.Helper()
	r := e.send("yk", fiber.MethodGet, "/v1/news/"+id+"/measures", "")
	if r.status != 200 {
		e.t.Fatalf("measures: %d %s", r.status, r.body)
	}
	email, _ := newsDoc(e.t, r)["email"].(map[string]any)
	return email
}

// measured keeps the counts for a News as if SkyNotify had answered.
func (e *newsEnv) measured(id string, sends int) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO news_mail_totals (news_id, sends, recipients, sent, read_at, next_read_at)
		VALUES ($1, $2, $2, $2, $3, $3)`, id, sends, newsNow); err != nil {
		e.t.Fatal(err)
	}
}

func count(n int64) *int64 { return &n }

// A published News is read hourly for two days, then daily for a year; one
// the sites do not have is not asked about. Published again, it is read
// hourly again, and so it is while a mail of it is on its way or its opens
// and clicks are counted, however late the mail was sent.
func TestNewsMeasuresPace(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	e.mustCreate("leader", newsAirlab, fullHaber)
	totals := &newsTotals{answer: mail.NewsSendTotals{Settled: true}}
	if asked := e.measure(totals, 0); len(asked) != 0 {
		t.Fatalf("asked about %v, which inscribed does not have", asked)
	}
	e.publish(0)
	slug := e.slugOf(id)
	const hour, day = time.Hour, 24 * time.Hour
	expect := func(shift time.Duration, due bool) {
		t.Helper()
		var want []string
		if due {
			want = []string{slug}
		}
		if asked := e.measure(totals, shift); !slices.Equal(asked, want) {
			t.Fatalf("after %s: asked about %v, want %v", shift, asked, want)
		}
	}
	for _, step := range []struct {
		shift time.Duration
		due   bool
	}{
		{0, true}, {30 * time.Minute, false}, {2 * hour, true}, {2*hour + 30*time.Minute, false}, {47 * hour, true},
		{49 * hour, true}, {51 * hour, false}, {72 * hour, false}, {74 * hour, true}, {10 * day, true}, {10*day + 2*hour, false},
	} {
		expect(step.shift, step.due)
	}

	if r := e.draftAsks("leader", id, `"title":"Yeni başlık","changeNote":"başlık"`); r.status != 200 {
		t.Fatalf("draft: %d %s", r.status, r.body)
	}
	e.mustAction("leader", id, "submit", "")
	e.approved(id)
	e.publish(10*day + 3*hour)
	expect(10*day+3*hour, true)
	expect(10*day+3*hour+30*time.Minute, false)
	expect(10*day+5*hour, true)

	expect(200*day, true)
	expect(200*day+2*hour, false)
	totals.answer = mail.NewsSendTotals{Sends: 1, Recipients: 40}
	expect(201*day+hour, true)
	counted := func(until time.Duration) mail.NewsSendTotals {
		at := newsNow.Add(until)
		return mail.NewsSendTotals{Sends: 1, Recipients: 40, Sent: 40, Tracked: count(40), Openers: count(9), Clickers: count(3), Settled: true, TrackingOpenUntil: &at}
	}
	totals.answer = counted(291 * day)
	expect(201*day+3*hour, true)
	expect(201*day+3*hour+30*time.Minute, false)
	expect(201*day+5*hour, true)
	expect(290*day, true)
	expect(290*day+2*hour, true)
	totals.answer = mail.NewsSendTotals{Sends: 1, Recipients: 40, Sent: 40, Settled: true}
	expect(291*day+hour, true)
	expect(291*day+3*hour, false)

	// A year after the publication only a mail still counted is read.
	totals.answer = counted(380 * day)
	expect(374*day, true)
	expect(376*day, true)
	expect(376*day+2*hour, true)
	expect(381*day, false)
}

// The counts stay as they were while SkyNotify does not answer, and what the
// tracked recipients did stays once it no longer knows. Of fewer than ten
// tracked nothing is kept.
func TestNewsMeasuresKept(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	e.publish(0)
	const day = 24 * time.Hour
	totals := &newsTotals{refuse: &mail.NewsSendError{SendError: mail.SendError{Status: 405}}}
	shift := time.Duration(0)
	// next asks again, a day later each time.
	next := func(answer mail.NewsSendTotals, refuse error) map[string]any {
		t.Helper()
		totals.answer, totals.refuse = answer, refuse
		if asked := e.measure(totals, shift); len(asked) != 1 {
			t.Fatalf("after %s: asked about %v", shift, asked)
		}
		shift += day + time.Minute
		return e.emailOf(id)
	}
	want := func(name string, got map[string]any, sends, recipients, sent float64, rest ...any) {
		t.Helper()
		if got == nil {
			t.Fatalf("%s: no e-mail", name)
		}
		read := map[string]any{"sends": sends, "recipients": recipients, "sent": sent, "undelivered": rest[0], "tracked": rest[1], "openers": rest[2],
			"clickers": rest[3], "smallGroup": rest[4], "readAt": got["readAt"]}
		if !reflect.DeepEqual(got, read) {
			t.Fatalf("%s: %v, want %v", name, got, read)
		}
	}
	if got := next(mail.NewsSendTotals{}, totals.refuse); got != nil {
		t.Fatalf("never answered: %v", got)
	}
	want("never sent", next(mail.NewsSendTotals{Undelivered: count(0)}, nil), 0, 0, 0, 0.0, nil, nil, nil, false)
	want("not tracked", next(mail.NewsSendTotals{Sends: 1, Recipients: 4, Sent: 4}, nil), 1, 4, 4, nil, nil, nil, nil, false)
	want("nobody tracked", next(mail.NewsSendTotals{Sends: 1, Recipients: 4, Sent: 4, Tracked: count(0), Openers: count(0), Clickers: count(0)}, nil),
		1, 4, 4, nil, nil, nil, nil, false)
	want("nine tracked", next(mail.NewsSendTotals{Sends: 2, Recipients: 14, Sent: 13, Undelivered: count(1), Tracked: count(9), Openers: count(3), Clickers: count(2)}, nil),
		2, 14, 13, 1.0, nil, nil, nil, true)
	var small bool
	var kept int
	if err := e.pool.QueryRow(context.Background(), `SELECT small_group, num_nonnulls(tracked, openers, clickers) FROM news_mail_totals WHERE news_id = $1`, id).
		Scan(&small, &kept); err != nil || !small || kept != 0 {
		t.Fatalf("nine tracked: small %t, %d counts kept: %v", small, kept, err)
	}
	want("nine, no longer known", next(mail.NewsSendTotals{Sends: 2, Recipients: 14, Sent: 14}, nil), 2, 14, 14, nil, nil, nil, nil, true)
	want("ten tracked, no click", next(mail.NewsSendTotals{Sends: 2, Recipients: 14, Sent: 14, Tracked: count(10), Openers: count(6), Clickers: count(0)}, nil),
		2, 14, 14, nil, 10.0, 6.0, 0.0, false)
	tracked := func(n, openers, clickers int64) mail.NewsSendTotals {
		return mail.NewsSendTotals{Sends: 2, Recipients: 200, Sent: 199, Undelivered: count(1), Tracked: &n, Openers: &openers, Clickers: &clickers}
	}
	want("known", next(tracked(180, 96, 31), nil), 2, 200, 199, 1.0, 180.0, 96.0, 31.0, false)
	want("180, then none", next(tracked(0, 0, 0), nil), 2, 200, 199, 1.0, 180.0, 96.0, 31.0, false)
	want("180, then not known", next(mail.NewsSendTotals{Sends: 2, Recipients: 200, Sent: 199, Undelivered: count(1)}, nil), 2, 200, 199, 1.0, 180.0, 96.0, 31.0, false)
	want("180, then four", next(tracked(4, 2, 1), nil), 2, 200, 199, 1.0, nil, nil, nil, true)
	want("four, then none", next(tracked(0, 0, 0), nil), 2, 200, 199, 1.0, nil, nil, nil, true)
	was := next(tracked(180, 96, 31), nil)
	want("known again", was, 2, 200, 199, 1.0, 180.0, 96.0, 31.0, false)
	for _, status := range []int{0, 403, 405, 500} {
		if got := next(mail.NewsSendTotals{}, &mail.NewsSendError{SendError: mail.SendError{Status: status}}); !reflect.DeepEqual(got, was) {
			t.Fatalf("status %d: %v, want %v", status, got, was)
		}
	}
	shift = 89 * day
	got := next(mail.NewsSendTotals{Sends: 3, Recipients: 61, Sent: 60, Undelivered: count(1)}, nil)
	want("no longer known", got, 3, 61, 60, 1.0, 180.0, 96.0, 31.0, false)
	if got["readAt"] == was["readAt"] {
		t.Fatal("readAt stayed")
	}
	totals.refuse = nil
	if asked := e.measure(totals, 400*day); len(asked) != 0 || !reflect.DeepEqual(e.emailOf(id), got) {
		t.Fatalf("a year later: asked about %v, %v", asked, e.emailOf(id))
	}
	want("the links' role is not known", func() map[string]any {
		if _, err := e.pool.Exec(context.Background(), `UPDATE news_mail_totals SET next_read_at = $1`, newsNow); err != nil {
			t.Fatal(err)
		}
		shift = 89 * day
		return next(mail.NewsSendTotals{Sends: 3, Recipients: 61, Sent: 60, Tracked: count(50), Openers: count(20)}, nil)
	}(), 3, 61, 60, nil, 50.0, 20.0, nil, false)
}

// Without the e-mails nothing is asked, and what was read is still answered.
func TestNewsMeasuresWithoutMail(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	e.publish(0)
	e.measured(id, 12)
	e.mailOff = true
	svc := e.service(nil)
	if report, err := svc.MeasurePass(context.Background()); err != nil || report != (news.MeasureReport{}) {
		t.Fatalf("%+v %v", report, err)
	}
	select {
	case <-svc.RunMeasures(context.Background()):
	case <-time.After(time.Minute):
		t.Fatal("the reading runs without the e-mails")
	}
	if got := e.emailOf(id); got["sends"] != 12.0 {
		t.Fatalf("%v", got)
	}
}

// Who reads a News reads its measures: a Leader their own Teams' and those
// below, a member their own, YK, ADMIN and DK all. The list leaves the
// others out, the single one is 404.
func TestNewsMeasuresAccess(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	if r := e.setting("leader", newsAirlab, `{"newsMemberAuthoring":"members"}`); r.status != 200 {
		t.Fatalf("setting: %d %s", r.status, r.body)
	}
	air, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	members, _ := e.mustCreate("member", newsAirlab, fullHaber)
	cv, _ := e.mustCreate("cvLeader", newsCV, fullHaber)
	club, _ := e.mustCreate("yk", "", fullHaber)
	all := []string{air, members, cv, club}
	for i, id := range all {
		e.measured(id, i+1)
	}
	query := "/v1/news/measures?ids=" + strings.Join(all, ",")
	for as, reads := range map[string][]string{
		"leader": {air, members, cv}, "member": {members}, "cvLeader": {cv}, "cvMember": {}, "webLeader": {}, "outsider": {},
		"yk": all, "admin": all, "dkOnly": all,
	} {
		r := e.send(as, fiber.MethodGet, query, "")
		var page struct {
			Items []struct {
				NewsID string
				Email  struct{ Sends int }
			}
		}
		if err := json.Unmarshal(r.body, &page); err != nil || r.status != 200 {
			t.Fatalf("%s: %d %s %v", as, r.status, r.body, err)
		}
		got := []string{}
		for _, item := range page.Items {
			got = append(got, item.NewsID)
			if want := slices.Index(all, item.NewsID) + 1; item.Email.Sends != want {
				t.Errorf("%s: %s has %d sends, want %d", as, item.NewsID, item.Email.Sends, want)
			}
		}
		if !slices.Equal(got, reads) {
			t.Errorf("%s: %v, want %v", as, got, reads)
		}
		for _, id := range all {
			want := 404
			if slices.Contains(reads, id) {
				want = 200
			}
			wantStatus(t, as+" "+id, e.send(as, fiber.MethodGet, "/v1/news/"+id+"/measures", "").rawResponse, want, "")
		}
	}
	for path, single := range map[string]int{query: 403, "/v1/news/" + air + "/measures": 404} {
		wantStatus(t, "a service", e.send("service", fiber.MethodGet, path, "").rawResponse, single, "")
		wantStatus(t, "nobody", e.send("", fiber.MethodGet, path, "").rawResponse, 401, "")
	}
}

// The list's order, and what it refuses: it is a route of its own, not a
// News called "measures".
func TestNewsMeasuresList(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	first, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	second, _ := e.mustCreate("leader", newsAirlab, fullHaber)
	e.measured(first, 1)
	ids := []string{second, uuid.NewString(), first, strings.ToUpper(second), " " + first}
	r := e.send("leader", fiber.MethodGet, "/v1/news/measures?ids="+strings.ReplaceAll(strings.Join(ids, ","), " ", "%20"), "")
	want := `{"items":[{"newsId":"` + second + `","email":null,"links":null,"views":null,"conversion":null},` +
		`{"newsId":"` + first + `","email":{"sends":1,"recipients":1,"sent":1,"undelivered":null,"tracked":null,"openers":null,"clickers":null,` +
		`"smallGroup":false,"readAt":"2026-12-03T09:00:00Z"},"links":null,"views":null,"conversion":null}]}`
	if r.status != 200 || string(r.body) != want {
		t.Fatalf("%d %s\nwant %s", r.status, r.body, want)
	}
	some := func(n int) string {
		out := make([]string, n)
		for i := range out {
			out[i] = uuid.NewString()
		}
		return strings.Join(out, ",")
	}
	for query, status := range map[string]int{"": 400, "?ids=": 400, "?ids=bir": 400, "?ids=" + first + ",": 400,
		"?ids=" + some(101): 400, "?ids=" + some(100): 200} {
		r := e.send("leader", fiber.MethodGet, "/v1/news/measures"+query, "")
		name := fmt.Sprintf("%.20s", query)
		if status == 200 {
			wantStatus(t, name, r.rawResponse, 200, "")
			continue
		}
		wantStatus(t, name, r.rawResponse, status, "invalid_query")
		if param := r.problem()["param"]; param != "ids" {
			t.Errorf("%s: param %v", name, param)
		}
	}
	wantStatus(t, "no such id", e.send("leader", fiber.MethodGet, "/v1/news/bir/measures", "").rawResponse, 400, "invalid_id")

	off := newNewsEnv(t, news.ModeOff)
	for _, path := range []string{"/v1/news/measures?ids=" + first, "/v1/news/" + first + "/measures"} {
		wantStatus(t, "off "+path, off.send("yk", fiber.MethodGet, path, "").rawResponse, 404, "")
	}
}

// Both routes answer as the document says, a News never read and one with
// every count among them.
func TestOpenAPISampleNewsMeasures(t *testing.T) {
	t.Parallel()
	e, _, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	single, list := "/v1/news/"+id+"/measures", "/v1/news/measures?ids="+id
	check := func() {
		t.Helper()
		newsSampleCheck(t, fiber.MethodGet, "/news/{id}/measures", newsSampleCall(t, e, "leader", fiber.MethodGet, single, ""), 200)
		newsSampleCheck(t, fiber.MethodGet, "/news/measures", newsSampleCall(t, e, "leader", fiber.MethodGet, list, ""), 200)
	}
	check()
	e.publish(0)
	e.measure(&newsTotals{answer: mail.NewsSendTotals{Sends: 1, Recipients: 41, Sent: 41, Undelivered: count(0), Tracked: count(41),
		Openers: count(6), Clickers: count(0)}}, 0)
	check()
	newsSampleCheck(t, fiber.MethodGet, "/news/measures", newsSampleCall(t, e, "leader", fiber.MethodGet, "/v1/news/measures", ""), 400)
	newsSampleCheck(t, fiber.MethodGet, "/news/{id}/measures", newsSampleCall(t, e, "outsider", fiber.MethodGet, single, ""), 404)
	for _, path := range []string{single, list} {
		if got := newsSampleCall(t, e, "leader", fiber.MethodGet, path, "").Header.Get(fiber.HeaderCacheControl); got != "no-store" {
			t.Errorf("%s: Cache-Control %q", path, got)
		}
	}
}
