package news

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/smallgroup"
)

// What came of a year's News, by Team and month (docs/news-workflow.md "A
// year's measures"): sums of what the caller reads on each News's own page,
// nothing else, so that no difference of two of them says more than those
// pages do.

// MeasuresSummary are the measures of the News first published in a year.
type MeasuresSummary struct {
	// Season is the year; null: the News that fall in none.
	Season *MeasureYear `json:"season"`
	Totals MeasureRow   `json:"totals"`
	// Previous is the year before; null: there is none.
	Previous *PreviousYear `json:"previous"`
	// ByTeam and ByMonth each add up to Totals.
	ByTeam []TeamMeasures `json:"byTeam"`
	// ByMonth has every month of the year, by the News's first publication.
	ByMonth []MonthMeasures `json:"byMonth"`
	// Top are the most clicked, those nobody clicked left out.
	Top []TopNews `json:"top"`
}

// MeasureYear is a Season by its days in Europe/Istanbul, both of them in it.
type MeasureYear struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name" example:"2026-2027"`
	StartsOn string    `json:"startsOn" example:"2026-09-01"`
	EndsOn   string    `json:"endsOn" example:"2027-06-30"`
}

// PreviousYear is the year before, as far as the year itself has come: the
// same number of days while it runs, all of it otherwise.
type PreviousYear struct {
	Season MeasureYear `json:"season"`
	// Through is the last day counted.
	Through string     `json:"through" example:"2025-12-25"`
	Totals  MeasureRow `json:"totals"`
}

// MeasureRow adds up the measures of some News, each as it is today.
type MeasureRow struct {
	Haber  int64 `json:"haber"`
	Duyuru int64 `json:"duyuru"`
	// Sent are the e-mails; a person is counted again for every News. While
	// some of the News were not read yet it is what the others add up to; null:
	// none was read.
	Sent *int64 `json:"sent"`
	// Tracked are the recipients Clickers are out of, a person counted again
	// for every News in both; null together, when no News here has both.
	Tracked  *int64 `json:"tracked"`
	Clickers *int64 `json:"clickers"`
	// Excluded are the News left out of both, fewer than ten being tracked.
	Excluded int64 `json:"excluded"`
	// LinkClicks are the clicks on the short links.
	LinkClicks int64 `json:"linkClicks"`
	// Views and Applications have no source yet: null.
	Views        any `json:"views" swaggertype:"integer"`
	Applications any `json:"applications" swaggertype:"integer"`
}

// TeamMeasures are the News one Team owns, not those of the Teams below it.
type TeamMeasures struct {
	// OwnerTeamID null: the club's own. OwnerTeam null beside an id: the Team
	// is no longer there.
	OwnerTeamID *uuid.UUID `json:"ownerTeamId"`
	OwnerTeam   *TeamRef   `json:"ownerTeam"`
	MeasureRow
}

// MonthMeasures are the News first published in one month.
type MonthMeasures struct {
	Month string `json:"month" example:"2026-10"`
	MeasureRow
}

// TopNews is one of the most clicked: Clickers and LinkClicks together.
type TopNews struct {
	ID          uuid.UUID  `json:"id"`
	Kind        string     `json:"kind" enums:"haber,duyuru"`
	Title       string     `json:"title"`
	OwnerTeamID *uuid.UUID `json:"ownerTeamId"`
	OwnerTeam   *TeamRef   `json:"ownerTeam"`
	// PublishedAt is the first publication.
	PublishedAt time.Time `json:"publishedAt"`
	Sent        *int64    `json:"sent"`
	Tracked     *int64    `json:"tracked"`
	Clickers    *int64    `json:"clickers"`
	SmallGroup  bool      `json:"smallGroup"`
	LinkClicks  int64     `json:"linkClicks"`
}

const (
	// topNews is how many of the most clicked are given.
	topNews = 10
	// yearMonths is the most months a year has: one with a mistyped end does
	// not make an endless answer.
	yearMonths = 36
)

// SeasonNone asks for the News that fall in no year.
const SeasonNone = "none"

