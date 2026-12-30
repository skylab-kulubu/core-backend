package competition

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

// How a Series adds up a person's published results. A round is one
// Competition of the Series.
const (
	AggregateSum = "sum"
	// AggregateBestN adds the best BestN scores.
	AggregateBestN = "best_n"
	// AggregateRankPoints adds RankPoints' points of the person's places; a
	// place past the table gives none.
	AggregateRankPoints = "rank_points"
	// AggregateCountAwards counts the awards won.
	AggregateCountAwards = "count_awards"
)

// What breaks equal totals.
const (
	// SeriesTieShared shares the rank: 1, 1, 3.
	SeriesTieShared = "shared"
	// SeriesTieMoreRounds puts who took part in more rounds first; still
	// equal ones share the rank.
	SeriesTieMoreRounds = "more_rounds"
)

// ErrSeriesAddsScores refuses a Competition whose scores may be below 0
// (Competition.belowZero) in a Series that adds them up: whoever stayed away
// would be ahead of who took part.
const ErrSeriesAddsScores InvalidReason = "series_needs_rank_points"

// istanbul is where a round's day is read.
var istanbul = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/Istanbul"); err == nil {
		return loc
	}
	// Turkey has kept UTC+3 all year since 2016.
	return time.FixedZone("Europe/Istanbul", 3*60*60)
}()

// Limits of a Series' settings.
const (
	MaxSeriesPeriods    = 100
	MaxSeriesBestN      = 100
	MaxSeriesRankPoints = 100
	MaxScorePresets     = 20
)

var (
	// ErrSeriesNotFound is a Series a request names that does not exist or
	// is archived.
	ErrSeriesNotFound = errors.New("competition: series not found")
	// ErrSeriesOwnerMismatch is a Competition whose Event is not of the
	// Series' Owner team or of one of its Sub-teams.
	ErrSeriesOwnerMismatch = errors.New("competition: the event is not of the series' owner team")
	// ErrSeriesSlugTaken is a slug another Series has.
	ErrSeriesSlugTaken = errors.New("competition: series slug taken")
	// ErrSeriesChanged is a list of periods based on a Series that changed
	// since.
	ErrSeriesChanged = errors.New("competition: the series changed since it was read")
	// errSeriesMoved is a Competition that is no longer in the Series the
	// caller's right was checked on; the service checks again.
	errSeriesMoved = errors.New("competition: moved to another series meanwhile")
	// ErrPeriodNotFound is a period the Series does not have.
	ErrPeriodNotFound = errors.New("competition: series period not found")
	// ErrPeriodAndSeason is a leaderboard asked for both.
	ErrPeriodAndSeason = errors.New("competition: a period or a season, not both")
)

// Series is a standing table over the published results of Competitions of
// one team (docs/competitions.md "Series").
type Series struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug" example:"agc"`
	Name      string    `json:"name" example:"AGC"`
	OwnerTeam string    `json:"ownerTeam" example:"AGC"`
	// Aggregation is one of Aggregate*; BestN and RankPoints are its
	// settings.
	Aggregation string           `json:"aggregation" enums:"sum,best_n,rank_points,count_awards" example:"sum"`
	BestN       *int             `json:"bestN" example:"5"`
	RankPoints  []scoring.Points `json:"rankPoints"`
	TieRule     string           `json:"tieRule" enums:"shared,more_rounds" example:"shared"`
	// ScorePresets are the scores its Competitions' score form offers.
	ScorePresets []scoring.Points `json:"scorePresets"`
	// Public is whether the public pages may show it.
	Public bool `json:"public"`
	// PublicPage is whether they do show it, and why not.
	PublicPage SeriesPage `json:"publicPage"`
	// Periods do not overlap; the earliest comes first.
	Periods    []SeriesPeriod `json:"periods"`
	Can        SeriesCan      `json:"can"`
	CreatedBy  *uuid.UUID     `json:"createdBy,omitempty"`
	ArchivedAt *time.Time     `json:"archivedAt,omitempty"`
	ArchivedBy *uuid.UUID     `json:"archivedBy,omitempty"`
	CreatedAt  time.Time      `json:"createdAt"`
	UpdatedAt  time.Time      `json:"updatedAt"`
}

// Why nobody sees a Series on the public pages.
const (
	SeriesArchived  = "archived"
	SeriesNotPublic = "not_public"
	// SeriesPagesOff is a Series the public pages would show, were they on
	// (PUBLIC_COMPETITIONS).
	SeriesPagesOff = "public_pages_off"
)

