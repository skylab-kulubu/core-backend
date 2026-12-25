package httpx_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// summaryRow is a row of the summary, as a line.
type summaryRow struct {
	Haber, Duyuru, Excluded, LinkClicks int64
	Sent, Tracked, Clickers             *int64
}

func (r summaryRow) String() string {
	show := func(n *int64) string {
		if n == nil {
			return "-"
		}
		return fmt.Sprint(*n)
	}
	return fmt.Sprintf("%d haber %d duyuru, sent %s, %s of %s, %d left out, %d clicks", r.Haber, r.Duyuru, show(r.Sent), show(r.Clickers), show(r.Tracked),
		r.Excluded, r.LinkClicks)
}

type summaryAnswer struct {
	Season   *struct{ ID, Name, StartsOn, EndsOn string }
	Totals   summaryRow
	Previous *struct {
		Season  struct{ ID string }
		Through string
		Totals  summaryRow
	}
	ByTeam []struct {
		OwnerTeamID *string
		OwnerTeam   *struct{ Path string }
		summaryRow
	}
	ByMonth []struct {
		Month string
		summaryRow
	}
	Top []struct {
		ID, Title string
		OwnerTeam *struct{ Path string }
	}
}

func (a summaryAnswer) teams() []string {
	out := []string{}
	for _, row := range a.ByTeam {
		name := "the club"
		switch {
		case row.OwnerTeam != nil:
			name = row.OwnerTeam.Path
		case row.OwnerTeamID != nil:
			name = "gone"
		}
		out = append(out, name+": "+row.String())
	}
	return out
}

func (e *newsEnv) summary(as, query string) summaryAnswer {
	e.t.Helper()
	r := e.send(as, fiber.MethodGet, "/v1/news/measures/summary"+query, "")
	var out summaryAnswer
	if err := json.Unmarshal(r.body, &out); err != nil || r.status != 200 {
		e.t.Fatalf("%s%s: %d %s %v", as, query, r.status, r.body, err)
	}
	return out
}

// firstPublished says the News was first published at the time.
func (e *newsEnv) firstPublished(id, at string) {
	e.t.Helper()
	e.unguarded(`UPDATE news_versions SET published_at = $2 WHERE news_id = $1 AND number = (
		SELECT min(number) FROM news_versions WHERE news_id = $1 AND state IN ('live', 'superseded'))`, id, at)
}

// came keeps what came of the News; tracked 0, fewer than ten were tracked.
func (e *newsEnv) came(id string, sent, tracked, clickers, clicks int) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO news_mail_totals (news_id, sends, recipients, sent, tracked, openers, clickers, small_group, read_at, next_read_at)
		VALUES ($1, 1, $2, $2, NULLIF($3::bigint, 0), CASE WHEN $3 > 0 THEN $4::bigint END, CASE WHEN $3 > 0 THEN $4::bigint END, $3 = 0, $5, $5)`,
		id, sent, tracked, clickers, newsNow); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO news_click_days (news_id, day, source, clicks) VALUES ($1, '2026-12-01', '', $2), ($1, '2026-12-02', 'x', 0)`,
		id, clicks); err != nil {
		e.t.Fatal(err)
	}
}

