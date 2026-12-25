package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// agcTree is AGC with one Sub-team, and WEBLAB beside it.
type agcTree struct{}

var agcTreePaths = map[string]string{
	"AGC":     "/UYELER/ARGE/ALGOLAB/AGC",
	"AGCGENC": "/UYELER/ARGE/ALGOLAB/AGC/AGCGENC",
	"WEBLAB":  "/UYELER/ARGE/WEBLAB",
}

func (agcTree) TeamPath(team string) (string, bool) {
	path, ok := agcTreePaths[strings.ToUpper(team)]
	return path, ok
}

func (agcTree) SubTeams(path string) []string {
	out := []string{}
	for team, p := range agcTreePaths {
		if strings.HasPrefix(p, path+"/") {
			out = append(out, team)
		}
	}
	return out
}

// withTeams is f with its service reading agcTree and AGC's member setting on.
func (f fixture) withTeams() fixture {
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})),
		competition.WithOwnerTeams(ownerteam.New(agcTree{}, authz.DefaultPolicy())))
	return f
}

func (f fixture) series(t *testing.T) competition.Series {
	t.Helper()
	sr, err := f.svc.CreateSeries(t.Context(), agcLeader, competition.SeriesInput{OwnerTeam: "AGC", Name: new("AGC")})
	if err != nil {
		t.Fatal(err)
	}
	return sr
}

// player is who takes part in a week: a registered person or a guest.
type player struct {
	owner              *uuid.UUID
	first, last, email string
}

func (f fixture) person(t *testing.T, first, last string) player {
	t.Helper()
	return player{owner: f.registered(t, first, last).OwnerID}
}

type weekScore struct {
	who    player
	points float64
}

// week is a published round of the Series: an Event of its own that starts at
// start, with a Competition opened in the Series.
func (f fixture) week(t *testing.T, seriesID uuid.UUID, ev event.Event, scores ...weekScore) (competition.Competition, []competition.Entrant) {
	t.Helper()
	ctx := t.Context()
	if ev.OwnerTeam == "" {
		ev.OwnerTeam = "AGC"
	}
	ev.Name, ev.Location = "AGC "+uuid.NewString()[:4], "YTÜ"
	created, err := f.events.Create(ctx, ev)
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.svc.CreateInSeries(ctx, ykMember, seriesID, created.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != created.Name || c.SeriesID == nil || *c.SeriesID != seriesID {
		t.Fatalf("created in the series: %+v", c)
	}
	ids := []uuid.UUID{}
	for _, s := range scores {
		tk := ticket.Ticket{EventID: created.ID, TicketType: ticket.Registered, OwnerID: s.who.owner}
		if s.who.owner == nil {
			tk = ticket.Ticket{EventID: created.ID, TicketType: ticket.Guest, GuestFirstName: s.who.first, GuestLastName: s.who.last, GuestEmail: s.who.email}
		}
		if tk, err = f.tickets.Create(ctx, tk); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tk.ID)
	}
	entrants, err := f.svc.AddEntrants(ctx, ykMember, c.ID, ids)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range scores {
		if _, err := f.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: entrants[i].ID, Points: pts(s.points)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.Start(ctx, ykMember, c.ID); err != nil {
		t.Fatal(err)
	}
	f.publish(t, c.ID, "")
	return c, entrants
}

// board is the Series' table as "rank name total rounds".
func (f fixture) board(t *testing.T, id uuid.UUID, filter competition.LeaderboardFilter) (competition.SeriesLeaderboard, []string) {
	t.Helper()
	board, err := f.svc.SeriesLeaderboard(t.Context(), agcLeader, id, filter)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(board.Rows))
	for _, r := range board.Rows {
		out = append(out, fmt.Sprintf("%d %s %s %d", r.Rank, r.DisplayName, r.Total, r.Rounds))
	}
	return board, out
}

func wantBoard(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func istanbulTime(t *testing.T, raw string) *time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, raw+"+03:00")
	if err != nil {
		t.Fatal(err)
	}
	return &at
}