// SeriesPage is who sees a Series on the public pages.
type SeriesPage struct {
	Audience string `json:"audience" enums:"nobody,everyone" example:"nobody"`
	// Reason is why nobody does, null when everyone does. The Series' own
	// reasons come before the pages being off.
	Reason *string `json:"reason" enums:"archived,not_public,public_pages_off" example:"public_pages_off"`
}

// seriesPage is the one rule of whether the public pages show sr; on is
// whether there are any.
func seriesPage(sr Series, on bool) SeriesPage {
	nobody := func(reason string) SeriesPage { return SeriesPage{Audience: AudienceNobody, Reason: &reason} }
	switch {
	case sr.ArchivedAt != nil:
		return nobody(SeriesArchived)
	case !sr.Public:
		return nobody(SeriesNotPublic)
	case !on:
		return nobody(SeriesPagesOff)
	}
	return SeriesPage{Audience: AudienceEveryone}
}

// SeriesCan is what the caller may do with a Series.
type SeriesCan struct {
	// Manage is its settings, its periods and archiving it.
	Manage bool `json:"manage"`
	// Attach is putting Competitions into it and taking them out, where the
	// caller manages the Event's Competitions too.
	Attach bool `json:"attach"`
	// HideNames is hiding a person's name in it, and showing it again.
	HideNames bool `json:"hideNames"`
}

// SeriesPeriod is a named range of days, both ends included, that a round
// falls in by the day its Event starts, in Istanbul.
type SeriesPeriod struct {
	// Slug names the period in the Series; without one it is made of Name,
	// with a number after it when another period has that.
	Slug     string `json:"slug" example:"2026-guz"`
	Name     string `json:"name" example:"2026 Güz"`
	StartsOn string `json:"startsOn" format:"date" example:"2026-09-15"`
	EndsOn   string `json:"endsOn" format:"date" example:"2027-01-31"`
}

// PeriodError is a refused period, by its place in the list sent.
type PeriodError struct {
	Index  int
	Reason InvalidReason
}

func (e *PeriodError) Error() string { return fmt.Sprintf("period %d: %s", e.Index, e.Reason) }
func (e *PeriodError) Unwrap() error { return e.Reason }

// SeriesInput is a new Series, or, with only some fields given, a change of
// one. OwnerTeam is only read for a new one: a Series stays with its team.
type SeriesInput struct {
	OwnerTeam    string
	Name         *string
	Slug         *string
	Aggregation  *string
	BestN        *int
	RankPoints   *[]scoring.Points
	TieRule      *string
	ScorePresets *[]scoring.Points
	Public       *bool
}

// clean trims and checks what each field may be on its own.
func (in *SeriesInput) clean() error {
	if in.Name != nil {
		name, err := cleanName(*in.Name)
		if err != nil {
			return err
		}
		in.Name = &name
	}
	if in.Slug != nil && !validSlug(*in.Slug) {
		return ErrSlugInvalid
	}
	if in.Aggregation != nil && !slices.Contains([]string{AggregateSum, AggregateBestN, AggregateRankPoints, AggregateCountAwards}, *in.Aggregation) {
		return ErrAggregation
	}
	if in.TieRule != nil && !slices.Contains([]string{SeriesTieShared, SeriesTieMoreRounds}, *in.TieRule) {
		return ErrTieRule
	}
	if in.BestN != nil && (*in.BestN < 1 || *in.BestN > MaxSeriesBestN) {
		return ErrBestN
	}
	negative := func(p scoring.Points) bool { return p < 0 }
	if in.RankPoints != nil && (len(*in.RankPoints) > MaxSeriesRankPoints || slices.ContainsFunc(*in.RankPoints, negative)) {
		return ErrRankPoints
	}
	if in.ScorePresets != nil && len(*in.ScorePresets) > MaxScorePresets {
		return ErrScorePresets
	}
	return nil
}