// A year's News are those first published in it, by the club's days; whoever
// reads every News has them all, a Leader their own Teams'.
func TestNewsMeasuresSummary(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	last, archived, undated := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, sql := range []string{
		`INSERT INTO seasons (id, name, start_date, end_date) VALUES ('` + last + `', '2025-2026', '2025-09-01', '2026-06-30')`,
		`INSERT INTO seasons (id, name, start_date, end_date, archived_at) VALUES ('` + archived + `', 'Arşiv', '2026-10-01', '2026-12-31', now())`,
		`INSERT INTO seasons (id, name) VALUES ('` + undated + `', 'Tarihsiz')`,
	} {
		if _, err := e.pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	titled := func(kind, title string) string {
		end := ""
		if kind == news.KindDuyuru {
			end = `,"expiresAt":"` + at(newsNow.Add(30*24*time.Hour)) + `"`
		}
		return `{"kind":"` + kind + `","title":"` + title + `","summary":"s","body":"<p>b</p>"` + end + `}`
	}
	first := e.livePublished(newsAirlab, titled("haber", "İlk an"))
	e.firstPublished(first, "2026-09-01T00:00:00+03:00")
	e.came(first, 200, 180, 31, 40)
	few := e.livePublished(newsCV, titled("duyuru", "Az kişi"))
	e.firstPublished(few, "2026-10-31T23:59:59+03:00")
	e.came(few, 12, 0, 0, 3)
	club, _ := e.mustCreate("yk", "", titled("duyuru", "Kulüp"))
	e.mustAction("yk", club, "submit", "")
	if r := e.approve("yk", club, ""); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	e.firstPublished(club, "2027-06-30T23:59:59+03:00")
	before := e.livePublished(newsAirlab, titled("haber", "Önce"))
	e.firstPublished(before, "2026-08-31T23:59:59+03:00")
	e.came(before, 90, 80, 11, 5)
	// Today is 3 December: the year before counts until its 3 December.
	counted := e.livePublished(newsAirlab, titled("haber", "Geçen yıl"))
	e.firstPublished(counted, "2025-12-03T23:59:59+03:00")
	e.came(counted, 50, 40, 4, 7)
	later := e.livePublished(newsAirlab, titled("haber", "Geçen yıl, sonra"))
	e.firstPublished(later, "2025-12-04T00:00:00+03:00")
	e.came(later, 60, 50, 5, 9)
	e.mustCreate("leader", newsAirlab, titled("haber", "Taslak"))
	trash, _ := e.mustCreate("leader", newsAirlab, titled("haber", "Çöp"))
	if r := e.actionIfMatch("leader", trash, "trash", ""); r.status != 200 {
		t.Fatalf("trash: %d %s", r.status, r.body)
	}

	// Published again today, it stays in its first year, under its new title;
	// off the sites, it still counts.
	if r := e.draftAsks("leader", counted, `"title":"Yeni başlık","changeNote":"başlık"`); r.status != 200 {
		t.Fatalf("draft: %d %s", r.status, r.body)
	}
	e.mustAction("leader", counted, "submit", "")
	if r := e.approve("yk", counted, ""); r.status != 200 {
		t.Fatalf("approve: %d %s", r.status, r.body)
	}
	e.mustAction("yk", first, "unpublish", `{"note":"hata"}`)

	const (
		airRow  = "1 haber 0 duyuru, sent 200, 31 of 180, 0 left out, 40 clicks"
		cvRow   = "0 haber 1 duyuru, sent 12, - of -, 1 left out, 3 clicks"
		clubRow = "0 haber 1 duyuru, sent -, - of -, 0 left out, 0 clicks"
		led     = "1 haber 1 duyuru, sent 212, 31 of 180, 1 left out, 43 clicks"
		zero    = "0 haber 0 duyuru, sent 0, - of -, 0 left out, 0 clicks"
	)
	for _, as := range []string{"yk", "admin", "dkOnly"} {
		got := e.summary(as, "")
		if got.Season == nil || got.Season.ID != e.season.String() || got.Season.StartsOn != "2026-09-01" || got.Season.EndsOn != "2027-06-30" {
			t.Fatalf("%s: %+v", as, got.Season)
		}
		if want := "1 haber 2 duyuru, sent 212, 31 of 180, 1 left out, 43 clicks"; got.Totals.String() != want {
			t.Errorf("%s: %s, want %s", as, got.Totals, want)
		}
		if want := []string{"the club: " + clubRow, newsAirlab + ": " + airRow, newsCV + ": " + cvRow}; !slices.Equal(got.teams(), want) {
			t.Errorf("%s: %q, want %q", as, got.teams(), want)
		}
		if want := "1 haber 0 duyuru, sent 50, 4 of 40, 0 left out, 7 clicks"; got.Previous == nil || got.Previous.Season.ID != last ||
			got.Previous.Through != "2025-12-03" || got.Previous.Totals.String() != want {
			t.Errorf("%s: the year before %+v, want %s", as, got.Previous, want)
		}
		if len(got.ByMonth) != 10 || got.ByMonth[0].Month != "2026-09" || got.ByMonth[0].String() != airRow || got.ByMonth[1].String() != cvRow ||
			got.ByMonth[2].String() != zero || got.ByMonth[9].Month != "2027-06" || got.ByMonth[9].String() != clubRow {
			t.Errorf("%s: months %+v", as, got.ByMonth)
		}
		if len(got.Top) != 2 || got.Top[0].ID != first || got.Top[1].ID != few || got.Top[1].OwnerTeam.Path != newsCV {
			t.Errorf("%s: the most clicked %+v", as, got.Top)
		}
	}

	for as, want := range map[string][]string{"leader": {newsAirlab + ": " + airRow, newsCV + ": " + cvRow}, "cvLeader": {newsCV + ": " + cvRow}, "webLeader": {}} {
		if got := e.summary(as, ""); !slices.Equal(got.teams(), want) {
			t.Errorf("%s: %q, want %q", as, got.teams(), want)
		}
	}
	if got := e.summary("leader", ""); got.Totals.String() != led || got.Previous.Totals.Haber != 1 {
		t.Errorf("a Leader's totals: %s, %+v", got.Totals, got.Previous)
	}
	if got := e.summary("cvLeader", ""); got.Totals.String() != cvRow || got.Previous.Totals.String() != zero || len(got.Top) != 1 {
		t.Errorf("a Sub-team's Leader's: %s, %+v, %+v", got.Totals, got.Previous, got.Top)
	}

	year := e.summary("yk", "?season="+last)
	if want := "2 haber 0 duyuru, sent 110, 9 of 90, 0 left out, 16 clicks"; year.Totals.String() != want || year.Previous != nil {
		t.Errorf("the year before: %s, %+v, want %s", year.Totals, year.Previous, want)
	}
	if len(year.Top) != 2 || year.Top[1].Title != "Yeni başlık" {
		t.Errorf("the year before, the most clicked: %+v", year.Top)
	}
	none := e.summary("yk", "?season=none")
	if want := "1 haber 0 duyuru, sent 90, 11 of 80, 0 left out, 5 clicks"; none.Season != nil || none.Previous != nil || none.Totals.String() != want || len(none.ByMonth) != 0 {
		t.Errorf("in no year: %+v, want %s", none, want)
	}

	const path = "/v1/news/measures/summary"
	for _, as := range []string{"member", "cvMember", "outsider"} {
		wantStatus(t, as, e.send(as, fiber.MethodGet, path, "").rawResponse, 403, news.CodeViewNotAllowed)
	}
	wantStatus(t, "a service", e.send("service", fiber.MethodGet, path, "").rawResponse, 403, "")
	wantStatus(t, "nobody", e.send("", fiber.MethodGet, path, "").rawResponse, 401, "")
	r := e.send("yk", fiber.MethodGet, path+"?season=bir", "")
	wantStatus(t, "no id", r.rawResponse, 400, "invalid_query")
	if param := r.problem()["param"]; param != "season" {
		t.Errorf("param %v", param)
	}
	for _, id := range []string{archived, undated, uuid.NewString()} {
		wantStatus(t, id, e.send("yk", fiber.MethodGet, path+"?season="+id, "").rawResponse, 404, news.CodeSeasonNotFound)
	}
	off := newNewsEnv(t, news.ModeOff)
	wantStatus(t, "off", off.send("yk", fiber.MethodGet, path, "").rawResponse, 404, "")
}

// A year inside a longer one: the longer one goes on after it, and all of it
// is the year before.
func TestNewsMeasuresSummaryAfterALongerYear(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	long, short := uuid.NewString(), uuid.NewString()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO seasons (id, name, start_date, end_date) VALUES
		($1, '2025-2026', '2025-09-01', '2026-06-30'), ($2, 'Kış 2026', '2026-01-15', '2026-02-15')`, long, short); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"2025-10-01T12:00:00+03:00", "2026-02-15T23:59:59+03:00", "2026-02-16T00:00:00+03:00", "2026-06-30T23:59:59+03:00", "2026-07-01T00:00:00+03:00"} {
		e.firstPublished(e.livePublished(newsAirlab, fullHaber), at)
	}
	got := e.summary("yk", "?season="+short)
	if got.Totals.Haber != 1 || got.Previous == nil || got.Previous.Season.ID != long || got.Previous.Through != "2026-06-30" || got.Previous.Totals.Haber != 3 {
		t.Errorf("the short year: %s, the year before %+v", got.Totals, got.Previous)
	}
}

// A thousand News take as many queries as one.
func TestNewsMeasuresSummaryQueries(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	config, queries := e.pool.Config(), &queryCount{}
	config.ConnConfig.Tracer = queries
	traced, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	plain := e.pool
	e.pool = traced
	svc := e.service(nil)
	e.pool = plain
	ask := func(want int64) int64 {
		t.Helper()
		was := queries.n.Load()
		got, err := svc.MeasuresSummary(context.Background(), authz.Principal{ID: e.people["yk"].String(), Groups: []string{"/UYELER/YK"}}, news.SummaryParams{})
		if err != nil || got.Totals.Haber != want {
			t.Fatalf("%d haber, want %d: %v", got.Totals.Haber, want, err)
		}
		return queries.n.Load() - was
	}
	one := ask(1)
	e.unguarded(`WITH copies AS (
			INSERT INTO news SELECT (jsonb_populate_record(n, jsonb_build_object('id', gen_random_uuid(), 'slug', NULL, 'published_slug', NULL,
				'inscribed_state', 'none'))).* FROM news n, generate_series(1, 1000) WHERE n.id = $1 RETURNING id
		)
		INSERT INTO news_versions SELECT (jsonb_populate_record(v, jsonb_build_object('id', gen_random_uuid(), 'news_id', c.id))).*
		FROM news_versions v, copies c WHERE v.news_id = $1`, id)
	if many := ask(1001); many != one || many > 3 {
		t.Fatalf("%d queries for 1001 News, %d for one", many, one)
	}
}

// The route answers as the document says, a year with every kind of figure
// among them.
func TestOpenAPISampleNewsMeasuresSummary(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	const path, target = "/news/measures/summary", "/v1/news/measures/summary"
	check := func(as, query string, status int) {
		t.Helper()
		resp := newsSampleCall(t, e, as, fiber.MethodGet, target+query, "")
		if got := resp.Header.Get(fiber.HeaderCacheControl); status == 200 && got != "no-store" {
			t.Errorf("Cache-Control %q", got)
		}
		newsSampleCheck(t, fiber.MethodGet, path, resp, status)
	}
	check("yk", "", 200)
	id := e.livePublished(newsAirlab, fullHaber)
	check("leader", "", 200)
	e.came(id, 41, 40, 6, 12)
	few := e.livePublished(newsCV, fullHaber)
	e.came(few, 12, 0, 0, 3)
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, '2025-2026', '2025-09-01', '2026-06-30')`,
		uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	check("yk", "", 200)
	check("yk", "?season=none", 200)
	check("yk", "?season=bir", 400)
	check("outsider", "", 403)
	check("yk", "?season="+uuid.NewString(), 404)
}