func TestServiceSeriesAggregation(t *testing.T) {
	t.Parallel()
	runSeriesAggregation(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesAggregation(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesAggregation(t, f)
}

func runSeriesAggregation(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	if sr.Slug != "agc" || sr.Aggregation != competition.AggregateSum || sr.TieRule != competition.SeriesTieShared || sr.Public ||
		!sr.Can.Manage || !sr.Can.Attach || sr.RankPoints == nil || sr.ScorePresets == nil || sr.Periods == nil {
		t.Fatalf("defaults %+v", sr)
	}
	ada, linus, grace := f.person(t, "Ada", "Lovelace"), f.person(t, "Linus", "Torvalds"), f.person(t, "Grace", "Hopper")
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 50}, weekScore{linus, 40}, weekScore{grace, 35})
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-08T18:00:00")}, weekScore{ada, 30}, weekScore{linus, 30})
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-15T18:00:00")}, weekScore{linus, 10})

	places := []scoring.Points{pts(25), pts(18.5), pts(15)}
	first := []scoring.Points{pts(25)}
	for _, tt := range []struct {
		name string
		in   competition.SeriesInput
		want []string
	}{
		{"sum, shared", competition.SeriesInput{}, []string{"1 Ada Lovelace 80 2", "1 Linus Torvalds 80 3", "3 Grace Hopper 35 1"}},
		{"sum, more rounds", competition.SeriesInput{TieRule: new(competition.SeriesTieMoreRounds)},
			[]string{"1 Linus Torvalds 80 3", "2 Ada Lovelace 80 2", "3 Grace Hopper 35 1"}},
		{"best 2", competition.SeriesInput{TieRule: new(competition.SeriesTieShared), Aggregation: new(competition.AggregateBestN), BestN: new(2)},
			[]string{"1 Ada Lovelace 80 2", "2 Linus Torvalds 70 3", "3 Grace Hopper 35 1"}},
		{"best 1", competition.SeriesInput{BestN: new(1)}, []string{"1 Ada Lovelace 50 2", "2 Linus Torvalds 40 3", "3 Grace Hopper 35 1"}},
		{"rank points", competition.SeriesInput{Aggregation: new(competition.AggregateRankPoints), RankPoints: &places},
			[]string{"1 Linus Torvalds 68.5 3", "2 Ada Lovelace 50 2", "3 Grace Hopper 15 1"}},
		{"a place past the table", competition.SeriesInput{RankPoints: &first},
			[]string{"1 Ada Lovelace 50 2", "1 Linus Torvalds 50 3", "3 Grace Hopper 0 1"}},
		{"awards", competition.SeriesInput{Aggregation: new(competition.AggregateCountAwards)},
			[]string{"1 Ada Lovelace 0 2", "1 Linus Torvalds 0 3", "1 Grace Hopper 0 1"}},
	} {
		if _, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, tt.in); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		_, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
		wantBoard(t, tt.name, got, tt.want...)
	}
}

func TestServiceSeriesCountsPublishedResults(t *testing.T) {
	t.Parallel()
	runSeriesCountsPublishedResults(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesCountsPublishedResults(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesCountsPublishedResults(t, f)
}

// Only the last published version of a Competition counts, and only while the
// Competition and its Event are to be seen.
func runSeriesCountsPublishedResults(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	ada := f.person(t, "Ada", "Lovelace")
	one, entrants := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 50})
	two, _ := f.week(t, sr.ID, event.Event{}, weekScore{ada, 7})

	total := func(what, want string, rounds int) {
		t.Helper()
		board, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
		if want == "" {
			wantBoard(t, what, got)
		} else {
			wantBoard(t, what, got, want)
		}
		if len(board.Competitions) != rounds {
			t.Errorf("%s: %d competitions, want %d", what, len(board.Competitions), rounds)
		}
	}
	total("two rounds", "1 Ada Lovelace 57 2", 2)
	score := latest(t, f, one.ID, entrants[0].ID)
	if _, err := f.svc.SetScore(ctx, agcLeader, one.ID, competition.ScoreInput{EntrantID: entrants[0].ID, ReplacesID: &score.ID, Points: pts(60), Reason: "Yanlış"}); err != nil {
		t.Fatal(err)
	}
	total("an unpublished correction", "1 Ada Lovelace 57 2", 2)
	f.publish(t, one.ID, "Puan düzeltildi")
	total("the second version", "1 Ada Lovelace 67 2", 2)
	if _, err := f.svc.Update(ctx, agcLeader, two.ID, competition.UpdateInput{PublicResults: new(false)}); err != nil {
		t.Fatal(err)
	}
	total("a result not for the public", "1 Ada Lovelace 67 2", 2)
	if err := f.svc.Archive(ctx, agcLeader, two.ID); err != nil {
		t.Fatal(err)
	}
	total("an archived round", "1 Ada Lovelace 60 1", 1)
	if err := f.events.Archive(ctx, one.EventID, nil); err != nil {
		t.Fatal(err)
	}
	total("a round of an archived event", "", 0)
	if _, err := f.svc.Restore(ctx, agcLeader, two.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetSeries(ctx, agcLeader, two.ID, nil); err != nil {
		t.Fatal(err)
	}
	total("a round taken out", "", 0)
	if _, err := f.svc.SetSeries(ctx, agcLeader, two.ID, &sr.ID); err != nil {
		t.Fatal(err)
	}
	total("put back", "1 Ada Lovelace 7 1", 1)
	if _, err := f.svc.Cancel(ctx, agcLeader, two.ID, "Geçersiz"); err != nil {
		t.Fatal(err)
	}
	total("a cancelled round", "", 0)
	if _, err := f.svc.SetSeries(ctx, agcLeader, two.ID, nil); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("a cancelled competition's series: %v", err)
	}
}