// apply is sr with what is given changed, and the names, as the API spells
// them, of the fields that did change. It refuses an Aggregation without its
// setting, whichever of the two the change took away.
func (in SeriesInput) apply(sr Series) (Series, []string, error) {
	fields := []string{}
	set := func(name string, changed bool) {
		if changed {
			fields = append(fields, name)
		}
	}
	if in.Name != nil {
		set("name", *in.Name != sr.Name)
		sr.Name = *in.Name
	}
	if in.Slug != nil {
		set("slug", *in.Slug != sr.Slug)
		sr.Slug = *in.Slug
	}
	if in.Aggregation != nil {
		set("aggregation", *in.Aggregation != sr.Aggregation)
		sr.Aggregation = *in.Aggregation
	}
	if in.BestN != nil {
		set("bestN", sr.BestN == nil || *in.BestN != *sr.BestN)
		sr.BestN = in.BestN
	}
	if in.RankPoints != nil {
		set("rankPoints", !slices.Equal(*in.RankPoints, sr.RankPoints))
		sr.RankPoints = slices.Clone(*in.RankPoints)
	}
	if in.TieRule != nil {
		set("tieRule", *in.TieRule != sr.TieRule)
		sr.TieRule = *in.TieRule
	}
	if in.ScorePresets != nil {
		set("scorePresets", !slices.Equal(*in.ScorePresets, sr.ScorePresets))
		sr.ScorePresets = slices.Clone(*in.ScorePresets)
	}
	if in.Public != nil {
		set("public", *in.Public != sr.Public)
		sr.Public = *in.Public
	}
	switch {
	case sr.Aggregation == AggregateBestN && sr.BestN == nil:
		return Series{}, nil, ErrBestN
	case sr.Aggregation == AggregateRankPoints && len(sr.RankPoints) == 0:
		return Series{}, nil, ErrRankPoints
	}
	return sr, fields, nil
}

// cleanPeriods checks a Series' whole list of periods and sorts it by day;
// *PeriodError names the refused one.
func cleanPeriods(list []SeriesPeriod) ([]SeriesPeriod, error) {
	if len(list) > MaxSeriesPeriods {
		return nil, ErrTooManyPeriods
	}
	type indexed struct {
		SeriesPeriod
		index int
	}
	out := make([]indexed, 0, len(list))
	// The slugs given come first: one made of a name gives way to them.
	given, slugs := map[string]bool{}, map[string]bool{}
	for _, p := range list {
		given[p.Slug] = true
	}
	for i, p := range list {
		refuse := func(reason InvalidReason) ([]SeriesPeriod, error) { return nil, &PeriodError{Index: i, Reason: reason} }
		name := strings.TrimSpace(p.Name)
		switch {
		case name == "":
			return refuse(ErrNameRequired)
		case utf8.RuneCountInString(name) > MaxNameRunes:
			return refuse(ErrNameTooLong)
		}
		if p.Slug == "" {
			base := plainSlug(name, "donem")
			p.Slug = base
			for n := 2; given[p.Slug] || slugs[p.Slug]; n++ {
				p.Slug = fmt.Sprintf("%s-%d", base, n)
			}
		}
		if !validSlug(p.Slug) {
			return refuse(ErrSlugInvalid)
		}
		if slugs[p.Slug] {
			return refuse(ErrPeriodSlugTaken)
		}
		slugs[p.Slug] = true
		starts, startErr := time.Parse(time.DateOnly, p.StartsOn)
		ends, endErr := time.Parse(time.DateOnly, p.EndsOn)
		if startErr != nil || endErr != nil || ends.Before(starts) || starts.Year() < 2000 {
			return refuse(ErrPeriodDates)
		}
		p.Name = name
		out = append(out, indexed{p, i})
	}
	slices.SortFunc(out, func(a, b indexed) int { return strings.Compare(a.StartsOn, b.StartsOn) })
	sorted := make([]SeriesPeriod, len(out))
	for i, p := range out {
		if i > 0 && p.StartsOn <= out[i-1].EndsOn {
			return nil, &PeriodError{Index: max(p.index, out[i-1].index), Reason: ErrPeriodOverlap}
		}
		sorted[i] = p.SeriesPeriod
	}
	return sorted, nil
}

// Round is a Competition that counts in its Series: it has a published
// result, it is neither archived nor cancelled, and its Event is published
// and not archived.
type Round struct {
	CompetitionID uuid.UUID `json:"competitionId"`
	EventID       uuid.UUID `json:"eventId"`
	Name          string    `json:"name" example:"AGC Hafta 1"`
	// StartsAt is the Event's start: what puts the round in a period.
	StartsAt *time.Time `json:"startsAt"`
	SeasonID *uuid.UUID `json:"seasonId"`
	// Version is the published version that counts, the last one.
	Version     int       `json:"version" example:"1"`
	PublishedAt time.Time `json:"publishedAt"`
	// PublicResults is the Competition's: whether anyone may see this round.
	PublicResults bool `json:"publicResults"`

	resultID uuid.UUID
}

