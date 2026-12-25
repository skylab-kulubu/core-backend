package news

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/smallgroup"
)

// The clicks on a News's short links (news_click_days, migration
// 20261225310000), all its links together. The short links write them, with
// each click (internal/shorturl); they outlive the click rows.

// LinkTotals are the clicks on a News's short links, without their breakdown:
// clicks, not people. One person's two clicks are two.
type LinkTotals struct {
	// Total are the clicks but the automated ones.
	Total int64 `json:"total"`
	// Scans are those of them from a QR code.
	Scans *int64 `json:"scans"`
	// Automated are the link previews' and the crawlers'.
	Automated int64 `json:"automated"`
	// SmallGroup: a figure here, or in the News's own breakdown, is fewer than
	// ten, so it is not given.
	SmallGroup bool `json:"smallGroup"`
}

// LinkMeasure are the clicks with their breakdown by day and channel; either
// is null when it would tell a few clicks apart.
type LinkMeasure struct {
	LinkTotals
	// Daily has every day from the first click's on, up to today: 90 at most.
	Daily []DayClicks `json:"daily"`
	// Sources are the channels, the most clicks first and "other" last.
	Sources []SourceClicks `json:"sources"`
}

// DayClicks are the clicks of one day in Europe/Istanbul; null: fewer than
// ten.
type DayClicks struct {
	Day   string `json:"day" example:"2026-12-20"`
	Count *int64 `json:"count"`
}

// SourceClicks are the clicks of one channel, by its name in the short link
// statistics: "" is untagged, "other" the channels of fewer than ten.
type SourceClicks struct {
	Source string `json:"source" example:"instagram"`
	Count  int64  `json:"count"`
}

// measureDays is the most days a breakdown has, from the first click's.
const measureDays = 90

// clickDay is one row of news_click_days.
type clickDay struct {
	Day                      time.Time
	Source                   string
	Clicks, Scans, Automated int64
}

// clubDay is the day of at in Europe/Istanbul, as news_click_days has it:
// midnight UTC.
func clubDay(at time.Time) time.Time {
	year, month, day := at.In(istanbul).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// linkMeasure is what is given of rows today.
func linkMeasure(rows []clickDay, today time.Time) *LinkMeasure {
	m := &LinkMeasure{Daily: []DayClicks{}}
	var scans int64
	days, sources := map[time.Time]int64{}, map[string]int64{}
	first := today
	for _, r := range rows {
		m.Total += r.Clicks
		m.Automated += r.Automated
		scans += r.Scans
		days[r.Day] += r.Clicks
		sources[r.Source] += r.Clicks
		if r.Clicks > 0 && r.Day.Before(first) {
			first = r.Day
		}
	}
	m.Scans = smallgroup.Part(m.Total, scans)
	m.SmallGroup = m.Scans == nil

	if m.Total > 0 {
		var counts []int64
		later := m.Total
		for day := first; !day.After(today) && len(counts) < measureDays; day = day.AddDate(0, 0, 1) {
			counts = append(counts, days[day])
			later -= days[day]
		}
		// The clicks after the last of the days are a part of the total too:
		// a few of them are withheld with a day.
		given, withheld := smallgroup.Series(append(counts, later))
		m.SmallGroup = m.SmallGroup || withheld
		m.Daily = nil
		for i := range min(len(given), len(counts)) {
			m.Daily = append(m.Daily, DayClicks{Day: first.AddDate(0, 0, i).Format(time.DateOnly), Count: given[i]})
		}
	}

	channels := make([]smallgroup.Row, 0, len(sources))
	for name, count := range sources {
		channels = append(channels, smallgroup.Row{Name: name, Count: count})
	}
	given, ok := smallgroup.Rows(channels)
	if !ok {
		m.SmallGroup = true
		return m
	}
	m.Sources = make([]SourceClicks, len(given))
	for i, row := range given {
		m.Sources[i] = SourceClicks{Source: row.Name, Count: row.Count}
	}
	return m
}

// linkMeasures are the clicks of ids. One no short link goes to has none, one
// whose link nobody clicked has zeros.
func (s *PostgresStore) linkMeasures(ctx context.Context, ids []uuid.UUID, today time.Time) (map[uuid.UUID]*LinkMeasure, error) {
	rows, err := s.pool.Query(ctx, `SELECT news_id, day, source, clicks, scans, automated FROM news_click_days WHERE news_id = ANY($1::uuid[])
		UNION ALL
		SELECT DISTINCT page_news_id, $2::date, '', 0, 0, 0 FROM urls WHERE page_news_id = ANY($1::uuid[])`, idStrings(ids), today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[uuid.UUID][]clickDay{}
	for rows.Next() {
		var id uuid.UUID
		var r clickDay
		if err := rows.Scan(&id, &r.Day, &r.Source, &r.Clicks, &r.Scans, &r.Automated); err != nil {
			return nil, err
		}
		found[id] = append(found[id], r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*LinkMeasure, len(found))
	for id, days := range found {
		out[id] = linkMeasure(days, today)
	}
	return out, nil
}
