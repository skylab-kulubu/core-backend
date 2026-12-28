package competition_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

func TestServicePublicSeries(t *testing.T) {
	t.Parallel()
	season := uuid.New()
	runPublicSeries(t, newFixture(t, memoryStore), competition.PublicSeason{ID: season, Name: season.String()})
}

func TestServiceSeriesPage(t *testing.T) {
	t.Parallel()
	runSeriesPage(t, newFixture(t, memoryStore))
}

func TestPostgresSeriesPage(t *testing.T) {
	f, _ := postgresFixture(t)
	runSeriesPage(t, f)
}

// publicPage says everyone exactly while the public pages answer the Series,
// and otherwise why not, the Series' own reasons first.
func runSeriesPage(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	sr := f.series(t)
	off := competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithPublic(nil))
	check := func(what, on, without string) {
		t.Helper()
		_, err := public.Series(ctx, sr.Slug)
		if err != nil && !errors.Is(err, competition.ErrNotFound) {
			t.Fatal(err)
		}
		if shown := err == nil; shown != (on == "") {
			t.Errorf("%s: the public pages answer it: %t", what, shown)
		}
		for want, svc := range map[*string]competition.Service{&on: f.svc, &without: off} {
			list, err := svc.ListSeries(ctx, agcLeader, "AGC", lifecycle.All)
			if err != nil || len(list) != 1 {
				t.Fatalf("%s: %+v %v", what, list, err)
			}
			page := list[0].PublicPage
			if *want == "" && (page.Audience != competition.AudienceEveryone || page.Reason != nil) ||
				*want != "" && (page.Audience != competition.AudienceNobody || page.Reason == nil || *page.Reason != *want) {
				raw, _ := json.Marshal(page)
				t.Errorf("%s: %s, want %q", what, raw, *want)
			}
		}
	}
	check("closed", competition.SeriesNotPublic, competition.SeriesNotPublic)
	opened, err := f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true)})
	if err != nil || opened.PublicPage.Audience != competition.AudienceEveryone {
		t.Errorf("opened: %+v %v", opened.PublicPage, err)
	}
	check("open", "", competition.SeriesPagesOff)
	if err := f.svc.ArchiveSeries(ctx, agcLeader, sr.ID); err != nil {
		t.Fatal(err)
	}
	check("open, archived", competition.SeriesArchived, competition.SeriesArchived)
}

func TestPostgresPublicSeries(t *testing.T) {
	f, pool := postgresFixture(t)
	season := competition.PublicSeason{ID: uuid.New(), Name: "2019-20"}
	if _, err := pool.Exec(t.Context(), `INSERT INTO seasons (id, name, start_date, end_date) VALUES ($1, $2, '2019-09-01', '2020-08-31')`, season.ID, season.Name); err != nil {
		t.Fatal(err)
	}
	public := runPublicSeries(t, f, season)
	// An archived Season is not shown, and its table has nothing in it.
	if _, err := pool.Exec(t.Context(), `UPDATE seasons SET archived_at = now() WHERE id = $1`, season.ID); err != nil {
		t.Fatal(err)
	}
	public.Forget()
	if got, err := public.Series(t.Context(), "agc"); err != nil || len(got.Seasons) != 0 {
		t.Errorf("an archived season: %+v %v", got.Seasons, err)
	}
	if got, err := public.SeriesLeaderboard(t.Context(), "agc", competition.LeaderboardFilter{SeasonID: &season.ID}); err != nil || len(got.Rows) != 0 {
		t.Errorf("an archived season's table: %+v %v", got.Rows, err)
	}
}

