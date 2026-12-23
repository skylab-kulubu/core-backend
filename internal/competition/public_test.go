package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestServicePublicVisibility(t *testing.T) {
	t.Parallel()
	runPublicVisibility(t, newFixture(t, memoryStore))
}

func TestPostgresPublicVisibility(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicVisibility(t, f)
}

func TestServicePublicList(t *testing.T) {
	t.Parallel()
	runPublicList(t, newFixture(t, memoryStore))
}

func TestPostgresPublicList(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicList(t, f)
}

func TestServicePublicSlug(t *testing.T) {
	t.Parallel()
	runPublicSlug(t, newFixture(t, memoryStore))
}

func TestPostgresPublicSlug(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicSlug(t, f)
}

func TestServicePublicNameOfADeletionPending(t *testing.T) {
	t.Parallel()
	runPublicNameOfADeletionPending(t, newFixture(t, memoryStore))
}

func TestPostgresPublicNameOfADeletionPending(t *testing.T) {
	f, pool := postgresFixture(t)
	runPublicNameOfADeletionPending(t, f)
	// The name is still in the row: it goes when the account is anonymized.
	var shown int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM competition_result_rows WHERE name_state = 'shown' AND display_name = 'Ada Lovelace'`).Scan(&shown); err != nil || shown != 1 {
		t.Errorf("shown rows %d, %v", shown, err)
	}
}

// A person whose account is being deleted has no name in a published result,
// on the public page or in the panel, before the deletion ends.
func runPublicNameOfADeletionPending(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds")
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{ada.ID, linus.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i, points := range []float64{80, 60} {
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[i].ID, Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	if _, err := f.users.RequestDeletion(ctx, *ada.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := f.public().Result(ctx, c.Slug)
	if err != nil || len(got.Rows) != 2 || got.Rows[0].DisplayName != user.DeletedDisplayName || got.Rows[0].Rank != 1 || got.Rows[0].Score != pts(80) ||
		got.Rows[1].DisplayName != "Linus Torvalds" {
		t.Errorf("public %+v %v", got.Rows, err)
	}
	rows := f.result(t, c.ID, 1).Rows
	if rows[0].NameState != competition.NameErased || rows[0].DisplayName != user.DeletedDisplayName || rows[1].NameState != competition.NameShown {
		t.Errorf("panel %+v", rows)
	}
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("a requested deletion is an unpublished change")
	}
}

// An erased name reads as the panel shows it, on the public page too.
func TestPostgresPublicErasedName(t *testing.T) {
	f, pool := postgresFixture(t)
	c, _ := f.published(t, "Ada")
	public := f.public()
	if got, err := public.Result(t.Context(), c.Slug); err != nil || got.Rows[0].DisplayName != "Ada Yarışmacı" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE competition_result_rows SET display_name = NULL, name_state = 'erased'`); err != nil {
		t.Fatal(err)
	}
	public.Forget()
	if got, err := public.Result(t.Context(), c.Slug); err != nil || got.Rows[0].DisplayName != user.DeletedDisplayName || got.Rows[0].Score != pts(50) {
		t.Fatalf("erased: %+v %v", got, err)
	}
}

func TestServicePublicQuestions(t *testing.T) {
	t.Parallel()
	runPublicQuestions(t, newFixture(t, memoryStore))
}

func TestPostgresPublicQuestions(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicQuestions(t, f)
}

func TestServicePublicQuestionsWithoutAName(t *testing.T) {
	t.Parallel()
	runPublicQuestionsWithoutAName(t, newFixture(t, memoryStore))
}

func TestPostgresPublicQuestionsWithoutAName(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicQuestionsWithoutAName(t, f)
}