// SummaryParams choose the year: SeasonID, else None, else the one running
// now, or the one that ended last.
type SummaryParams struct {
	SeasonID *uuid.UUID
	None     bool
}

// measuredNews is a published News with its measures, as its own page has
// them.
type measuredNews struct {
	ID          uuid.UUID
	Kind        string
	OwnerTeamID *uuid.UUID
	Title       string
	PublishedAt time.Time
	// Sent nil: never read.
	Sent, Tracked, Clickers *int64
	SmallGroup              bool
	LinkClicks              int64
}

// measureYear is a Season by its days, as clubDay has them.
type measureYear struct {
	id          uuid.UUID
	name        string
	first, last time.Time
}

func (y measureYear) has(day time.Time) bool { return !day.Before(y.first) && !day.After(y.last) }

func (y measureYear) ref() MeasureYear {
	return MeasureYear{ID: y.id, Name: y.name, StartsOn: y.first.Format(time.DateOnly), EndsOn: y.last.Format(time.DateOnly)}
}

// measureYears are the seasons with both days, the latest start first.
func measureYears(seasons []season.Season) []measureYear {
	out := make([]measureYear, 0, len(seasons))
	for _, x := range seasons {
		if x.StartDate == nil || x.EndDate == nil || x.ArchivedAt != nil {
			continue
		}
		if y := (measureYear{id: x.ID, name: x.Name, first: clubDay(*x.StartDate), last: clubDay(*x.EndDate)}); !y.last.Before(y.first) {
			out = append(out, y)
		}
	}
	slices.SortFunc(out, func(a, b measureYear) int {
		return cmp.Or(b.first.Compare(a.first), cmp.Compare(a.id.String(), b.id.String()))
	})
	return out
}

// yearOf is the year a day falls in: of two, the one that started later. Nil,
// none.
func yearOf(years []measureYear, day time.Time) *measureYear {
	for i := range years {
		if years[i].has(day) {
			return &years[i]
		}
	}
	return nil
}

// chosenYear is the year asked for, or the one today falls in, or the one
// that ended last. Nil without an error: no year.
func chosenYear(years []measureYear, params SummaryParams, today time.Time) (*measureYear, error) {
	if params.None {
		return nil, nil
	}
	if params.SeasonID != nil {
		i := slices.IndexFunc(years, func(y measureYear) bool { return y.id == *params.SeasonID })
		if i < 0 {
			return nil, problem(404, CodeSeasonNotFound, "there is no such year")
		}
		return &years[i], nil
	}
	if running := yearOf(years, today); running != nil {
		return running, nil
	}
	var ended *measureYear
	for i := range years {
		if years[i].last.Before(today) && (ended == nil || years[i].last.After(ended.last)) {
			ended = &years[i]
		}
	}
	return ended, nil
}

// before is the year that started last before y did. Nil, none.
func (y measureYear) before(years []measureYear) *measureYear {
	for i := range years {
		if years[i].first.Before(y.first) {
			return &years[i]
		}
	}
	return nil
}

// span is the time in which the News of y, and of the year before it, were
// first published. That year may end after y does.
func (y measureYear) span(years []measureYear) (from, to time.Time) {
	first, last := y.first, y.last
	if previous := y.before(years); previous != nil {
		first = previous.first
		if previous.last.After(last) {
			last = previous.last
		}
	}
	return clubMidnight(first), clubMidnight(last.AddDate(0, 0, 1))
}

// through is the last day of previous that y is compared with: while y runs,
// as many days of it as y has had, today among them.
func (y measureYear) through(previous measureYear, today time.Time) time.Time {
	if !y.has(today) {
		return previous.last
	}
	if day := previous.first.Add(today.Sub(y.first)); day.Before(previous.last) {
		return day
	}
	return previous.last
}

// measureSum adds up News into a MeasureRow.
type measureSum struct {
	row  MeasureRow
	sent int64
	read bool
	rate smallgroup.Rate
}

func (m *measureSum) add(n measuredNews) {
	if n.Kind == KindHaber {
		m.row.Haber++
	} else {
		m.row.Duyuru++
	}
	if n.Sent != nil {
		m.sent += *n.Sent
		m.read = true
	}
	m.rate.Add(n.Tracked, n.Clickers, n.SmallGroup)
	m.row.LinkClicks += n.LinkClicks
}