// A public Series shows its settings, table and rounds to anyone, over the
// results anyone may see alone; every change of them shows at once.
func runPublicSeries(t *testing.T, f fixture, season competition.PublicSeason) *competition.Public {
	t.Helper()
	ctx := t.Context()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	sr := f.series(t)
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var last competition.PublicSeriesLeaderboard
	board := func(what string, filter competition.LeaderboardFilter, want ...string) {
		t.Helper()
		var err error
		if last, err = public.SeriesLeaderboard(ctx, "agc", filter); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		got := []string{}
		for _, r := range last.Rows {
			got = append(got, fmt.Sprintf("%d %s %s %d", r.Rank, r.DisplayName, r.Total, r.Rounds))
		}
		wantBoard(t, what, got, want...)
	}
	hiddenFromAll := func(what, slug string) {
		t.Helper()
		_, series := public.Series(ctx, slug)
		_, table := public.SeriesLeaderboard(ctx, slug, competition.LeaderboardFilter{})
		_, rounds := public.SeriesCompetitions(ctx, slug, "")
		if !errors.Is(series, competition.ErrNotFound) || !errors.Is(table, competition.ErrNotFound) || !errors.Is(rounds, competition.ErrNotFound) {
			t.Errorf("%s: %v, %v, %v", what, series, table, rounds)
		}
	}

	hiddenFromAll("not public", "agc")
	hiddenFromAll("none", "yok")
	hiddenFromAll("not a slug", "%\xff")
	must(f.svc.UpdateSeries(ctx, agcLeader, sr.ID, competition.SeriesInput{Public: new(true)}))
	board("no round", competition.LeaderboardFilter{})
	empty, err := public.Series(ctx, "agc")
	if raw, _ := json.Marshal(empty); err != nil || !strings.Contains(string(raw), `"periods":[],"seasons":[],"currentPeriod":null`) {
		t.Errorf("an empty series: %s %v", raw, err)
	}

	ada := f.person(t, "Ada", "Lovelace")
	grace := player{first: "Grace", last: "Hopper", email: "grace@example.test"}
	one, first := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2020-01-31T23:30:00"), SeasonID: &season.ID}, weekScore{ada, 50}, weekScore{grace, 40})
	two, second := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2020-02-01T00:30:00")}, weekScore{ada, 10}, weekScore{grace, 25})
	secret, _ := f.week(t, sr.ID, event.Event{StartDate: istanbulTime(t, "2020-02-08T18:00:00"), SeasonID: new(season.ID)}, weekScore{ada, 1000})
	board("published at once", competition.LeaderboardFilter{}, "1 Ada Lovelace 1060 3", "2 Grace Hopper 65 2")
	must(f.svc.Update(ctx, agcLeader, secret.ID, competition.UpdateInput{PublicResults: new(false)}))
	board("a result not for the public", competition.LeaderboardFilter{}, "1 Grace Hopper 65 2", "2 Ada Lovelace 60 2")
	if last.Period != nil || last.SeasonID != nil {
		t.Errorf("all the results' table is of %+v, %v", last.Period, last.SeasonID)
	}
	if _, inside := f.board(t, sr.ID, competition.LeaderboardFilter{}); len(inside) != 2 || inside[0] != "1 Ada Lovelace 1060 3" {
		t.Errorf("the organizers' table: %v", inside)
	}

	if list, err := public.SeriesCompetitions(ctx, "agc", ""); err != nil || list.Period != nil || len(list.Items) != 2 ||
		list.Items[0].Slug != one.Slug || list.Items[1].Slug != two.Slug {
		t.Errorf("rounds without periods: %+v %v", list, err)
	}

	periods := []competition.SeriesPeriod{
		{Slug: "guz", Name: "2019 Güz", StartsOn: "2019-09-01", EndsOn: "2020-01-31"},
		{Slug: "bahar", Name: "2020 Bahar", StartsOn: "2020-02-01", EndsOn: "2020-06-30"},
		{Slug: "gelecek", Name: "Gelecek", StartsOn: "2999-01-01", EndsOn: "2999-06-30"},
	}
	must(f.svc.SetSeriesPeriods(ctx, agcLeader, sr.ID, periods, nil))
	got, err := public.Series(ctx, "agc")
	if err != nil || got.Name != "AGC" || got.OwnerTeam.Code != "AGC" || got.OwnerTeam.DisplayName == "" || !slices.Equal(got.Periods, periods) ||
		!slices.Equal(got.Seasons, []competition.PublicSeason{season}) || got.CurrentPeriod == nil || *got.CurrentPeriod != "bahar" {
		t.Errorf("the series: %+v %v", got, err)
	}
	board("the current period", competition.LeaderboardFilter{}, "1 Grace Hopper 25 1", "2 Ada Lovelace 10 1")
	if last.Period == nil || *last.Period != periods[1] || last.SeasonID != nil {
		t.Errorf("the current table is of %+v, %v", last.Period, last.SeasonID)
	}
	board("a period", competition.LeaderboardFilter{Period: "guz"}, "1 Ada Lovelace 50 1", "2 Grace Hopper 40 1")
	board("a period to come", competition.LeaderboardFilter{Period: "gelecek"})
	board("a season", competition.LeaderboardFilter{SeasonID: &season.ID}, "1 Ada Lovelace 50 1", "2 Grace Hopper 40 1")
	if last.Period != nil || last.SeasonID == nil || *last.SeasonID != season.ID {
		t.Errorf("a season's table is of %+v, %v", last.Period, last.SeasonID)
	}
	board("another season", competition.LeaderboardFilter{SeasonID: new(uuid.New())})
	if _, err := public.SeriesLeaderboard(ctx, "agc", competition.LeaderboardFilter{Period: "yok"}); !errors.Is(err, competition.ErrPeriodNotFound) {
		t.Errorf("an unknown period: %v", err)
	}
	if _, err := public.SeriesLeaderboard(ctx, "agc", competition.LeaderboardFilter{Period: "guz", SeasonID: &season.ID}); !errors.Is(err, competition.ErrPeriodAndSeason) {
		t.Errorf("both: %v", err)
	}

	for period, c := range map[string]competition.Competition{"": two, "bahar": two, "guz": one} {
		list, err := public.SeriesCompetitions(ctx, "agc", period)
		if err != nil || list.Period == nil || len(list.Items) != 1 || list.Items[0].Slug != c.Slug || list.Items[0].Name != c.Name || list.Items[0].Event.StartsAt == nil {
			t.Errorf("rounds of %q: %+v %v", period, list, err)
		}
	}
	if _, err := public.SeriesCompetitions(ctx, "agc", "yok"); !errors.Is(err, competition.ErrPeriodNotFound) {
		t.Errorf("rounds of an unknown period: %v", err)
	}

	// Each change shows though the answer before was kept.
	score := latest(t, f, two.ID, second[0].ID)
	must(f.svc.SetScore(ctx, agcLeader, two.ID, competition.ScoreInput{EntrantID: second[0].ID, ReplacesID: &score.ID, Points: pts(30), Reason: "Yanlış"}))
	board("a correction not published", competition.LeaderboardFilter{}, "1 Grace Hopper 25 1", "2 Ada Lovelace 10 1")
	f.publish(t, two.ID, "Puan düzeltildi")
	board("the second version", competition.LeaderboardFilter{}, "1 Ada Lovelace 30 1", "2 Grace Hopper 25 1")
	must(nil, f.svc.HideName(ctx, agcLeader, one.ID, first[1].ID, "İtiraz"))
	board("a hidden name", competition.LeaderboardFilter{Period: "guz"}, "1 Ada Lovelace 50 1", "2 Gizli yarışmacı 40 1")
	must(f.users.RequestDeletion(ctx, *ada.owner, nil))
	public.Forget()
	board("an account being deleted", competition.LeaderboardFilter{Period: "guz"}, "1 Silinmiş kullanıcı 50 1", "2 Gizli yarışmacı 40 1")
	must(nil, f.svc.Archive(ctx, agcLeader, two.ID))
	board("an archived round", competition.LeaderboardFilter{})
	must(f.svc.Restore(ctx, agcLeader, two.ID))
	board("restored", competition.LeaderboardFilter{}, "1 Silinmiş kullanıcı 30 1", "2 Grace Hopper 25 1")

	must(nil, f.svc.ArchiveSeries(ctx, agcLeader, sr.ID))
	hiddenFromAll("archived", "agc")
	must(f.svc.RestoreSeries(ctx, agcLeader, sr.ID))
	board("the series restored", competition.LeaderboardFilter{}, "1 Silinmiş kullanıcı 30 1", "2 Grace Hopper 25 1")
	return public
}
