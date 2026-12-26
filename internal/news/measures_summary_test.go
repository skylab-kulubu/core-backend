package news

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/season"
)

func summaryDay(raw string) time.Time {
	day, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		panic(err)
	}
	return day
}

func summarySeason(name, first, last string) season.Season {
	from, to := summaryDay(first), summaryDay(last)
	return season.Season{ID: uuid.NewSHA1(uuid.Nil, []byte(name)), Name: name, StartDate: &from, EndDate: &to}
}

// Which year a day is in, which one is shown when none is asked for, and
// which came before.
func TestMeasureYears(t *testing.T) {
	t.Parallel()
	archived, undated, backwards := summarySeason("arşiv", "2026-10-01", "2026-11-01"), summarySeason("tarihsiz", "2026-10-01", "2026-11-01"),
		summarySeason("ters", "2026-11-01", "2026-10-01")
	archived.ArchivedAt, undated.EndDate = archived.StartDate, nil
	years := measureYears([]season.Season{
		summarySeason("24", "2024-09-15", "2025-06-15"), summarySeason("yaz", "2026-06-01", "2026-09-10"), archived, undated, backwards,
		summarySeason("26", "2026-09-01", "2027-06-30"), summarySeason("25", "2025-09-01", "2026-06-30"),
	})
	name := func(y *measureYear) string {
		if y == nil {
			return ""
		}
		return y.name
	}
	for day, want := range map[string]string{
		"2024-09-14": "", "2024-09-15": "24", "2025-06-15": "24", "2025-06-16": "", "2025-09-01": "25",
		// Of two years the one that started later.
		"2026-05-31": "25", "2026-06-01": "yaz", "2026-06-30": "yaz", "2026-08-31": "yaz", "2026-09-01": "26", "2026-10-15": "26",
		"2027-06-30": "26", "2027-07-01": "",
	} {
		if got := name(yearOf(years, summaryDay(day))); got != want {
			t.Errorf("%s: %q, want %q", day, got, want)
		}
	}
	for day, want := range map[string]string{"2024-01-01": "", "2025-07-20": "24", "2026-12-25": "26", "2027-08-01": "26"} {
		if got, err := chosenYear(years, SummaryParams{}, summaryDay(day)); err != nil || name(got) != want {
			t.Errorf("shown on %s: %q %v, want %q", day, name(got), err, want)
		}
	}
	for asked, want := range map[string]string{"24": "", "25": "24", "yaz": "25", "26": "yaz"} {
		id := uuid.NewSHA1(uuid.Nil, []byte(asked))
		got, err := chosenYear(years, SummaryParams{SeasonID: &id}, summaryDay("2026-12-25"))
		if err != nil || name(got) != asked || name(got.before(years)) != want {
			t.Errorf("%s: %q %v, before it %q", asked, name(got), err, name(got.before(years)))
		}
	}
	for _, gone := range []season.Season{archived, undated, backwards, {ID: uuid.New()}} {
		if got, err := chosenYear(years, SummaryParams{SeasonID: &gone.ID}, summaryDay("2026-12-25")); got != nil || err == nil {
			t.Errorf("%s: %q", gone.Name, name(got))
		}
	}
}