func (m *measureSum) result() MeasureRow {
	out := m.row
	if m.read || out.Haber+out.Duyuru == 0 {
		out.Sent = &m.sent
	}
	out.Tracked, out.Clickers, out.Excluded = m.rate.Of, m.rate.Did, m.rate.Left
	return out
}

// summarize is what is given of news in the year (nil: in none), the names of
// the Teams aside.
func summarize(news []measuredNews, years []measureYear, year *measureYear, today time.Time) MeasuresSummary {
	out := MeasuresSummary{ByTeam: []TeamMeasures{}, ByMonth: []MonthMeasures{}, Top: []TopNews{}}
	var previous *measureYear
	var through time.Time
	if year != nil {
		ref := year.ref()
		out.Season = &ref
		if previous = year.before(years); previous != nil {
			through = year.through(*previous, today)
		}
	}

	var totals, before measureSum
	teams, months := map[uuid.UUID]*measureSum{}, map[string]*measureSum{}
	clicked := []measuredNews{}
	for _, n := range news {
		day := clubDay(n.PublishedAt)
		in := yearOf(years, day)
		if previous != nil && in != nil && in.id == previous.id && !day.After(through) {
			before.add(n)
		}
		if (in == nil) != (year == nil) || in != nil && in.id != year.id {
			continue
		}
		totals.add(n)
		var owner uuid.UUID
		if n.OwnerTeamID != nil {
			owner = *n.OwnerTeamID
		}
		sumOf(teams, owner).add(n)
		sumOf(months, day.Format(monthLayout)).add(n)
		if clicksOf(n) > 0 {
			clicked = append(clicked, n)
		}
	}
	out.Totals = totals.result()
	if previous != nil {
		out.Previous = &PreviousYear{Season: previous.ref(), Through: through.Format(time.DateOnly), Totals: before.result()}
	}
	for owner, sum := range teams {
		row := TeamMeasures{MeasureRow: sum.result()}
		if owner != uuid.Nil {
			row.OwnerTeamID = &owner
		}
		out.ByTeam = append(out.ByTeam, row)
	}
	if year != nil {
		month := time.Date(year.first.Year(), year.first.Month(), 1, 0, 0, 0, 0, time.UTC)
		for ; !month.After(year.last) && len(out.ByMonth) < yearMonths; month = month.AddDate(0, 1, 0) {
			name := month.Format(monthLayout)
			out.ByMonth = append(out.ByMonth, MonthMeasures{Month: name, MeasureRow: sumOf(months, name).result()})
		}
	}
	slices.SortFunc(clicked, func(a, b measuredNews) int {
		return cmp.Or(cmp.Compare(clicksOf(b), clicksOf(a)), b.PublishedAt.Compare(a.PublishedAt), cmp.Compare(a.ID.String(), b.ID.String()))
	})
	for _, n := range clicked[:min(len(clicked), topNews)] {
		out.Top = append(out.Top, TopNews{ID: n.ID, Kind: n.Kind, Title: n.Title, OwnerTeamID: n.OwnerTeamID, PublishedAt: n.PublishedAt.UTC(),
			Sent: n.Sent, Tracked: n.Tracked, Clickers: n.Clickers, SmallGroup: n.SmallGroup, LinkClicks: n.LinkClicks})
	}
	return out
}

const monthLayout = "2006-01"

func sumOf[K comparable](sums map[K]*measureSum, key K) *measureSum {
	if sums[key] == nil {
		sums[key] = &measureSum{}
	}
	return sums[key]
}

// clicksOf is what the most clicked are ranked by. The clickers of a small
// group are not known here, so they do not move it.
func clicksOf(n measuredNews) int64 {
	if n.Clickers == nil {
		return n.LinkClicks
	}
	return *n.Clickers + n.LinkClicks
}