// Whoever alone solved a question is known by it: a row whose name is hidden
// or erased does not say which ones were solved, the panel's does.
func runPublicQuestionsWithoutAName(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	ada := f.registered(t, "Ada", "Lovelace")
	added, err := f.svc.AddEntrants(ctx, agcLeader, pr.id, []uuid.UUID{ada.ID})
	if err != nil {
		t.Fatal(err)
	}
	pr.entrants = append(pr.entrants, added[0].ID)
	if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"atcoder"}`)}); err != nil {
		t.Fatal(err)
	}
	pr.verdict(t, 0, pr.a, scoring.Accepted, 10)
	pr.verdict(t, 1, pr.b, scoring.Accepted, 20)
	pr.verdict(t, 2, pr.a, scoring.Accepted, 30)
	if err := f.svc.HideName(ctx, agcLeader, pr.id, pr.entrants[1], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	if _, err := f.users.RequestDeletion(ctx, *ada.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	wantPublicRows(t, f, f.get(t, pr.id).Slug,
		`{"rank":1,"displayName":"Gizli yarışmacı","score":200,"awards":[],"solved":1,"penaltySeconds":1200}`,
		`{"rank":2,"displayName":"Yarışmacı A","score":100,"awards":[],"solved":1,"penaltySeconds":600,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`,
		`{"rank":3,"displayName":"Silinmiş kullanıcı","score":100,"awards":[],"solved":1,"penaltySeconds":1800}`)
	for _, row := range f.result(t, pr.id, 1).Rows {
		if len(row.Items) != 2 {
			t.Errorf("the panel's row %+v", row)
		}
	}
}

func TestServicePublicQuestionsHiddenInSeries(t *testing.T) {
	t.Parallel()
	runPublicQuestionsHiddenInSeries(t, newFixture(t, memoryStore))
}

func TestPostgresPublicQuestionsHiddenInSeries(t *testing.T) {
	f, _ := postgresFixture(t)
	runPublicQuestionsHiddenInSeries(t, f)
}

// A name hidden in the Series takes the questions along as one hidden in the
// result does, and brings them back with it.
func runPublicQuestionsHiddenInSeries(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.withTeams()
	pr := f.problems(t, 1)
	pr.verdict(t, 0, pr.a, scoring.Accepted, 10)
	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	sr := f.series(t)
	if _, err := f.svc.SetSeries(ctx, agcLeader, pr.id, &sr.ID); err != nil {
		t.Fatal(err)
	}
	slug, named := f.get(t, pr.id).Slug, `{"rank":1,"displayName":"Yarışmacı A","score":100,"awards":[],"solved":1,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`
	wantPublicRows(t, f, slug, named)
	if err := f.svc.HideSeriesName(ctx, agcLeader, sr.ID, pr.entrants[0], nil); err != nil {
		t.Fatal(err)
	}
	wantPublicRows(t, f, slug, `{"rank":1,"displayName":"Gizli yarışmacı","score":100,"awards":[],"solved":1}`)
	if err := f.svc.ShowSeriesName(ctx, agcLeader, sr.ID, pr.entrants[0], nil); err != nil {
		t.Fatal(err)
	}
	wantPublicRows(t, f, slug, named)
}

// The whole of each row anyone reads, so a field more is seen too.
func wantPublicRows(t *testing.T, f fixture, slug string, want ...string) {
	t.Helper()
	got, err := f.public().Result(t.Context(), slug)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, row := range got.Rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, string(raw))
	}
	if !slices.Equal(rows, want) {
		t.Errorf("version %d:\n%s\nwant\n%s", got.Version, strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
}

// A result scored by questions tells which ones were solved and the penalty
// time that decided the place. That a question was tried and not solved, how
// often, when and for how many points is not told, and neither is anything
// that is not published yet.
func runPublicQuestions(t *testing.T, f fixture) {
	t.Helper()
	pr := f.problems(t, 2)
	slug := f.get(t, pr.id).Slug
	configure := func(preset, a, b string) {
		t.Helper()
		questions := func(a, b string) {
			t.Helper()
			for item, config := range map[uuid.UUID]string{pr.a.ID: a, pr.b.ID: b} {
				if _, err := pr.edit(t, item, competition.ItemInput{Config: json.RawMessage(config), Reason: "Kural"}); err != nil {
					t.Fatal(err)
				}
			}
		}
		questions(`{}`, `{}`) // which every preset takes
		if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"` + preset + `"}`), Reason: "Kural"}); err != nil {
			t.Fatal(err)
		}
		questions(a, b)
	}
	configure("icpc", `{}`, `{}`)
	pr.verdict(t, 0, pr.a, scoring.Rejected, 5)
	pr.verdict(t, 0, pr.a, scoring.Accepted, 30) // 30 + 20
	pr.verdict(t, 1, pr.a, scoring.Accepted, 40)
	pr.verdict(t, 1, pr.b, scoring.Rejected, 41)
	f.run(t, f.get(t, pr.id))
	f.publish(t, pr.id, "")
	first := []string{
		`{"rank":1,"displayName":"Yarışmacı B","score":1,"awards":[],"solved":1,"penaltyTime":40,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`,
		`{"rank":2,"displayName":"Yarışmacı A","score":1,"awards":[],"solved":1,"penaltyTime":50,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`,
	}
	wantPublicRows(t, f, slug, first...)

	// Another question, a verdict and an archived question are not published.
	c := pr.item(t, competition.ItemInput{Key: new("C")})
	pr.verdict(t, 0, c, scoring.Accepted, 50)
	pr.verdict(t, 0, pr.b, scoring.Accepted, 55)
	if _, err := pr.edit(t, c.ID, competition.ItemInput{Archived: new(true), Reason: "Hatalı soru"}); err != nil {
		t.Fatal(err)
	}
	wantPublicRows(t, f, slug, first...)
	f.publish(t, pr.id, "Eksik gönderim")
	wantPublicRows(t, f, slug,
		`{"rank":1,"displayName":"Yarışmacı A","score":2,"awards":[],"solved":2,"penaltyTime":105,"items":[{"key":"A","solved":true},{"key":"B","solved":true}]}`,
		`{"rank":2,"displayName":"Yarışmacı B","score":1,"awards":[],"solved":1,"penaltyTime":40,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`)

	// Seconds by the AtCoder rules; a hidden name takes the questions along.
	configure("atcoder", `{"points":100}`, `{"points":200}`)
	f.publish(t, pr.id, "Kural")
	if err := f.svc.HideName(t.Context(), agcLeader, pr.id, pr.entrants[0], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	wantPublicRows(t, f, slug,
		`{"rank":1,"displayName":"Gizli yarışmacı","score":300,"awards":[],"solved":2,"penaltySeconds":3600}`,
		`{"rank":2,"displayName":"Yarışmacı B","score":100,"awards":[],"solved":1,"penaltySeconds":2400,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`)

	// By the IOI rules a part of a question is in the score alone.
	configure("ioi", `{"subtasks":[30,70]}`, `{"subtasks":[60,40]}`)
	if _, err := f.svc.AddVerdict(t.Context(), agcLeader, pr.id, pr.stage, competition.VerdictInput{
		EntrantID: pr.entrants[1], ItemID: pr.b.ID, Verdict: scoring.Rejected, Subtasks: []scoring.Points{pts(60), 0}, OccurredAt: minute(60),
	}); err != nil {
		t.Fatal(err)
	}
	f.publish(t, pr.id, "Kural")
	wantPublicRows(t, f, slug,
		`{"rank":1,"displayName":"Gizli yarışmacı","score":200,"awards":[],"solved":2}`,
		`{"rank":2,"displayName":"Yarışmacı B","score":160,"awards":[],"solved":1,"items":[{"key":"A","solved":true},{"key":"B","solved":false}]}`)

	// Scored by hand again: as every result was before.
	if _, err := pr.set(t, competition.StageInput{Strategy: new("manual"), Config: json.RawMessage(`{}`), Reason: "Elle"}); err != nil {
		t.Fatal(err)
	}
	for i, points := range []float64{100, 70} {
		if _, err := f.svc.SetScore(t.Context(), agcLeader, pr.id, competition.ScoreInput{EntrantID: pr.entrants[i], Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	f.publish(t, pr.id, "Elle")
	wantPublicRows(t, f, slug, `{"rank":1,"displayName":"Gizli yarışmacı","score":100,"awards":[]}`, `{"rank":2,"displayName":"Yarışmacı B","score":70,"awards":[]}`)
}

func (f fixture) public() *competition.Public {
	return competition.NewPublic(f.store.(competition.PublicStore), time.Hour)
}

// published is a Competition whose first version ranks one guest, 50 points.
func (f fixture) published(t *testing.T, first string) (competition.Competition, uuid.UUID) {
	t.Helper()
	c := f.create(t)
	added, err := f.svc.AddEntrants(t.Context(), agcLeader, c.ID, []uuid.UUID{f.guest(t, first, "Yarışmacı").ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(t.Context(), agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(50)}); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	return f.get(t, c.ID), added[0].ID
}

// The one rule: only a published result, open to anyone, of a Competition
// and an Event that are both there to see.
func runPublicVisibility(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	seen := func(what, slug string, eventID uuid.UUID, want bool) {
		t.Helper()
		public := f.public()
		_, err := public.Result(ctx, slug)
		if want != (err == nil) || !want && !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s: result %v", what, err)
		}
		page, err := public.List(ctx, competition.PublicFilter{EventID: &eventID})
		if err != nil || want != (len(page.Items) == 1) {
			t.Errorf("%s: list %+v %v", what, page, err)
		}
	}
	on := func(ev event.Event) fixture {
		t.Helper()
		ev.Name, ev.Location, ev.OwnerTeam = "AGC", "YTÜ", "AGC"
		created, err := f.events.Create(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		g := f
		g.event = created
		return g
	}

	g := on(event.Event{})
	c, entrant := g.published(t, "Ada")
	seen("published", c.Slug, g.event.ID, true)

	// What is written after the publication is nobody's business yet.
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrant, Kind: competition.AdjustmentBonus, Points: new(pts(7)), Reason: "Ek görev"}); err != nil {
		t.Fatal(err)
	}
	public := f.public()
	if got, err := public.Result(ctx, c.Slug); err != nil || got.Version != 1 || got.Rows[0].Score != pts(50) {
		t.Errorf("before the second version: %+v %v", got, err)
	}
	f.publish(t, c.ID, "Ek görev sayıldı")
	if got, err := f.public().Result(ctx, c.Slug); err != nil || got.Version != 2 || got.Rows[0].Score != pts(57) {
		t.Errorf("after the second version: %+v %v", got, err)
	}

	set := func(open bool) {
		t.Helper()
		if _, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{PublicResults: &open}); err != nil {
			t.Fatal(err)
		}
	}
	set(false)
	seen("publicResults off", c.Slug, g.event.ID, false)
	set(true)
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	seen("archived", c.Slug, g.event.ID, false)
	if _, err := f.svc.Restore(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	seen("restored", c.Slug, g.event.ID, true)
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Ertelendi"); err != nil {
		t.Fatal(err)
	}
	seen("cancelled", c.Slug, g.event.ID, false)

	g = on(event.Event{})
	unpublished := g.create(t)
	g.run(t, unpublished)
	seen("without a version", unpublished.Slug, g.event.ID, false)

	g = on(event.Event{Status: event.StatusDraft})
	c, _ = g.published(t, "Ada")
	seen("a draft Event", c.Slug, g.event.ID, false)

	g = on(event.Event{})
	c, _ = g.published(t, "Ada")
	if err := f.events.Archive(ctx, g.event.ID, nil); err != nil {
		t.Fatal(err)
	}
	seen("an archived Event", c.Slug, g.event.ID, false)
	for _, slug := range []string{"yok-000000", "", "Büyük", strings.Repeat("a", 200)} {
		if _, err := f.public().Result(ctx, slug); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("slug %q: %v", slug, err)
		}
	}
}