// How far the year before is counted: as many days as the running one has
// had, all of it beside one that ended or has not begun.
func TestPreviousYearThrough(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, first, last, beforeFirst, beforeLast, today, want string }{
		{"running", "2026-09-01", "2027-06-30", "2025-09-01", "2026-06-30", "2026-12-25", "2025-12-25"},
		{"its first day", "2026-09-01", "2027-06-30", "2025-09-15", "2026-06-30", "2026-09-01", "2025-09-15"},
		{"started on another day", "2026-09-01", "2027-06-30", "2025-09-15", "2026-06-30", "2026-09-11", "2025-09-25"},
		{"over a leap day", "2028-01-01", "2028-12-31", "2027-01-01", "2027-12-31", "2028-03-01", "2027-03-02"},
		{"its last day", "2026-09-01", "2027-06-30", "2025-09-01", "2026-06-30", "2027-06-30", "2026-06-30"},
		{"the one before was shorter", "2026-09-01", "2027-06-30", "2025-09-01", "2025-11-30", "2026-12-25", "2025-11-30"},
		{"ended", "2026-09-01", "2027-06-30", "2025-09-01", "2026-05-15", "2027-07-01", "2026-05-15"},
		{"not begun", "2026-09-01", "2027-06-30", "2025-09-01", "2026-06-30", "2026-08-31", "2026-06-30"},
	} {
		year, before := measureYear{first: summaryDay(c.first), last: summaryDay(c.last)}, measureYear{first: summaryDay(c.beforeFirst), last: summaryDay(c.beforeLast)}
		if got := year.through(before, summaryDay(c.today)).Format(time.DateOnly); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// The News are read from the first day of both years to the last of both,
// whichever ends later.
func TestYearSpan(t *testing.T) {
	t.Parallel()
	years := measureYears([]season.Season{
		summarySeason("25", "2025-09-01", "2026-06-30"), summarySeason("kış", "2026-01-15", "2026-02-15"), summarySeason("26", "2026-09-01", "2027-06-30"),
	})
	for i, want := range []string{
		"26: 2026-01-15T00:00:00+03:00 2027-07-01T00:00:00+03:00",
		"kış: 2025-09-01T00:00:00+03:00 2026-07-01T00:00:00+03:00",
		"25: 2025-09-01T00:00:00+03:00 2026-07-01T00:00:00+03:00",
	} {
		from, to := years[i].span(years)
		if got := years[i].name + ": " + from.Format(time.RFC3339) + " " + to.Format(time.RFC3339); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// The answer as the panel gets it: the first and the last moment of the year,
// the months, the News left out for being few, the ones never read, the
// ranking.
func TestSummarize(t *testing.T) {
	t.Parallel()
	years := measureYears([]season.Season{summarySeason("2026", "2026-09-01", "2026-11-30"), summarySeason("2025", "2025-09-01", "2025-11-30")})
	air := uuid.MustParse("00000000-0000-4000-8000-0000000000a1")
	n := func(v int64) *int64 { return &v }
	id := func(i int) uuid.UUID { return uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)) }
	at := func(raw string) time.Time {
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	list := []measuredNews{
		{ID: id(1), Kind: KindHaber, OwnerTeamID: &air, Title: "İlk an", PublishedAt: at("2026-09-01T00:00:00+03:00"), Sent: n(200), Tracked: n(180), Clickers: n(31), LinkClicks: 40},
		{ID: id(2), Kind: KindDuyuru, OwnerTeamID: &air, Title: "Az kişi", PublishedAt: at("2026-10-31T23:59:59+03:00"), Sent: n(12), SmallGroup: true, LinkClicks: 80},
		{ID: id(3), Kind: KindDuyuru, Title: "Okunmadı", PublishedAt: at("2026-11-01T00:00:00+03:00")},
		{ID: id(4), Kind: KindHaber, Title: "Son an", PublishedAt: at("2026-11-30T23:59:59+03:00"), Sent: n(0), LinkClicks: 3},
		{ID: id(5), Kind: KindHaber, Title: "Önce", PublishedAt: at("2026-08-31T23:59:59+03:00"), LinkClicks: 500},
		{ID: id(6), Kind: KindHaber, Title: "Sonra", PublishedAt: at("2026-12-01T00:00:00+03:00"), LinkClicks: 500},
		{ID: id(7), Kind: KindHaber, Title: "Geçen yıl, sayılan son an", PublishedAt: at("2025-10-20T23:59:59+03:00"), Sent: n(50), Tracked: n(40), Clickers: n(4), LinkClicks: 7},
		{ID: id(8), Kind: KindHaber, Title: "Geçen yıl, sonraki an", PublishedAt: at("2025-10-21T00:00:00+03:00"), Sent: n(50), Tracked: n(40), Clickers: n(4), LinkClicks: 7},
	}
	const (
		rest  = `"views":null,"applications":null}`
		empty = `"haber":0,"duyuru":0,"sent":0,"tracked":null,"clickers":null,"excluded":0,"linkClicks":0,` + rest
	)
	want := `{"season":{"id":"` + years[0].id.String() + `","name":"2026","startsOn":"2026-09-01","endsOn":"2026-11-30"},` +
		`"totals":{"haber":2,"duyuru":2,"sent":212,"tracked":180,"clickers":31,"excluded":1,"linkClicks":123,` + rest +
		`,"previous":{"season":{"id":"` + years[1].id.String() + `","name":"2025","startsOn":"2025-09-01","endsOn":"2025-11-30"},"through":"2025-10-20",` +
		`"totals":{"haber":1,"duyuru":0,"sent":50,"tracked":40,"clickers":4,"excluded":0,"linkClicks":7,` + rest + `},` +
		`"byTeam":[{"ownerTeamId":null,"ownerTeam":null,"haber":1,"duyuru":1,"sent":0,"tracked":null,"clickers":null,"excluded":0,"linkClicks":3,` + rest +
		`,{"ownerTeamId":"` + air.String() + `","ownerTeam":null,"haber":1,"duyuru":1,"sent":212,"tracked":180,"clickers":31,"excluded":1,"linkClicks":120,` + rest + `],` +
		`"byMonth":[{"month":"2026-09","haber":1,"duyuru":0,"sent":200,"tracked":180,"clickers":31,"excluded":0,"linkClicks":40,` + rest +
		`,{"month":"2026-10","haber":0,"duyuru":1,"sent":12,"tracked":null,"clickers":null,"excluded":1,"linkClicks":80,` + rest +
		`,{"month":"2026-11","haber":1,"duyuru":1,"sent":0,"tracked":null,"clickers":null,"excluded":0,"linkClicks":3,` + rest + `],` +
		// 80 clicks on the links are more than 31 and 40.
		`"top":[{"id":"` + id(2).String() + `","kind":"duyuru","title":"Az kişi","ownerTeamId":"` + air.String() + `","ownerTeam":null,"publishedAt":"2026-10-31T20:59:59Z",` +
		`"sent":12,"tracked":null,"clickers":null,"smallGroup":true,"linkClicks":80},` +
		`{"id":"` + id(1).String() + `","kind":"haber","title":"İlk an","ownerTeamId":"` + air.String() + `","ownerTeam":null,"publishedAt":"2026-08-31T21:00:00Z",` +
		`"sent":200,"tracked":180,"clickers":31,"smallGroup":false,"linkClicks":40},` +
		`{"id":"` + id(4).String() + `","kind":"haber","title":"Son an","ownerTeamId":null,"ownerTeam":null,"publishedAt":"2026-11-30T20:59:59Z",` +
		`"sent":0,"tracked":null,"clickers":null,"smallGroup":false,"linkClicks":3}]}`
	got := summarize(list, years, &years[0], summaryDay("2026-10-20"))
	slices.SortFunc(got.ByTeam, func(a, b TeamMeasures) int { return len(a.name()) - len(b.name()) })
	if raw, err := json.Marshal(got); err != nil || string(raw) != want {
		t.Fatalf("%s %v\nwant %s", raw, err, want)
	}

	outside := summarize(list, years, nil, summaryDay("2026-10-20"))
	if outside.Season != nil || outside.Previous != nil || len(outside.ByMonth) != 0 || outside.Totals.Haber != 2 || len(outside.Top) != 2 {
		t.Fatalf("in no year: %+v", outside)
	}
	first := summarize(list, years, &years[1], summaryDay("2026-10-20"))
	if first.Previous != nil || first.Totals.Haber != 2 || *first.Totals.Tracked != 80 {
		t.Fatalf("the first year: %+v", first)
	}
	nothing, err := json.Marshal(summarize(nil, years, &years[0], summaryDay("2026-10-20")).ByMonth)
	if wantNothing := `[{"month":"2026-09",` + empty + `,{"month":"2026-10",` + empty + `,{"month":"2026-11",` + empty + `]`; err != nil || string(nothing) != wantNothing {
		t.Fatalf("no News: %s %v", nothing, err)
	}
}

// Whatever the News: the Teams and the months each add up to the totals, a
// rate is of ten recipients or more, and what a News of fewer than ten
// tracked did, known or not, changes no figure but how many were left out. So
// no total less the rest of it tells anything about one.
func TestSummarizeTellsNothingOfFew(t *testing.T) {
	t.Parallel()
	years := measureYears([]season.Season{summarySeason("2026", "2026-09-01", "2027-06-30"), summarySeason("2025", "2025-09-01", "2026-06-30")})
	teams := []*uuid.UUID{nil, new(uuid.New()), new(uuid.New()), new(uuid.New())}
	random := rand.New(rand.NewPCG(1, 2))
	add := func(rows []MeasureRow) MeasureRow {
		var out MeasureRow
		plus := func(to **int64, n *int64) {
			if n == nil {
				return
			}
			if *to == nil {
				*to = new(int64)
			}
			**to += *n
		}
		out.Sent = new(int64)
		for _, r := range rows {
			out.Haber, out.Duyuru, out.Excluded, out.LinkClicks = out.Haber+r.Haber, out.Duyuru+r.Duyuru, out.Excluded+r.Excluded, out.LinkClicks+r.LinkClicks
			plus(&out.Sent, r.Sent)
			plus(&out.Tracked, r.Tracked)
			plus(&out.Clickers, r.Clickers)
		}
		return out
	}
	for range 400 {
		list := make([]measuredNews, random.IntN(12))
		few := 0
		for i := range list {
			sent := random.Int64N(40)
			list[i] = measuredNews{ID: uuid.New(), Kind: []string{KindHaber, KindDuyuru}[random.IntN(2)], OwnerTeamID: teams[random.IntN(len(teams))],
				PublishedAt: summaryDay("2026-09-01").AddDate(0, 0, random.IntN(300)), Sent: &sent, LinkClicks: random.Int64N(20)}
			switch tracked := random.Int64N(20); {
			case tracked == 0:
			case tracked < 10:
				list[i].SmallGroup = true
				few++
			default:
				clickers := random.Int64N(tracked + 1)
				list[i].Tracked, list[i].Clickers = &tracked, &clickers
			}
		}
		got := summarize(list, years, &years[0], summaryDay("2026-12-25"))
		parts := map[string][]MeasureRow{"teams": nil, "months": nil}
		for _, row := range got.ByTeam {
			parts["teams"] = append(parts["teams"], row.MeasureRow)
		}
		for _, row := range got.ByMonth {
			parts["months"] = append(parts["months"], row.MeasureRow)
		}
		for name, rows := range parts {
			if sum := add(rows); !reflect.DeepEqual(sum, got.Totals) {
				t.Fatalf("the %s add up to %+v, the total is %+v", name, sum, got.Totals)
			}
			for _, r := range append(rows, got.Totals) {
				if (r.Tracked == nil) != (r.Clickers == nil) || r.Tracked != nil && *r.Tracked < 10 {
					t.Fatalf("a rate of %v out of %v", r.Clickers, r.Tracked)
				}
			}
		}
		if got.Totals.Excluded != int64(few) {
			t.Fatalf("%d left out, want %d", got.Totals.Excluded, few)
		}
		// Had they clicked, or not: the same answer.
		for i := range list {
			if list[i].SmallGroup {
				list[i].Tracked, list[i].Clickers = new(int64(9)), new(random.Int64N(10))
			}
		}
		known := summarize(list, years, &years[0], summaryDay("2026-12-25"))
		if !reflect.DeepEqual(known.Totals, got.Totals) || !reflect.DeepEqual(known.ByMonth, got.ByMonth) {
			t.Fatalf("what few did changed the sums: %+v, %+v", known.Totals, got.Totals)
		}
	}
}