// MeasuresSummary answers GET /v1/news/measures/summary: every News for its
// readers (YK, ADMIN, DK), a Leader's Teams' and those below for them.
func (s *Service) MeasuresSummary(ctx context.Context, p authz.Principal, params SummaryParams) (MeasuresSummary, error) {
	c := s.callerOf(p)
	if !c.person {
		return MeasuresSummary{}, ErrForbidden
	}
	// Nil: every Team's, and the club's own.
	var owners []uuid.UUID
	if !c.readAll {
		var err error
		if owners, err = s.ledTeams(ctx, c); err != nil {
			return MeasuresSummary{}, err
		}
		if len(owners) == 0 {
			return MeasuresSummary{}, problem(403, CodeViewNotAllowed, "a year's measures are the Leaders', YK's and DK's to read")
		}
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return MeasuresSummary{}, err
	}
	years, today := measureYears(seasons), clubDay(s.now())
	year, err := chosenYear(years, params, today)
	if err != nil {
		return MeasuresSummary{}, err
	}
	var from, to *time.Time
	if year != nil {
		first, after := year.span(years)
		from, to = &first, &after
	}
	list, err := s.store.measuredNews(ctx, owners, from, to)
	if err != nil {
		return MeasuresSummary{}, err
	}
	out := summarize(list, years, year, today)
	for i := range out.ByTeam {
		if out.ByTeam[i].OwnerTeam, err = c.teamRef(ctx, out.ByTeam[i].OwnerTeamID); err != nil {
			return MeasuresSummary{}, err
		}
	}
	slices.SortFunc(out.ByTeam, func(a, b TeamMeasures) int {
		return cmp.Or(cmp.Compare(b.Haber+b.Duyuru, a.Haber+a.Duyuru), cmp.Compare(a.name(), b.name()))
	})
	for i := range out.Top {
		if out.Top[i].OwnerTeam, err = c.teamRef(ctx, out.Top[i].OwnerTeamID); err != nil {
			return MeasuresSummary{}, err
		}
	}
	return out, nil
}

// name puts the rows of as many News in order: the club's own first, a Team
// that is gone by its id.
func (t TeamMeasures) name() string {
	switch {
	case t.OwnerTeam != nil:
		return t.OwnerTeam.Path
	case t.OwnerTeamID != nil:
		return t.OwnerTeamID.String()
	}
	return ""
}

// clubMidnight is when the clubDay day begins.
func clubMidnight(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, istanbul)
}

// measuredNews are the News of owners (nil: all) first published from from
// until before to (nil: ever), with their measures. One published once counts
// for good, unpublished or archived since; the trash holds none.
func (s *PostgresStore) measuredNews(ctx context.Context, owners []uuid.UUID, from, to *time.Time) ([]measuredNews, error) {
	var in any
	if owners != nil {
		in = idStrings(owners)
	}
	rows, err := s.pool.Query(ctx, `SELECT n.id, n.kind, n.owner_team_group_id, p.title, p.first_at, m.sent, m.tracked, m.clickers,
			COALESCE(m.small_group, false), c.clicks
		FROM news n
		CROSS JOIN LATERAL (
			SELECT min(v.published_at) AS first_at, (array_agg(v.title ORDER BY v.published_at DESC, v.number DESC))[1] AS title
			FROM news_versions v WHERE v.news_id = n.id AND v.state IN ('live', 'superseded')
		) p
		LEFT JOIN news_mail_totals m ON m.news_id = n.id AND m.read_at IS NOT NULL
		CROSS JOIN LATERAL (SELECT COALESCE(sum(d.clicks), 0)::bigint AS clicks FROM news_click_days d WHERE d.news_id = n.id) c
		WHERE n.trashed_at IS NULL AND p.first_at IS NOT NULL
			AND ($1::uuid[] IS NULL OR n.owner_team_group_id = ANY($1::uuid[]))
			AND ($2::timestamptz IS NULL OR p.first_at >= $2) AND ($3::timestamptz IS NULL OR p.first_at < $3)`, in, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []measuredNews{}
	for rows.Next() {
		var n measuredNews
		if err := rows.Scan(&n.ID, &n.Kind, &n.OwnerTeamID, &n.Title, &n.PublishedAt, &n.Sent, &n.Tracked, &n.Clickers,
			&n.SmallGroup, &n.LinkClicks); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