func runPublicList(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	startsAt := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	other, err := f.events.Create(ctx, event.Event{Name: "Atölye", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &startsAt})
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for range 3 {
		c, _ := f.published(t, "Ada")
		slugs = append([]string{c.Slug}, slugs...)
	}
	g := f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy()))
	g.event = other
	c, err := g.svc.Create(ctx, ykMember, other.ID, competition.CreateInput{Name: "Atölye yarışması"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := g.svc.AddEntrants(ctx, ykMember, c.ID, []uuid.UUID{g.guest(t, "Bob", "").ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.SetScore(ctx, ykMember, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.Start(ctx, ykMember, c.ID); err != nil {
		t.Fatal(err)
	}
	preview, err := g.svc.PreviewResult(ctx, ykMember, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.PublishResult(ctx, ykMember, c.ID, competition.PublishInput{BasedOn: preview.BasedOn}); err != nil {
		t.Fatal(err)
	}
	slugs = append([]string{c.Slug}, slugs...)

	public := f.public()
	list := func(filter competition.PublicFilter) []string {
		t.Helper()
		page, err := public.List(ctx, filter)
		if err != nil || page.Items == nil {
			t.Fatalf("%+v: %+v %v", filter, page, err)
		}
		got := []string{}
		for _, item := range page.Items {
			got = append(got, item.Slug)
		}
		return got
	}
	for what, tc := range map[string]struct {
		filter competition.PublicFilter
		want   []string
	}{
		"all":            {competition.PublicFilter{}, slugs},
		"a team":         {competition.PublicFilter{OwnerTeam: "WEBLAB"}, slugs[:1]},
		"no such team":   {competition.PublicFilter{OwnerTeam: "YOK"}, nil},
		"an Event":       {competition.PublicFilter{EventID: &f.event.ID}, slugs[1:]},
		"another Event":  {competition.PublicFilter{EventID: new(uuid.New())}, nil},
		"team and Event": {competition.PublicFilter{OwnerTeam: "WEBLAB", EventID: &f.event.ID}, nil},
		"no text":        {competition.PublicFilter{OwnerTeam: "\xff"}, nil},
		"a NUL":          {competition.PublicFilter{OwnerTeam: "WEB\x00LAB"}, nil},
		"a Series":       {competition.PublicFilter{Series: "agc"}, nil},
	} {
		if got := list(tc.filter); !slices.Equal(got, tc.want) && len(got)+len(tc.want) > 0 {
			t.Errorf("%s: %v, want %v", what, got, tc.want)
		}
	}
	page, err := public.List(ctx, competition.PublicFilter{Limit: 1})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	if item := page.Items[0]; item.Name != "Atölye yarışması" || item.Event.Name != "Atölye" || item.Event.StartsAt == nil ||
		!item.Event.StartsAt.Equal(startsAt) || item.OwnerTeam != (competition.PublicTeam{Code: "WEBLAB", DisplayName: "WEBLAB"}) ||
		item.Version != 1 || item.PublishedAt.IsZero() {
		t.Errorf("item %+v", item)
	}

	// Page by page, each once.
	var paged []string
	filter := competition.PublicFilter{Limit: 3}
	for range 3 {
		page, err := public.List(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			paged = append(paged, item.Slug)
		}
		if page.NextCursor == nil {
			break
		}
		if filter.After, err = competition.ParsePublicCursor(*page.NextCursor); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(paged, slugs) {
		t.Errorf("paged %v, want %v", paged, slugs)
	}
	for _, token := range []string{"x", "!", competition.PublicCursor{At: startsAt}.String(),
		competition.PublicCursor{At: time.UnixMicro(math.MaxInt64), Slug: "agc"}.String(), competition.PublicCursor{At: time.UnixMicro(math.MinInt64), Slug: "agc"}.String()} {
		if _, err := competition.ParsePublicCursor(token); !errors.Is(err, competition.ErrInvalid) {
			t.Errorf("cursor %q: %v", token, err)
		}
	}
}

// The address comes from the name, may be changed until the first version
// and is nobody else's.
func runPublicSlug(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, other := f.create(t), f.create(t)
	if !strings.HasPrefix(c.Slug, "agc-hafta-3-") || len(c.Slug) != len("agc-hafta-3-")+6 || c.Slug == other.Slug {
		t.Fatalf("slugs %q %q", c.Slug, other.Slug)
	}
	set := func(id uuid.UUID, slug string) (string, error) {
		got, err := f.svc.Update(ctx, agcLeader, id, competition.UpdateInput{Slug: &slug})
		return got.Slug, err
	}
	if got, err := set(c.ID, "agc-3"); err != nil || got != "agc-3" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := set(other.ID, "agc-3"); !errors.Is(err, competition.ErrSlugTaken) {
		t.Errorf("taken: %v", err)
	}
	for _, bad := range []string{"", "Agc", "agc 3", "agc--3", "agc-", "ağc", strings.Repeat("a", 101)} {
		_, err := set(other.ID, bad)
		wantInvalidReason(t, err, competition.ErrSlugInvalid)
	}
	rename := func(id uuid.UUID, name string) string {
		t.Helper()
		got, err := f.svc.Update(ctx, agcLeader, id, competition.UpdateInput{Name: &name})
		if err != nil {
			t.Fatal(err)
		}
		return got.Slug
	}
	if got := rename(c.ID, "Final"); got != "agc-3" {
		t.Errorf("a new name changed a given address: %q", got)
	}
	if got := rename(other.ID, "AGC hafta 3!"); got != other.Slug {
		t.Errorf("a name of the same address made another: %q", got)
	}
	if got := rename(other.ID, "Güz Finali"); !strings.HasPrefix(got, "guz-finali-") || len(got) != len("guz-finali-")+6 {
		t.Errorf("a new name left the old one's address: %q", got)
	}
	published, _ := f.published(t, "Ada")
	if got := rename(published.ID, "Güz Finali"); got != published.Slug {
		t.Errorf("a new name after a publication changed the address: %q", got)
	}
	if _, err := set(published.ID, "yeni"); !errors.Is(err, competition.ErrSlugFixed) {
		t.Errorf("after a publication: %v", err)
	}
	if got, err := set(published.ID, published.Slug); err != nil || got != published.Slug {
		t.Errorf("the same slug after a publication: %q %v", got, err)
	}
}

// countingStore counts the public reads that reach the store.
type countingStore struct {
	competition.PublicStore
	reads int
}

func (s *countingStore) PublicResult(ctx context.Context, slug string) (competition.PublicResult, error) {
	s.reads++
	return s.PublicStore.PublicResult(ctx, slug)
}

func (s *countingStore) PublicCompetitions(ctx context.Context, f competition.PublicFilter) ([]competition.PublicCompetition, error) {
	s.reads++
	return s.PublicStore.PublicCompetitions(ctx, f)
}

// A public answer is kept until something it shows changes: a publication, a
// hidden name, a setting. A failed read is not kept.
func TestPublicAnswersAreKeptUntilTheyChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	ctx := t.Context()
	store := &countingStore{PublicStore: f.store.(competition.PublicStore)}
	public := competition.NewPublic(store, time.Hour)
	f.svc = competition.NewService(public.Watch(f.store), f.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	c, entrant := f.published(t, "Ada")
	read := func(what string, reads int) competition.PublicResult {
		t.Helper()
		before := store.reads
		got, err := public.Result(ctx, c.Slug)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if _, err := public.List(ctx, competition.PublicFilter{}); err != nil {
			t.Fatal(err)
		}
		if store.reads-before != reads {
			t.Errorf("%s: %d reads, want %d", what, store.reads-before, reads)
		}
		return got
	}
	read("first", 2)
	read("again", 0)
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrant, Kind: competition.AdjustmentPenalty, Points: new(pts(5)), Reason: "Geç teslim"}); err != nil {
		t.Fatal(err)
	}
	read("a score change is not public", 0)
	f.publish(t, c.ID, "Geç teslim")
	if got := read("a publication", 2); got.Rows[0].Score != pts(45) {
		t.Errorf("rows %+v", got.Rows)
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, entrant, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	if got := read("a hidden name", 2); got.Rows[0].DisplayName != competition.HiddenDisplayName {
		t.Errorf("rows %+v", got.Rows)
	}
	public.Forget()
	read("an erased account", 2)
	for what, change := range map[string]func() error{
		"a new name": func() error {
			name := "Final"
			_, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{Name: &name})
			return err
		},
		"archived and restored": func() error {
			if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
				return err
			}
			if _, err := public.Result(ctx, c.Slug); !errors.Is(err, competition.ErrNotFound) {
				t.Errorf("archived: %v", err)
			}
			_, err := f.svc.Restore(ctx, agcLeader, c.ID)
			return err
		},
		"reopened": func() error {
			_, err := f.svc.Reopen(ctx, agcLeader, c.ID)
			return err
		},
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		read(what, 2)
	}
	before := store.reads
	for range 2 {
		if _, err := public.Result(ctx, "yok-000000"); !errors.Is(err, competition.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if store.reads-before != 2 {
		t.Error("a missing result is kept")
	}

	var off *competition.Public
	off.Forget()
	if off.Watch(f.store) != f.store {
		t.Error("without the public results the store is watched")
	}
}