// day is the day the Event starts in Istanbul, "" without a date.
func (r Round) day() string {
	if r.StartsAt == nil {
		return ""
	}
	return r.StartsAt.In(istanbul).Format(time.DateOnly)
}

// in reports whether the round falls in the period.
func (r Round) in(p SeriesPeriod) bool { return r.day() >= p.StartsOn && r.day() <= p.EndsOn }

// roundRow is a place in a round.
type roundRow struct {
	entrant     uuid.UUID
	kind        string
	rank        int
	displayName string
	nameState   string
	// hidden is ResultRow.NameHiddenInSeries.
	hidden bool
	score  scoring.Points
	// awards is how many the row got.
	awards int
	// person is who the row is of, the same in every round; "" matches no
	// other row. It holds a guest's e-mail, so it never leaves the
	// computation: not in an answer, a log or an error.
	person string
}

// personKey is a published row's person: a registered Ticket's owner, or a
// guest by their e-mail (case and blanks aside). Nobody is matched by a name
// that is gone or taken off one result alone, nor a team; a name hidden in the
// Series is, so the person stays one row.
func personKey(kind string, row ResultRow, owner *uuid.UUID, guestEmail string) string {
	if kind != KindIndividual || row.NameState == NameErased || row.NameState == NameHidden && !row.NameHiddenInSeries {
		return ""
	}
	if owner != nil {
		return "account " + owner.String()
	}
	if email := strings.ToLower(strings.TrimSpace(guestEmail)); email != "" {
		return "guest " + email
	}
	return ""
}

func newRoundRow(r ResultRow, kind, person string) roundRow {
	return roundRow{entrant: r.EntrantID, kind: kind, rank: r.Rank, displayName: r.DisplayName, nameState: r.NameState, hidden: r.NameHiddenInSeries, score: r.Score, awards: len(r.Awards), person: person}
}

func sameSeries(a, b *uuid.UUID) bool { return a == b || a != nil && b != nil && *a == *b }

// SeriesRow is a person's place in a Series' table, or a team's of one round.
type SeriesRow struct {
	Rank int `json:"rank" example:"1"`
	// EntrantID is the person's Entrant in the latest round they were in.
	EntrantID uuid.UUID `json:"entrantId"`
	Kind      string    `json:"kind" enums:"individual,team" example:"individual"`
	// DisplayName is the name in the latest round that shows it.
	DisplayName string `json:"displayName" example:"Ayşe Işık"`
	NameState   string `json:"nameState" enums:"shown,erased,hidden" example:"shown"`
	// NameHiddenInSeries is whether the public table shows "Gizli yarışmacı"
	// in place of DisplayName.
	NameHiddenInSeries bool           `json:"nameHiddenInSeries"`
	Total              scoring.Points `json:"total" swaggertype:"number" example:"140.5"`
	// Rounds is how many rounds the person was in, whether or not each adds
	// to Total.
	Rounds int `json:"rounds" example:"3"`
}

// SeriesLeaderboard is a Series' table for one period, one Season, or all its
// rounds.
type SeriesLeaderboard struct {
	SeriesID uuid.UUID `json:"seriesId"`
	// Period and SeasonID are what the table is of; both null for all the
	// rounds.
	Period      *SeriesPeriod `json:"period"`
	SeasonID    *uuid.UUID    `json:"seasonId"`
	Aggregation string        `json:"aggregation" example:"sum"`
	TieRule     string        `json:"tieRule" example:"shared"`
	Rows        []SeriesRow   `json:"rows"`
	// Competitions are the rounds that count, the earliest first.
	Competitions []Round `json:"competitions"`
	// OutsidePeriods is how many rounds that count in the Series are in none
	// of its periods, so in no period's table: their Event has no start
	// date, or starts on a day between them. 0 without periods.
	OutsidePeriods int `json:"outsidePeriods" example:"0"`
}