func TestServiceSeriesMatchesPeople(t *testing.T) {
	t.Parallel()
	runSeriesMatchesPeople(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesMatchesPeople(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesMatchesPeople(t, f)
}

// A guest is one person over the weeks by their e-mail, which is in no
// answer; a name that is hidden or gone matches nobody.
func runSeriesMatchesPeople(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	ada := f.person(t, "Ada", "Lovelace")
	grace, graceAgain := player{first: "Grace", last: "Hopper", email: "grace@example.test"}, player{first: "Grace B.", last: "Hopper", email: " Grace@Example.TEST"}
	other := player{first: "Grace", last: "Hopper", email: "other@example.test"}
	_, first := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 50}, weekScore{grace, 40}, weekScore{other, 30})
	c, _ := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2026-10-08T18:00:00")}, weekScore{ada, 5}, weekScore{graceAgain, 4})
	board, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "matched", got, "1 Ada Lovelace 55 2", "2 Grace B. Hopper 44 2", "3 Grace Hopper 30 1")
	raw, err := json.Marshal(board)
	if err != nil || strings.Contains(strings.ToLower(string(raw)), "example.test") || strings.Contains(string(raw), ada.owner.String()) {
		t.Errorf("the answer names a person's e-mail or account: %s %v", raw, err)
	}

	if err := f.svc.HideName(ctx, agcLeader, first[1].CompetitionID, first[1].ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	_, got = f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "a hidden name", got, "1 Ada Lovelace 55 2", "2 Gizli yarışmacı 40 1", "3 Grace Hopper 30 1", "4 Grace B. Hopper 4 1")
	if _, err := f.users.RequestDeletion(ctx, *ada.owner, nil); err != nil {
		t.Fatal(err)
	}
	board, got = f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "an account being deleted", got, "1 Silinmiş kullanıcı 50 1", "2 Gizli yarışmacı 40 1", "3 Grace Hopper 30 1",
		"4 Silinmiş kullanıcı 5 1", "5 Grace B. Hopper 4 1")
	if board.Rows[0].NameState != competition.NameErased || board.Rows[1].NameState != competition.NameHidden {
		t.Errorf("name states %+v", board.Rows)
	}
	if c.ScorePresets == nil {
		t.Error("score presets are null")
	}
}

func TestServiceSeriesPeriods(t *testing.T) {
	t.Parallel()
	season := uuid.New()
	runSeriesPeriods(t, newFixture(t, memoryStore), season)
}

