package competition

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// PublicSeries is a Series anyone may see (docs/public-competitions.md
// "Series").
type PublicSeries struct {
	Name      string     `json:"name" example:"AGC"`
	OwnerTeam PublicTeam `json:"ownerTeam"`
	// Periods do not overlap; the earliest comes first.
	Periods []SeriesPeriod `json:"periods"`
	// Seasons are those of its public results, the earliest result's first.
	Seasons []PublicSeason `json:"seasons"`
	// CurrentPeriod is the slug of the period today is in, else of the last
	// one that ended; null when none has begun.
	CurrentPeriod *string `json:"currentPeriod" example:"2026-guz"`
}

// PublicSeason is a Season on the public pages.
type PublicSeason struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name" example:"2026-2027"`
}

// PublicSeriesRow is a person's place in a public table. As in PublicRow,
// nothing here says who the person is but the name.
type PublicSeriesRow struct {
	Rank int `json:"rank" example:"1"`
	// DisplayName is the name in the latest public round the person was in.
	DisplayName string         `json:"displayName" example:"Ayşe Işık"`
	Total       scoring.Points `json:"total" swaggertype:"number" example:"140.5"`
	// Rounds is how many public rounds the person was in.
	Rounds int `json:"rounds" example:"3"`
}

// PublicSeriesLeaderboard is a Series' table over its public results alone, so
// it may differ from the organizers'.
type PublicSeriesLeaderboard struct {
	// Period and SeasonID are what the table is of; both null for all the
	// results.
	Period   *SeriesPeriod     `json:"period"`
	SeasonID *uuid.UUID        `json:"seasonId"`
	Rows     []PublicSeriesRow `json:"rows"`
}

// PublicSeriesCompetitions are the public results of a period, all of the
// Series' while none has begun, the earliest Event first.
type PublicSeriesCompetitions struct {
	Period *SeriesPeriod             `json:"period"`
	Items  []PublicSeriesCompetition `json:"items"`
}

// PublicSeriesCompetition is a round; its result is PublicResult's of Slug.
type PublicSeriesCompetition struct {
	Slug  string            `json:"slug" example:"agc-hafta-1-1f9c2e"`
	Name  string            `json:"name" example:"AGC Hafta 1"`
	Event PublicSeriesEvent `json:"event"`
}

// PublicSeriesEvent is a round's Event.
type PublicSeriesEvent struct {
	StartsAt *time.Time `json:"startsAt"`
}

// publicRound is a round PublicStore's rule lets anyone see.
type publicRound struct {
	Round
	slug string
	// season is the Event's, nil without one or while it is archived.
	season *PublicSeason
}

// PublicSeriesStore reads what the public pages may show of the Series.
type PublicSeriesStore interface {
	// SeriesBySlug is the Series with that slug, public or not, archived or
	// not (ErrNotFound): seriesPage decides.
	SeriesBySlug(ctx context.Context, slug string) (Series, error)
	// publicRounds are the Series' rounds PublicStore may show, in Rounds'
	// order.
	publicRounds(ctx context.Context, seriesID uuid.UUID) ([]publicRound, error)
	roundRows(ctx context.Context, rounds []Round) ([][]roundRow, error)
}

// series is a public Series with its public rounds.
func (p *Public) series(ctx context.Context, slug string) (Series, []publicRound, error) {
	sr, err := p.store.SeriesBySlug(ctx, slug)
	if err != nil {
		return Series{}, nil, err
	}
	if seriesPage(sr, true).Audience != AudienceEveryone {
		return Series{}, nil, ErrNotFound
	}
	rounds, err := p.store.publicRounds(ctx, sr.ID)
	return sr, rounds, err
}

// Series is the public Series with that slug. One that may not be shown is
// ErrNotFound, the same as none; so it is for SeriesLeaderboard and
// SeriesCompetitions.
func (p *Public) Series(ctx context.Context, slug string) (PublicSeries, error) {
	if !validSlug(slug) {
		return PublicSeries{}, ErrNotFound
	}
	return cached(p.cache, "series "+slug, func() (PublicSeries, error) {
		sr, rounds, err := p.series(ctx, slug)
		if err != nil {
			return PublicSeries{}, err
		}
		out := PublicSeries{Name: sr.Name, OwnerTeam: publicTeam(sr.OwnerTeam), Periods: append([]SeriesPeriod{}, sr.Periods...), Seasons: []PublicSeason{}}
		current, err := sr.periodOf(LeaderboardFilter{})
		if err != nil {
			return PublicSeries{}, err
		}
		if current != nil {
			out.CurrentPeriod = &current.Slug
		}
		for _, r := range rounds {
			if r.season != nil && !slices.Contains(out.Seasons, *r.season) {
				out.Seasons = append(out.Seasons, *r.season)
			}
		}
		return out, nil
	})
}

// SeriesLeaderboard is the Series' table over its public results.
func (p *Public) SeriesLeaderboard(ctx context.Context, slug string, f LeaderboardFilter) (PublicSeriesLeaderboard, error) {
	if !validSlug(slug) {
		return PublicSeriesLeaderboard{}, ErrNotFound
	}
	season := ""
	if f.SeasonID != nil {
		season = f.SeasonID.String()
	}
	return cached(p.cache, fmt.Sprintf("table %s %q %s", slug, f.Period, season), func() (PublicSeriesLeaderboard, error) {
		sr, all, err := p.series(ctx, slug)
		if err != nil {
			return PublicSeriesLeaderboard{}, err
		}
		period, err := sr.periodOf(f)
		if err != nil {
			return PublicSeriesLeaderboard{}, err
		}
		rounds := []Round{}
		for _, r := range all {
			if r.counts(period, f.SeasonID) {
				rounds = append(rounds, r.Round)
			}
		}
		rows, err := p.store.roundRows(ctx, rounds)
		if err != nil {
			return PublicSeriesLeaderboard{}, err
		}
		out := PublicSeriesLeaderboard{Period: period, SeasonID: f.SeasonID, Rows: []PublicSeriesRow{}}
		for _, r := range sr.table(rows) {
			out.Rows = append(out.Rows, PublicSeriesRow{Rank: r.Rank, DisplayName: publicName(r.DisplayName, r.NameState, r.NameHiddenInSeries), Total: r.Total, Rounds: r.Rounds})
		}
		return out, nil
	})
}

// SeriesCompetitions are the public results of the period with that slug, of
// the current one on "".
func (p *Public) SeriesCompetitions(ctx context.Context, slug, period string) (PublicSeriesCompetitions, error) {
	if !validSlug(slug) {
		return PublicSeriesCompetitions{}, ErrNotFound
	}
	return cached(p.cache, fmt.Sprintf("rounds %s %q", slug, period), func() (PublicSeriesCompetitions, error) {
		sr, rounds, err := p.series(ctx, slug)
		if err != nil {
			return PublicSeriesCompetitions{}, err
		}
		of, err := sr.periodOf(LeaderboardFilter{Period: period})
		if err != nil {
			return PublicSeriesCompetitions{}, err
		}
		out := PublicSeriesCompetitions{Period: of, Items: []PublicSeriesCompetition{}}
		for _, r := range rounds {
			if r.counts(of, nil) {
				out.Items = append(out.Items, PublicSeriesCompetition{Slug: r.slug, Name: r.Name, Event: PublicSeriesEvent{StartsAt: r.StartsAt}})
			}
		}
		return out, nil
	})
}