// table adds up the rounds, the earliest first, each with its rows in rank
// order.
func (sr Series) table(rounds [][]roundRow) []SeriesRow {
	type person struct {
		SeriesRow
		points []scoring.Points
	}
	byKey := map[string]*person{}
	people := []*person{}
	for _, rows := range rounds {
		seen := map[string]bool{}
		for _, row := range rows {
			key := row.person
			if key == "" {
				key = "entrant " + row.entrant.String()
			}
			// Someone with two Tickets in a round counts by the better one.
			if seen[key] {
				continue
			}
			seen[key] = true
			p, ok := byKey[key]
			if !ok {
				p = &person{}
				byKey[key] = p
				people = append(people, p)
			}
			if p.Rounds == 0 || row.nameState == NameShown {
				p.DisplayName, p.NameState = row.displayName, row.nameState
			}
			p.EntrantID, p.Kind, p.NameHiddenInSeries = row.entrant, row.kind, p.NameHiddenInSeries || row.hidden
			p.Rounds++
			p.points = append(p.points, sr.points(row))
		}
	}
	for _, p := range people {
		counted := p.points
		if sr.Aggregation == AggregateBestN && sr.BestN != nil {
			slices.SortFunc(counted, func(a, b scoring.Points) int { return cmp.Compare(b, a) })
			counted = counted[:min(*sr.BestN, len(counted))]
		}
		for _, points := range counted {
			p.Total += points
		}
	}
	order := func(a, b *person) int {
		if c := cmp.Compare(b.Total, a.Total); c != 0 || sr.TieRule != SeriesTieMoreRounds {
			return c
		}
		return cmp.Compare(b.Rounds, a.Rounds)
	}
	slices.SortStableFunc(people, order)
	out := make([]SeriesRow, len(people))
	for i, p := range people {
		p.Rank = i + 1
		if i > 0 && order(people[i-1], p) == 0 {
			p.Rank = people[i-1].Rank
		}
		out[i] = p.SeriesRow
	}
	return out
}

// points is what one row brings to its person.
func (sr Series) points(row roundRow) scoring.Points {
	switch sr.Aggregation {
	case AggregateRankPoints:
		if row.rank > len(sr.RankPoints) {
			return 0
		}
		return sr.RankPoints[row.rank-1]
	case AggregateCountAwards:
		return scoring.Points(row.awards) * scoring.Scale
	default:
		return row.score
	}
}

// belowZero reports whether the Stage's strategy itself gives scores below 0: a
// judge's points by how far they are from that judge's mean, or the errors of a
// file of predictions (rmse, mae). What an organizer types in may be below 0 as
// well, and is what they mean.
func (st Stage) belowZero() bool {
	return st.scoresErrors() || st.judged() && scoring.ByZScore(st.Config)
}

// belowZero reports whether the result has such scores in it. A weighted sum by
// max or minmax has none, and rank_points gives none.
func (c Competition) belowZero() bool {
	rule := c.composite()
	switch {
	case len(c.Stages) == 0:
		return false
	case rule.Kind == scoring.LastStage:
		return c.Stages[len(c.Stages)-1].belowZero()
	}
	return rule.Normalization == scoring.NormalizeNone && slices.ContainsFunc(c.Stages, Stage.belowZero)
}

// breaksSeries reports whether c cannot be put into its Series, nor the Series
// take its Aggregation with c in it: it adds scores up, where a round nobody was
// in is 0, and c's may be below that.
func (c Competition) breaksSeries() bool {
	return (c.seriesAggregation == AggregateSum || c.seriesAggregation == AggregateBestN) && c.belowZero()
}

// staysInSeries refuses a change that makes c, as it is after it, one its
// Series cannot add up. One that was so before is left as it is.
func (c Competition) staysInSeries(after Competition) error {
	if after.breaksSeries() && !c.breaksSeries() {
		return ErrSeriesAddsScores
	}
	return nil
}

// currentPeriod is the period today is in, else the last one that ended, nil
// when none has begun.
func (sr Series) currentPeriod(today string) *SeriesPeriod {
	var current *SeriesPeriod
	for i, p := range sr.Periods {
		if p.StartsOn <= today {
			current = &sr.Periods[i]
		}
	}
	return current
}

// LeaderboardFilter picks a Series' table: the period of that slug, or a
// Season. Neither is the current period, all the rounds when the Series has
// none that began.
type LeaderboardFilter struct {
	Period   string
	SeasonID *uuid.UUID
}

// periodOf is the period f asks for, the current one on neither, nil for a
// Season and while no period has begun.
func (sr Series) periodOf(f LeaderboardFilter) (*SeriesPeriod, error) {
	switch {
	case f.Period != "" && f.SeasonID != nil:
		return nil, ErrPeriodAndSeason
	case f.Period != "":
		at := slices.IndexFunc(sr.Periods, func(p SeriesPeriod) bool { return p.Slug == f.Period })
		if at < 0 {
			return nil, ErrPeriodNotFound
		}
		return &sr.Periods[at], nil
	case f.SeasonID != nil:
		return nil, nil
	}
	return sr.currentPeriod(time.Now().In(istanbul).Format(time.DateOnly)), nil
}