func TestPostgresSeriesPeriods(t *testing.T) {
	f, pool := postgresFixture(t)
	season := uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, '2026-27', '2026-09-01', '2027-08-31')`, season); err != nil {
		t.Fatal(err)
	}
	runSeriesPeriods(t, f, season)
}

// A round falls in the period its Event's first day is in, in Istanbul; a
// Season is the Event's.
func runSeriesPeriods(t *testing.T, f fixture, season uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	ada := f.person(t, "Ada", "Lovelace")
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2020-01-31T23:30:00"), SeasonID: &season}, weekScore{ada, 1})
	f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2020-02-01T00:30:00")}, weekScore{ada, 10})
	f.week(t, sr.ID, event.Event{SeasonID: &season}, weekScore{ada, 100})

	board, got := f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "no periods", got, "1 Ada Lovelace 111 3")
	if board.OutsidePeriods != 0 || board.Period != nil || board.Competitions[0].StartsAt == nil || board.Competitions[2].StartsAt != nil {
		t.Errorf("no periods: %+v", board)
	}
	periods := []competition.SeriesPeriod{
		{Name: " Gelecek ", StartsOn: "2999-01-01", EndsOn: "2999-06-30"},
		{Name: "2020 Bahar", StartsOn: "2020-02-01", EndsOn: "2020-06-30"},
		{Name: "2019 Güz", Slug: "guz", StartsOn: "2019-09-01", EndsOn: "2020-01-31"},
	}
	updated, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, periods, &sr.UpdatedAt)
	want := []competition.SeriesPeriod{
		{Slug: "guz", Name: "2019 Güz", StartsOn: "2019-09-01", EndsOn: "2020-01-31"},
		{Slug: "2020-bahar", Name: "2020 Bahar", StartsOn: "2020-02-01", EndsOn: "2020-06-30"},
		{Slug: "gelecek", Name: "Gelecek", StartsOn: "2999-01-01", EndsOn: "2999-06-30"},
	}
	if err != nil || !slices.Equal(updated.Periods, want) {
		t.Fatalf("periods %+v %v", updated.Periods, err)
	}
	// The list of someone who read the Series before that would undo it.
	for _, late := range [][]competition.SeriesPeriod{{periods[1]}, want} {
		if _, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, late, &sr.UpdatedAt); !errors.Is(err, competition.ErrSeriesChanged) {
			t.Errorf("based on the series before: %v", err)
		}
	}
	board, got = f.board(t, sr.ID, competition.LeaderboardFilter{Period: "guz"})
	wantBoard(t, "the last day, late", got, "1 Ada Lovelace 1 1")
	if board.Period == nil || board.Period.Slug != "guz" || board.SeasonID != nil || board.OutsidePeriods != 1 {
		t.Errorf("period %+v", board.Period)
	}
	// Without a period: the one that began last.
	board, got = f.board(t, sr.ID, competition.LeaderboardFilter{})
	wantBoard(t, "the current period", got, "1 Ada Lovelace 10 1")
	if board.Period == nil || board.Period.Slug != "2020-bahar" {
		t.Errorf("current period %+v", board.Period)
	}
	board, got = f.board(t, sr.ID, competition.LeaderboardFilter{SeasonID: &season})
	wantBoard(t, "the season", got, "1 Ada Lovelace 101 2")
	if board.Period != nil || board.SeasonID == nil || board.OutsidePeriods != 1 {
		t.Errorf("season %+v", board)
	}
	_, got = f.board(t, sr.ID, competition.LeaderboardFilter{SeasonID: new(uuid.New())})
	wantBoard(t, "another season", got)
	if _, err := f.svc.SeriesLeaderboard(ctx, agcLeader, sr.ID, competition.LeaderboardFilter{Period: "yok"}); !errors.Is(err, competition.ErrPeriodNotFound) {
		t.Errorf("unknown period: %v", err)
	}
	if _, err := f.svc.SeriesLeaderboard(ctx, agcLeader, sr.ID, competition.LeaderboardFilter{Period: "guz", SeasonID: &season}); !errors.Is(err, competition.ErrPeriodAndSeason) {
		t.Errorf("both: %v", err)
	}

	for name, tt := range map[string]struct {
		periods []competition.SeriesPeriod
		index   int
		reason  competition.InvalidReason
	}{
		"no name":  {[]competition.SeriesPeriod{periods[0], {Name: " ", StartsOn: "2021-01-01", EndsOn: "2021-01-02"}}, 1, competition.ErrNameRequired},
		"backward": {[]competition.SeriesPeriod{{Name: "x", StartsOn: "2021-01-02", EndsOn: "2021-01-01"}}, 0, competition.ErrPeriodDates},
		"no day":   {[]competition.SeriesPeriod{{Name: "x", StartsOn: "2021-02-30", EndsOn: "2021-03-01"}}, 0, competition.ErrPeriodDates},
		"bad slug": {[]competition.SeriesPeriod{{Name: "x", Slug: "Güz", StartsOn: "2021-01-01", EndsOn: "2021-01-02"}}, 0, competition.ErrSlugInvalid},
		"same slug": {[]competition.SeriesPeriod{{Name: "a", Slug: "guz", StartsOn: "2021-01-01", EndsOn: "2021-01-02"}, {Name: "b", Slug: "guz", StartsOn: "2022-01-01", EndsOn: "2022-01-02"}},
			1, competition.ErrPeriodSlugTaken},
		"one shared day": {[]competition.SeriesPeriod{{Name: "b", StartsOn: "2021-01-05", EndsOn: "2021-01-09"}, {Name: "a", StartsOn: "2021-01-01", EndsOn: "2021-01-05"}},
			1, competition.ErrPeriodOverlap},
	} {
		_, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, tt.periods, nil)
		var refused *competition.PeriodError
		if !errors.As(err, &refused) || refused.Index != tt.index || refused.Reason != tt.reason {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err = f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, make([]competition.SeriesPeriod, competition.MaxSeriesPeriods+1), nil)
	wantInvalidReason(t, err, competition.ErrTooManyPeriods)
	if got, err := f.svc.GetSeries(ctx, agcLeader, sr.ID); err != nil || !slices.Equal(got.Periods, want) {
		t.Errorf("a refused list changed the periods: %+v %v", got.Periods, err)
	}
	// Two periods of a name without slugs: each gets one of its own, and
	// one given elsewhere in the list stays as it is.
	again, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, []competition.SeriesPeriod{
		{Name: "Güz", StartsOn: "2021-09-01", EndsOn: "2022-01-31"},
		{Name: "GUZ", StartsOn: "2022-09-01", EndsOn: "2023-01-31"},
		{Name: "Eski", Slug: "guz-2", StartsOn: "2020-09-01", EndsOn: "2021-01-31"},
	}, nil)
	slugs := []string{}
	for _, p := range again.Periods {
		slugs = append(slugs, p.Slug)
	}
	if err != nil || !slices.Equal(slugs, []string{"guz-2", "guz", "guz-3"}) {
		t.Errorf("slugs %v %v", slugs, err)
	}
	// None of the three rounds is in these.
	if board, _ := f.board(t, sr.ID, competition.LeaderboardFilter{}); board.OutsidePeriods != 3 || len(board.Competitions) != 0 {
		t.Errorf("all outside: %d of %+v", board.OutsidePeriods, board.Competitions)
	}
	if got, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, nil, nil); err != nil || len(got.Periods) != 0 {
		t.Errorf("an empty list: %+v %v", got.Periods, err)
	}
}

func TestServiceSeriesTeamsAndAuthority(t *testing.T) {
	t.Parallel()
	runSeriesTeamsAndAuthority(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesTeamsAndAuthority(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesTeamsAndAuthority(t, f)
}

func runSeriesTeamsAndAuthority(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	weblab := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	if _, _, err := f.users.Upsert(ctx, user.User{ID: uuid.MustParse(weblab.ID), Email: weblab.ID + "@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	forbidden := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", what, err)
		}
	}

	// The setting lets a member put rounds in, not change the Series.
	for who, p := range map[string]authz.Principal{"member": agcMember, "another team's leader": weblab} {
		_, err := f.svc.CreateSeries(ctx, p, competition.SeriesInput{OwnerTeam: "AGC", Name: new("x")})
		forbidden(who+" creates", err)
		_, err = f.svc.UpdateSeries(ctx, p, sr.ID, competition.SeriesInput{Name: new("x")})
		forbidden(who+" edits", err)
		_, err = f.svc.SetSeriesPeriods(ctx, p, sr.ID, nil, nil)
		forbidden(who+" writes periods", err)
		forbidden(who+" archives", f.svc.ArchiveSeries(ctx, p, sr.ID))
		_, err = f.svc.RestoreSeries(ctx, p, sr.ID)
		forbidden(who+" restores", err)
	}
	if got, err := f.svc.GetSeries(ctx, agcMember, sr.ID); err != nil || got.Can.Manage || !got.Can.Attach {
		t.Errorf("a member reads: %+v %v", got.Can, err)
	}
	c, err := f.svc.CreateInSeries(ctx, agcMember, sr.ID, f.event.ID, " AGC Finali ")
	if err != nil || c.Name != "AGC Finali" || c.Status != competition.StatusDraft || !c.Can.AttachSeries || len(c.Stages) != 1 {
		t.Fatalf("a member's shortcut: %+v %v", c, err)
	}
	if c, err = f.svc.SetSeries(ctx, agcMember, c.ID, nil); err != nil || c.SeriesID != nil || !c.Can.AttachSeries {
		t.Errorf("a member takes it out: %+v %v", c, err)
	}
	if c, err = f.svc.SetSeries(ctx, agcMember, c.ID, &sr.ID); err != nil || c.SeriesID == nil {
		t.Errorf("a member puts it back: %+v %v", c, err)
	}
	_, err = f.svc.GetSeries(ctx, weblab, sr.ID)
	forbidden("another team's leader reads", err)
	_, err = f.svc.SeriesLeaderboard(ctx, weblab, sr.ID, competition.LeaderboardFilter{})
	forbidden("another team's leader reads the table", err)
	_, err = f.svc.SeriesHistory(ctx, weblab, sr.ID)
	forbidden("another team's leader reads the history", err)

	// The Event's organizer needs the Series' side too, and the other way.
	event := func(team string) uuid.UUID {
		t.Helper()
		ev, err := f.events.Create(ctx, eventOf(team))
		if err != nil {
			t.Fatal(err)
		}
		return ev.ID
	}
	weblabEvent := event("WEBLAB")
	theirs, err := f.svc.Create(ctx, weblab, weblabEvent, competition.CreateInput{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.SetSeries(ctx, weblab, theirs.ID, &sr.ID)
	forbidden("another team's competition into the series", err)
	_, err = f.svc.CreateInSeries(ctx, agcLeader, sr.ID, weblabEvent, "")
	forbidden("into another team's event", err)

	// Privileged may do both, and the teams still have to match.
	mismatch := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, competition.ErrSeriesOwnerMismatch) {
			t.Errorf("%s: %v, want ErrSeriesOwnerMismatch", what, err)
		}
	}
	_, err = f.svc.CreateInSeries(ctx, ykMember, sr.ID, weblabEvent, "")
	mismatch("another team's event", err)
	_, err = f.svc.SetSeries(ctx, ykMember, theirs.ID, &sr.ID)
	mismatch("another team's competition", err)
	clubs, err := f.svc.CreateInSeries(ctx, ykMember, sr.ID, event(""), "")
	mismatch("an event of no team", err)
	if clubs.ID != uuid.Nil {
		t.Errorf("written: %+v", clubs)
	}
	sub, err := f.svc.CreateInSeries(ctx, ykMember, sr.ID, event("AGCGENC"), "")
	if err != nil || sub.SeriesID == nil || sub.OwnerTeam != "AGCGENC" {
		t.Errorf("a sub-team's event: %+v %v", sub, err)
	}
	// A repeated copy request answers for the copy as it is now: in the team
	// above's Series, which the sub-team's leader may not take it out of.
	gencLeader := authz.Principal{ID: "55555555-5555-5555-5555-555555555555", Groups: []string{"/UYELER/ARGE/ALGOLAB/AGCGENC/LIDERLER"}}
	if _, _, err := f.users.Upsert(ctx, user.User{ID: uuid.MustParse(gencLeader.ID), Email: gencLeader.ID + "@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	gencEvent := event("AGCGENC")
	source, err := f.svc.Create(ctx, gencLeader, gencEvent, competition.CreateInput{Name: "Hafta 1"})
	if err != nil {
		t.Fatal(err)
	}
	again := competition.CopyInput{ID: uuid.New(), SourceID: source.ID}
	copied, _, err := f.svc.Copy(ctx, gencLeader, gencEvent, again)
	if err != nil || copied.SeriesID != nil || copied.ScorePresets == nil || !copied.Can.AttachSeries {
		t.Fatalf("a copy: %+v %v", copied, err)
	}
	if _, err := f.svc.SetSeries(ctx, ykMember, copied.ID, &sr.ID); err != nil {
		t.Fatal(err)
	}
	if copied, _, err = f.svc.Copy(ctx, gencLeader, gencEvent, again); err != nil || copied.SeriesID == nil || copied.Can.AttachSeries {
		t.Errorf("the copy in the team above's series: %+v %v", copied, err)
	}
	genc, err := f.svc.CreateSeries(ctx, ykMember, competition.SeriesInput{OwnerTeam: "agcgenc", Name: new("AGC Genç")})
	if err != nil || genc.OwnerTeam != "AGCGENC" {
		t.Fatalf("a sub-team's series: %+v %v", genc, err)
	}
	_, err = f.svc.SetSeries(ctx, ykMember, c.ID, &genc.ID)
	mismatch("the team above into a sub-team's series", err)

	if _, err := f.svc.SetSeries(ctx, ykMember, c.ID, new(uuid.New())); !errors.Is(err, competition.ErrSeriesNotFound) {
		t.Errorf("no such series: %v", err)
	}
	if _, err := f.svc.CreateInSeries(ctx, ykMember, sr.ID, uuid.New(), ""); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("no such event: %v", err)
	}
	list := func(p authz.Principal, team string) []string {
		t.Helper()
		all, err := f.svc.ListSeries(ctx, p, team, lifecycle.CurrentOnly)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, s := range all {
			names = append(names, s.Name)
		}
		return names
	}
	if got := list(ykMember, ""); !slices.Equal(got, []string{"AGC", "AGC Genç"}) {
		t.Errorf("all: %v", got)
	}
	if got := list(ykMember, "AGCGENC"); !slices.Equal(got, []string{"AGC Genç"}) {
		t.Errorf("one team's: %v", got)
	}
	if got := list(agcLeader, ""); !slices.Contains(got, "AGC") {
		t.Errorf("the leader's: %v", got)
	}
	if got := list(weblab, ""); len(got) != 0 {
		t.Errorf("another team's leader's: %v", got)
	}
	if got := list(ykMember, "\xff"); len(got) != 0 {
		t.Errorf("a code that is no text: %v", got)
	}
}

func eventOf(team string) event.Event {
	return event.Event{Name: "Etkinlik", Location: "YTÜ", OwnerTeam: team}
}

func TestServiceSeriesSettings(t *testing.T) {
	t.Parallel()
	runSeriesSettings(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesSettings(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesSettings(t, f)
}

func runSeriesSettings(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	presets := []scoring.Points{pts(30), pts(50.5)}
	sr, err := f.svc.CreateSeries(ctx, agcLeader, competition.SeriesInput{OwnerTeam: " agc ", Name: new(" AGC "), ScorePresets: &presets})
	if err != nil || sr.OwnerTeam != "AGC" || sr.Name != "AGC" || !slices.Equal(sr.ScorePresets, presets) {
		t.Fatalf("created %+v %v", sr, err)
	}
	again, err := f.svc.CreateSeries(ctx, agcLeader, competition.SeriesInput{OwnerTeam: "AGC", Name: new("AGC")})
	if err != nil || !strings.HasPrefix(again.Slug, "agc-") {
		t.Fatalf("the same name: %+v %v", again, err)
	}
	if _, err := f.svc.CreateSeries(ctx, agcLeader, competition.SeriesInput{OwnerTeam: "AGC", Name: new("x"), Slug: new("agc")}); !errors.Is(err, competition.ErrSeriesSlugTaken) {
		t.Errorf("a taken slug: %v", err)
	}
	if _, err := f.svc.UpdateSeries(ctx, agcLeader, again.ID, competition.SeriesInput{Slug: new("agc")}); !errors.Is(err, competition.ErrSeriesSlugTaken) {
		t.Errorf("a change to a taken slug: %v", err)
	}
	var team *ownerteam.Error
	if _, err := f.svc.CreateSeries(ctx, ykMember, competition.SeriesInput{OwnerTeam: "YOK", Name: new("x")}); !errors.As(err, &team) {
		t.Errorf("an unknown team: %v", err)
	}
	_, err = f.svc.CreateSeries(ctx, ykMember, competition.SeriesInput{Name: new("x")})
	wantInvalidReason(t, err, competition.ErrOwnerTeamRequired)
	_, err = f.svc.CreateSeries(ctx, agcLeader, competition.SeriesInput{OwnerTeam: "AGC"})
	wantInvalidReason(t, err, competition.ErrNameRequired)
	negative, many := []scoring.Points{pts(-1)}, make([]scoring.Points, competition.MaxScorePresets+1)
	for want, in := range map[competition.InvalidReason]competition.SeriesInput{
		competition.ErrNameRequired: {Name: new(" ")},
		competition.ErrSlugInvalid:  {Slug: new("Ağ")},
		competition.ErrAggregation:  {Aggregation: new("max")},
		competition.ErrTieRule:      {TieRule: new("coin")},
		competition.ErrBestN:        {Aggregation: new(competition.AggregateBestN)},
		competition.ErrRankPoints:   {RankPoints: &negative},
		competition.ErrScorePresets: {ScorePresets: &many},
	} {
		_, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, in)
		wantInvalidReason(t, err, want)
	}
	_, err = f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Aggregation: new(competition.AggregateRankPoints)})
	wantInvalidReason(t, err, competition.ErrRankPoints)
	_, err = f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{BestN: new(0)})
	wantInvalidReason(t, err, competition.ErrBestN)

	c, err := f.svc.CreateInSeries(ctx, agcLeader, sr.ID, f.event.ID, "")
	if err != nil || !slices.Equal(c.ScorePresets, presets) {
		t.Fatalf("score presets %v %v", c.ScorePresets, err)
	}
	if got := f.get(t, c.ID); !slices.Equal(got.ScorePresets, presets) || !got.Can.AttachSeries {
		t.Errorf("read again: %+v", got)
	}
	if got := f.create(t); got.SeriesID != nil || got.ScorePresets == nil || len(got.ScorePresets) != 0 || !got.Can.AttachSeries {
		t.Errorf("without a series: %+v", got)
	}
	if _, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true), BestN: new(3)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true)}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, []competition.SeriesPeriod{{Name: "Güz", StartsOn: "2026-09-01", EndsOn: "2027-01-31"}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.GetSeries(ctx, agcLeader, sr.ID); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("an archived series: %v", err)
		}
		if _, err := f.svc.CreateInSeries(ctx, agcLeader, sr.ID, f.event.ID, ""); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("into an archived series: %v", err)
		}
		if _, err := f.svc.RestoreSeries(ctx, agcLeader, sr.ID); err != nil {
			t.Fatal(err)
		}
	}
	history, err := f.svc.SeriesHistory(ctx, agcLeader, sr.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, e := range history {
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s %s %s", e.Kind, e.Basis, strings.Join(e.Data.Fields, ","))))
	}
	if want := []string{"restored leader", "archived leader", "restored leader", "archived leader",
		"updated leader periods", "updated leader bestN,public", "created leader"}; !slices.Equal(got, want) {
		t.Errorf("history %q", got)
	}
	if _, err := f.svc.SetSeries(ctx, agcLeader, c.ID, &again.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetSeries(ctx, agcLeader, c.ID, &again.ID); err != nil {
		t.Fatal(err)
	}
	if got, want := lines(t, f, c.ID), []string{"series_attached leader", "series_detached leader", "series_attached leader", "created leader"}; !slices.Equal(got, want) {
		t.Errorf("the competition's history %q", got)
	}
}

func TestServiceArchivedSeriesIsNotShown(t *testing.T) {
	t.Parallel()
	runArchivedSeriesIsNotShown(t, newFixture(t, memoryStore))
}

func TestPostgresArchivedSeriesIsNotShown(t *testing.T) {
	f, _ := postgresFixture(t)
	runArchivedSeriesIsNotShown(t, f)
}

// While its Series is archived a Competition answers as if in none, stays in
// it all the same, and may be taken out.
func runArchivedSeriesIsNotShown(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	sr, err := f.svc.CreateSeries(ctx, agcLeader, competition.SeriesInput{OwnerTeam: "AGC", Name: new("AGC"), ScorePresets: &[]scoring.Points{pts(30)}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := f.svc.CreateInSeries(ctx, agcLeader, sr.ID, f.event.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	shown := func(what string, want bool) {
		t.Helper()
		listed, err := f.svc.ListByEvent(ctx, agcLeader, f.event.ID, lifecycle.CurrentOnly)
		if err != nil || len(listed) != 1 {
			t.Fatalf("%s: %+v %v", what, listed, err)
		}
		// A change of the Competition keeps its Series.
		edited, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{Description: new(what)})
		if err != nil {
			t.Fatal(err)
		}
		for from, got := range map[string]competition.Competition{"get": f.get(t, c.ID), "list": listed[0], "update": edited} {
			if (got.SeriesID != nil) != want || got.ScorePresets == nil || (len(got.ScorePresets) == 1) != want || !got.Can.AttachSeries {
				t.Errorf("%s, %s: series %v presets %v can %+v", what, from, got.SeriesID, got.ScorePresets, got.Can)
			}
		}
	}
	shown("current", true)
	if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	shown("archived", false)
	if _, err := f.svc.RestoreSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	shown("restored", true)
	if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetSeries(ctx, agcLeader, c.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RestoreSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	shown("taken out of the archived one", false)
}

// movingStore moves the Competition right before each SetSeries, as someone
// else's request between the decision and the write does.
type movingStore struct {
	competition.Store
	move func()
}

func (s movingStore) SetSeries(ctx context.Context, id uuid.UUID, from, to *uuid.UUID, by audit.Actor) (competition.Competition, error) {
	s.move()
	return s.Store.SetSeries(ctx, id, from, to, by)
}

func TestServiceSeriesMovedMeanwhile(t *testing.T) {
	t.Parallel()
	runSeriesMovedMeanwhile(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesMovedMeanwhile(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesMovedMeanwhile(t, f)
}

func runSeriesMovedMeanwhile(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	// AGC's member setting is off: with it on, AGCGENC's people manage AGC's
	// Series too, as its Sub-team's members.
	leadersOnly := func(f fixture) fixture {
		f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()),
			competition.WithOwnerTeams(ownerteam.New(agcTree{}, authz.DefaultPolicy())))
		return f
	}
	plain := leadersOnly(f)
	genc := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/ALGOLAB/AGC/AGCGENC/LIDERLER"}}
	if _, _, err := f.users.Upsert(ctx, user.User{ID: uuid.MustParse(genc.ID), Email: genc.ID + "@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	ev, err := f.events.Create(ctx, eventOf("AGCGENC"))
	if err != nil {
		t.Fatal(err)
	}
	above := plain.series(t)
	own, err := plain.svc.CreateSeries(ctx, genc, competition.SeriesInput{OwnerTeam: "AGCGENC", Name: new("AGC Genç")})
	if err != nil {
		t.Fatal(err)
	}
	other, err := plain.svc.CreateSeries(ctx, genc, competition.SeriesInput{OwnerTeam: "AGCGENC", Name: new("Başka")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := plain.svc.CreateInSeries(ctx, genc, own.ID, ev.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	put := func(id *uuid.UUID) {
		t.Helper()
		if _, err := plain.svc.SetSeries(ctx, ykMember, c.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	moving := func(move func()) competition.Service {
		m := f
		m.store = movingStore{f.store, move}
		return leadersOnly(m).svc
	}

	// Into a Series the caller has no right on: the right on the one it left
	// does not take it out of this one.
	if _, err := moving(func() { put(&above.ID) }).SetSeries(ctx, genc, c.ID, nil); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("moved out of reach: %v", err)
	}
	if got, err := plain.svc.Get(ctx, ykMember, c.ID); err != nil || got.SeriesID == nil || *got.SeriesID != above.ID {
		t.Errorf("taken out all the same: %+v %v", got.SeriesID, err)
	}
	if _, err := plain.svc.SetSeries(ctx, genc, c.ID, nil); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("out of a series out of reach: %v", err)
	}
	// Into another of the caller's own: taken out of that.
	put(&own.ID)
	if got, err := moving(func() { put(&other.ID) }).SetSeries(ctx, genc, c.ID, nil); err != nil || got.SeriesID != nil {
		t.Errorf("moved within reach: %+v %v", got.SeriesID, err)
	}
	// Moved every time: refused, nothing written.
	put(&own.ID)
	turn := 0
	if _, err := moving(func() {
		put([]*uuid.UUID{&other.ID, &own.ID}[turn%2])
		turn++
	}).SetSeries(ctx, genc, c.ID, nil); !errors.Is(err, competition.ErrConflict) || turn != 3 {
		t.Errorf("moved every time: %v after %d", err, turn)
	}
}

func TestServicePublicSeriesFilter(t *testing.T) {
	t.Parallel()
	runPublicSeriesFilter(t, newFixture(t, memoryStore))
}

func TestPostgresPublicSeriesFilter(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicSeriesFilter(t, f)
}

// The public list is narrowed by a public Series; its kept answers go with
// every change of the Series or of what is in it.
func runPublicSeriesFilter(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	sr := f.series(t)
	c, _ := f.week(t, sr.ID, event.Event{}, weekScore{f.person(t, "Ada", "Lovelace"), 50})
	listed := func(what string, want int) {
		t.Helper()
		page, err := public.List(ctx, competition.PublicFilter{Series: "agc"})
		if err != nil || len(page.Items) != want {
			t.Errorf("%s: %+v %v, want %d", what, page.Items, err, want)
		}
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	listed("not public", 0)
	must(f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true)}))
	listed("public", 1)
	must(f.svc.SetSeries(ctx, agcLeader, c.ID, nil))
	listed("taken out", 0)
	must(f.svc.SetSeries(ctx, agcLeader, c.ID, &sr.ID))
	listed("put back", 1)
	must(nil, f.svc.ArchiveSeries(ctx, agcLeader, sr.ID))
	listed("archived", 0)
	must(f.svc.RestoreSeries(ctx, agcLeader, sr.ID))
	listed("restored", 1)
	if page, err := public.List(ctx, competition.PublicFilter{Series: "%\xff"}); err != nil || len(page.Items) != 0 {
		t.Errorf("not a slug: %+v %v", page, err)
	}
}

// An erased organizer is forgotten by the Series they made and archived.
func TestPostgresSeriesForgetsAnErasedOrganizer(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	f = f.withTeams()
	sr := f.series(t)
	if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	users, id := user.NewPostgresStore(pool), uuid.MustParse(agcLeader.ID)
	if _, err := users.RequestDeletion(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if got, err := f.store.GetSeries(ctx, sr.ID); err != nil || got.CreatedBy != nil || got.ArchivedBy != nil || got.ArchivedAt == nil {
		t.Errorf("series %+v %v", got, err)
	}
	if history, err := f.store.SeriesHistory(ctx, sr.ID); err != nil || len(history) != 2 || history[0].ActorID != nil || history[0].ActorName != user.DeletedDisplayName {
		t.Errorf("history %+v %v", history, err)
	}
}