// counts reports whether the round is of the period and of the Season, each
// unless nil.
func (r Round) counts(period *SeriesPeriod, season *uuid.UUID) bool {
	return (period == nil || r.in(*period)) && (season == nil || r.SeasonID != nil && *r.SeasonID == *season)
}

// SeriesStore keeps the Series. A change of one's settings (CreateSeries,
// UpdateSeries, SetSeriesPeriods, ArchiveSeries, RestoreSeries) writes its row
// in the lifecycle record with it, as a Competition's does.
type SeriesStore interface {
	// CreateSeries writes sr; ErrSeriesSlugTaken when its slug is another's.
	CreateSeries(ctx context.Context, sr Series, by audit.Actor) (Series, error)
	// GetSeries is the Series, archived or not, with its periods
	// (ErrNotFound).
	GetSeries(ctx context.Context, id uuid.UUID) (Series, error)
	// ListSeries are the Series of ownerTeam, all of them on "", by name.
	ListSeries(ctx context.Context, ownerTeam string, visibility lifecycle.Visibility) ([]Series, error)
	// UpdateSeries changes what in gives and nothing else (SeriesInput.apply);
	// ErrNotFound for an archived one, ErrSeriesSlugTaken.
	UpdateSeries(ctx context.Context, id uuid.UUID, in SeriesInput, by audit.Actor) (Series, error)
	// SetSeriesPeriods makes the list the Series' periods. basedOn, unless
	// nil, must be the Series' UpdatedAt (ErrSeriesChanged).
	SetSeriesPeriods(ctx context.Context, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time, by audit.Actor) (Series, error)
	ArchiveSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error
	RestoreSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error
	// SeriesHistory is the Series' lifecycle record, latest first.
	SeriesHistory(ctx context.Context, id uuid.UUID) ([]HistoryEvent, error)
	// SetSeries puts the Competition into the Series (ErrSeriesNotFound when
	// it is archived or gone), or, on nil, out of the one it is in; ErrStatus
	// for a cancelled Competition. from is the Series the caller may take it
	// out of, nil for none: errSeriesMoved when it is in another by now.
	SetSeries(ctx context.Context, competitionID uuid.UUID, from, seriesID *uuid.UUID, by audit.Actor) (Competition, error)
	// Rounds are the Series' rounds that count, in the order of their
	// Events' start, one without a date last.
	Rounds(ctx context.Context, seriesID uuid.UUID) ([]Round, error)
	// SetSeriesNameHidden marks every Ticket of the person in the Series, or
	// takes the marks off, with one row in the Series' lifecycle record. No
	// row when hiding finds every one marked, or showing finds the name not
	// hidden; a Ticket whose name another one's mark hides is still marked,
	// and that is a row. ErrNotFound for an Entrant of no
	// Competition of the Series or a Ticket that is not the Entrant's,
	// ErrPersonUnknown (hiding only).
	SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error
	// roundRows are the rounds' published rows, in the rounds' order.
	roundRows(ctx context.Context, rounds []Round) ([][]roundRow, error)
}

// resource is what a decision on the Series reads: its Owner team alone, no
// Event's Co-organizers.
func (sr Series) resource() authz.Resource {
	return authz.Resource{Type: authz.TypeCompetition, OwnerTeam: sr.OwnerTeam}
}

func (s *service) seriesActor(p authz.Principal, sr Series) audit.Actor {
	return audit.Actor{ID: lifecycle.ActorID(p.ID), Basis: string(s.authz.CompetitionBasis(p, sr.resource()))}
}

// ofSeries is sr with what the caller may do and who sees it.
func (s *service) ofSeries(p authz.Principal, sr Series) Series {
	sr.Can = SeriesCan{
		Manage:    s.authz.Allow(p, sr.resource(), authz.Delete),
		Attach:    s.authz.Allow(p, sr.resource(), authz.Create),
		HideNames: s.authz.Allow(p, sr.resource(), authz.Delete),
	}
	sr.PublicPage = seriesPage(sr, !s.publicOff)
	return sr
}

// loadSeries is a Series the caller may act on. Its settings are the
// organizers' own (Delete), as archiving a Competition is: never a member's
// through the Team's setting.
func (s *service) loadSeries(ctx context.Context, p authz.Principal, id uuid.UUID, action authz.Action, includeArchived bool) (Series, error) {
	sr, err := s.store.GetSeries(ctx, id)
	if err != nil {
		return Series{}, err
	}
	if sr.ArchivedAt != nil && !includeArchived {
		return Series{}, ErrNotFound
	}
	if !s.authz.Allow(p, sr.resource(), action) {
		return Series{}, ErrForbidden
	}
	return s.ofSeries(p, sr), nil
}

func (s *service) CreateSeries(ctx context.Context, p authz.Principal, in SeriesInput) (Series, error) {
	team, err := s.teams.Check(in.OwnerTeam)
	if err != nil {
		return Series{}, err
	}
	if team == "" {
		return Series{}, ErrOwnerTeamRequired
	}
	sr := Series{OwnerTeam: team, Aggregation: AggregateSum, TieRule: SeriesTieShared,
		RankPoints: []scoring.Points{}, ScorePresets: []scoring.Points{}}
	if !s.authz.Allow(p, sr.resource(), authz.Delete) {
		return Series{}, ErrForbidden
	}
	if in.Name == nil {
		return Series{}, ErrNameRequired
	}
	if err := in.clean(); err != nil {
		return Series{}, err
	}
	if sr, _, err = in.apply(sr); err != nil {
		return Series{}, err
	}
	base := plainSlug(sr.Name, "seri")
	if in.Slug == nil {
		sr.Slug = base
	}
	by := s.seriesActor(p, sr)
	created, err := s.store.CreateSeries(ctx, sr, by)
	if in.Slug == nil && errors.Is(err, ErrSeriesSlugTaken) {
		sr.Slug = randomSlug(base)
		created, err = s.store.CreateSeries(ctx, sr, by)
	}
	if err != nil {
		return Series{}, err
	}
	return s.ofSeries(p, created), nil
}

// ListSeries are the Series the caller may read; none is an empty list.
func (s *service) ListSeries(ctx context.Context, p authz.Principal, ownerTeam string, visibility lifecycle.Visibility) ([]Series, error) {
	out := []Series{}
	if !dbText(ownerTeam) {
		return out, nil
	}
	all, err := s.store.ListSeries(ctx, ownerTeam, visibility)
	if err != nil {
		return nil, err
	}
	for _, sr := range all {
		if s.authz.Allow(p, sr.resource(), authz.Read) {
			out = append(out, s.ofSeries(p, sr))
		}
	}
	return out, nil
}

func (s *service) GetSeries(ctx context.Context, p authz.Principal, id uuid.UUID) (Series, error) {
	return s.loadSeries(ctx, p, id, authz.Read, false)
}

func (s *service) UpdateSeries(ctx context.Context, p authz.Principal, id uuid.UUID, in SeriesInput) (Series, error) {
	sr, err := s.loadSeries(ctx, p, id, authz.Delete, false)
	if err != nil {
		return Series{}, err
	}
	if err := in.clean(); err != nil {
		return Series{}, err
	}
	updated, err := s.store.UpdateSeries(ctx, id, in, s.seriesActor(p, sr))
	if err != nil {
		return Series{}, err
	}
	return s.ofSeries(p, updated), nil
}

func (s *service) SetSeriesPeriods(ctx context.Context, p authz.Principal, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time) (Series, error) {
	sr, err := s.loadSeries(ctx, p, id, authz.Delete, false)
	if err != nil {
		return Series{}, err
	}
	clean, err := cleanPeriods(periods)
	if err != nil {
		return Series{}, err
	}
	updated, err := s.store.SetSeriesPeriods(ctx, id, clean, basedOn, s.seriesActor(p, sr))
	if err != nil {
		return Series{}, err
	}
	return s.ofSeries(p, updated), nil
}

func (s *service) ArchiveSeries(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	sr, err := s.loadSeries(ctx, p, id, authz.Delete, true)
	if err != nil {
		return err
	}
	return s.store.ArchiveSeries(ctx, id, s.seriesActor(p, sr))
}

func (s *service) RestoreSeries(ctx context.Context, p authz.Principal, id uuid.UUID) (Series, error) {
	sr, err := s.loadSeries(ctx, p, id, authz.Delete, true)
	if err != nil {
		return Series{}, err
	}
	if err := s.store.RestoreSeries(ctx, id, s.seriesActor(p, sr)); err != nil {
		return Series{}, err
	}
	return s.loadSeries(ctx, p, id, authz.Delete, false)
}

func (s *service) SeriesHistory(ctx context.Context, p authz.Principal, id uuid.UUID) ([]HistoryEvent, error) {
	if _, err := s.loadSeries(ctx, p, id, authz.Read, false); err != nil {
		return nil, err
	}
	return s.store.SeriesHistory(ctx, id)
}

// sameTeams refuses a Competition of an Event outside the Series' Owner team
// and its Sub-teams.
func (s *service) sameTeams(sr Series, eventTeam string) error {
	within, err := s.teams.Within(eventTeam, sr.OwnerTeam)
	if err == nil && !within {
		return ErrSeriesOwnerMismatch
	}
	return err
}

func (s *service) CreateInSeries(ctx context.Context, p authz.Principal, seriesID, eventID uuid.UUID, name string) (Competition, error) {
	sr, err := s.loadSeries(ctx, p, seriesID, authz.Create, false)
	if err != nil {
		return Competition{}, err
	}
	ev, err := s.eventFor(ctx, p, eventID)
	if err != nil {
		return Competition{}, err
	}
	if err := s.allow(p, ev, authz.Create); err != nil {
		return Competition{}, err
	}
	if err := s.sameTeams(sr, ev.OwnerTeam); err != nil {
		return Competition{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = ev.Name
	}
	return s.create(ctx, p, ev, CreateInput{Name: name}, &sr.ID)
}

// SetSeries decides again when someone else moves the Competition between
// the decision and the write: the right to take it out is asked on the
// Series it is in when it is written.
func (s *service) SetSeries(ctx context.Context, p authz.Principal, id uuid.UUID, seriesID *uuid.UUID) (Competition, error) {
	for range 3 {
		c, err := s.setSeries(ctx, p, id, seriesID)
		if !errors.Is(err, errSeriesMoved) {
			return c, err
		}
	}
	return Competition{}, ErrConflict
}

func (s *service) setSeries(ctx context.Context, p authz.Principal, id uuid.UUID, seriesID *uuid.UUID) (Competition, error) {
	c, ev, err := s.fetch(ctx, p, id, false)
	if err != nil {
		return Competition{}, err
	}
	if err := s.allow(p, ev, authz.Create); err != nil {
		return Competition{}, err
	}
	// Taking a round out changes the Series it leaves, so it asks the same
	// right there.
	if c.SeriesID != nil && !sameSeries(c.SeriesID, seriesID) {
		if _, err := s.loadSeries(ctx, p, *c.SeriesID, authz.Create, true); err != nil {
			return Competition{}, err
		}
	}
	if seriesID != nil {
		sr, err := s.loadSeries(ctx, p, *seriesID, authz.Create, false)
		if errors.Is(err, ErrNotFound) {
			return Competition{}, ErrSeriesNotFound
		}
		if err != nil {
			return Competition{}, err
		}
		if err := s.sameTeams(sr, ev.OwnerTeam); err != nil {
			return Competition{}, err
		}
	}
	moved, err := s.store.SetSeries(ctx, c.ID, c.SeriesID, seriesID, s.actor(p, ev))
	return s.answer(ctx, s.of(p, ev, moved), moved, err)
}

func (s *service) SeriesLeaderboard(ctx context.Context, p authz.Principal, id uuid.UUID, f LeaderboardFilter) (SeriesLeaderboard, error) {
	sr, err := s.loadSeries(ctx, p, id, authz.Read, false)
	if err != nil {
		return SeriesLeaderboard{}, err
	}
	out := SeriesLeaderboard{SeriesID: sr.ID, SeasonID: f.SeasonID, Aggregation: sr.Aggregation, TieRule: sr.TieRule}
	if out.Period, err = sr.periodOf(f); err != nil {
		return SeriesLeaderboard{}, err
	}
	all, err := s.store.Rounds(ctx, sr.ID)
	if err != nil {
		return SeriesLeaderboard{}, err
	}
	out.Competitions = []Round{}
	for _, r := range all {
		if len(sr.Periods) > 0 && !slices.ContainsFunc(sr.Periods, r.in) {
			out.OutsidePeriods++
		}
		if r.counts(out.Period, f.SeasonID) {
			out.Competitions = append(out.Competitions, r)
		}
	}
	rows, err := s.store.roundRows(ctx, out.Competitions)
	if err != nil {
		return SeriesLeaderboard{}, err
	}
	out.Rows = sr.table(rows)
	return out, nil
}
