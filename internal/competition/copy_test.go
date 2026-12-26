package competition_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func copyAt(t *testing.T, s string) *time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return &at
}

// publishedEvent is a published Event of team.
func (f fixture) publishedEvent(t *testing.T, team string, start *time.Time) event.Event {
	t.Helper()
	ev, err := f.events.Create(t.Context(), event.Event{Name: "Hedef", Location: "YTÜ", OwnerTeam: team, StartDate: start, Active: true})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func (f fixture) copyOf(t *testing.T, source uuid.UUID, target event.Event) competition.Competition {
	t.Helper()
	c, fresh, err := f.svc.Copy(t.Context(), ykMember, target.ID, competition.CopyInput{ID: uuid.New(), SourceID: source})
	if err != nil || !fresh {
		t.Fatalf("copy: fresh %v, %v", fresh, err)
	}
	return c
}

func TestServiceCopy(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	// The history names who copied by their account.
	if _, _, err := f.users.Upsert(t.Context(), user.User{ID: uuid.MustParse(agcLeader.ID), Email: "lider@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	runCopy(t, f)
}

func TestPostgresCopyCompetition(t *testing.T) {
	f, _ := postgresFixture(t)
	runCopy(t, f)
}

// runCopy copies a scored, cancelled Competition: its settings come, its
// people, results and status do not; the same request again is the same copy.
func runCopy(t *testing.T, f fixture) {
	ctx := t.Context()
	description, private := "Haftalık yarışma", false
	mode, least, most := competition.ModeBoth, 2, 4
	source, err := f.svc.Update(ctx, agcLeader, f.create(t).ID, competition.UpdateInput{
		Description: &description, PublicResults: &private, EntrantMode: &mode, TeamMin: &least, TeamMax: &most,
	})
	if err != nil {
		t.Fatal(err)
	}
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, source.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, source.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(10)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, source.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}
	target := f.publishedEvent(t, "AGC", nil)

	in := competition.CopyInput{ID: uuid.New(), SourceID: source.ID}
	got, fresh, err := f.svc.Copy(ctx, agcLeader, target.ID, in)
	if err != nil || !fresh {
		t.Fatalf("copy: fresh %v, %v", fresh, err)
	}
	if got.ID != in.ID || got.EventID != target.ID || got.OwnerTeam != "AGC" || got.Name != source.Name || got.Description != description ||
		got.EntrantMode != source.EntrantMode || got.Status != competition.StatusDraft || got.CancelReason != "" || got.PublicResults ||
		got.LatestResult != nil || !got.Can.Publish || got.CreatedBy == nil || got.CreatedBy.String() != agcLeader.ID {
		t.Fatalf("copy %+v", got)
	}
	if got.EntrantMode != mode || got.TeamMin == nil || *got.TeamMin != least || got.TeamMax == nil || *got.TeamMax != most {
		t.Fatalf("copy's teams: %s %v %v", got.EntrantMode, got.TeamMin, got.TeamMax)
	}
	if got.Slug == "" || got.Slug == source.Slug {
		t.Fatalf("copy's slug %q, the source's %q", got.Slug, source.Slug)
	}
	if len(got.Stages) != 1 || got.Stages[0].ID == source.Stages[0].ID || got.Stages[0].CompetitionID != got.ID || got.Stages[0].Strategy != "manual" {
		t.Fatalf("stages %+v", got.Stages)
	}
	if list, err := f.svc.Entrants(ctx, agcLeader, got.ID); err != nil || len(list) != 0 {
		t.Fatalf("entrants %+v %v", list, err)
	}
	if list, err := f.svc.Entries(ctx, agcLeader, got.ID); err != nil || len(list) != 0 {
		t.Fatalf("entries %+v %v", list, err)
	}
	history, err := f.svc.History(ctx, agcLeader, got.ID)
	if err != nil || len(history) != 1 || history[0].Kind != audit.CopiedFrom || history[0].Basis != "leader" ||
		history[0].ActorID == nil || history[0].ActorID.String() != agcLeader.ID ||
		*history[0].Data.CompetitionID != source.ID || *history[0].Data.EventID != f.event.ID {
		t.Fatalf("history %+v %v", history, err)
	}

	// The same request finds the copy, as it is now, even when the source is
	// gone and the Event cancelled.
	name := "Hafta 4"
	if _, err := f.svc.Update(ctx, agcLeader, got.ID, competition.UpdateInput{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Archive(ctx, agcLeader, source.ID); err != nil {
		t.Fatal(err)
	}
	again, fresh, err := f.svc.Copy(ctx, agcLeader, target.ID, in)
	if err != nil || fresh || again.ID != got.ID || again.Name != name || again.OwnerTeam != "AGC" {
		t.Fatalf("again: %+v fresh %v, %v", again, fresh, err)
	}
	if ok, err := f.events.Cancel(ctx, target.ID, nil, "", false); err != nil || !ok {
		t.Fatalf("cancel the Event: %v %v", ok, err)
	}
	if _, fresh, err := f.svc.Copy(ctx, agcLeader, target.ID, in); err != nil || fresh {
		t.Fatalf("again in a cancelled Event: fresh %v, %v", fresh, err)
	}
	list, err := f.svc.ListByEvent(ctx, agcLeader, target.ID, lifecycle.CurrentOnly)
	if err != nil || len(list) != 1 {
		t.Fatalf("copies %+v %v", list, err)
	}
}

func TestServiceCopyItems(t *testing.T) {
	t.Parallel()
	runCopyItems(t, newFixture(t, memoryStore))
}

func TestPostgresCopyItems(t *testing.T) {
	f, _ := postgresFixture(t)
	runCopyItems(t, f)
}

// runCopyItems copies a Competition scored by questions: the copy has them,
// but the archived one, as its own.
func runCopyItems(t *testing.T, f fixture) {
	ctx := t.Context()
	pr := f.problems(t, 1)
	last := pr.item(t, competition.ItemInput{Key: new("C")})
	if _, err := pr.edit(t, pr.b.ID, competition.ItemInput{Archived: new(true)}); err != nil {
		t.Fatal(err)
	}

	got := f.copyOf(t, pr.id, f.publishedEvent(t, "AGC", nil))
	copied := got.Stages[0]
	if copied.ID == pr.stage || copied.Strategy != "problems" {
		t.Fatalf("stage %+v", copied)
	}
	items, err := f.svc.Items(ctx, agcLeader, got.ID, copied.ID)
	if err != nil || len(items) != 2 {
		t.Fatalf("questions %+v %v", items, err)
	}
	for i, from := range []competition.Item{pr.a, last} {
		if item := items[i]; item.ID == from.ID || item.StageID != copied.ID || item.Position != i+1 || item.Key != from.Key ||
			item.Name != from.Name || string(item.Config) != string(from.Config) || item.ArchivedAt != nil {
			t.Errorf("question %d: %+v from %+v", i, item, from)
		}
	}

	// The two lists are apart from then on.
	if _, err := f.svc.UpdateItem(ctx, agcLeader, got.ID, copied.ID, items[0].ID, competition.ItemInput{Name: new("Yollar")}); err != nil {
		t.Fatal(err)
	}
	if source, err := f.svc.Items(ctx, agcLeader, pr.id, pr.stage); err != nil || len(source) != 3 || source[0].Name != pr.a.Name {
		t.Errorf("the source's questions %+v %v", source, err)
	}
	if _, err := f.svc.UpdateItem(ctx, agcLeader, got.ID, copied.ID, pr.a.ID, competition.ItemInput{Name: new("x")}); !errors.Is(err, competition.ErrItemNotFound) {
		t.Errorf("the source's question in the copy: %v", err)
	}
}

func TestServiceCopyJudgedStage(t *testing.T) {
	t.Parallel()
	runCopyJudgedStage(t, newFixture(t, memoryStore))
}

func TestPostgresCopyJudgedStage(t *testing.T) {
	f, _ := postgresFixture(t)
	runCopyJudgedStage(t, f)
}

// runCopyJudgedStage copies a Competition judges score. No new Stage is one
// while judging is off: the copy's is scored by hand, without the criteria.
func runCopyJudgedStage(t *testing.T, f fixture) {
	off := f
	f = f.judging()
	pr := f.problems(t, 1)
	config := `{"preset":"weighted","minJudges":2}`
	if _, err := pr.set(t, competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(config), ClearItemConfigs: true, Visibility: new(competition.VisibilityHidden)}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		f                fixture
		strategy, config string
		items            int
	}{"on": {f, "rubric", config, 2}, "off": {off, "manual", `{}`, 0}} {
		copied := c.f.copyOf(t, pr.id, f.publishedEvent(t, "AGC", nil)).Stages[0]
		items, err := c.f.svc.Items(t.Context(), agcLeader, copied.CompetitionID, copied.ID)
		if err != nil || copied.Strategy != c.strategy || string(bytes.ReplaceAll(copied.Config, []byte(" "), nil)) != c.config || len(items) != c.items {
			t.Errorf("judging %s: %+v, %d criteria, %v", name, copied, len(items), err)
		}
	}
}

func TestServiceCopyRefusals(t *testing.T) {
	t.Parallel()
	runCopyRefusals(t, newFixture(t, memoryStore))
}

func TestPostgresCopyRefusals(t *testing.T) {
	f, _ := postgresFixture(t)
	runCopyRefusals(t, f)
}

func runCopyRefusals(t *testing.T, f fixture) {
	ctx := t.Context()
	source, other, archived := f.create(t), f.create(t), f.create(t)
	if err := f.svc.Archive(ctx, agcLeader, archived.ID); err != nil {
		t.Fatal(err)
	}
	target, elsewhere := f.publishedEvent(t, "AGC", nil), f.publishedEvent(t, "AGC", nil)
	cancelled, gone := f.publishedEvent(t, "AGC", nil), f.publishedEvent(t, "AGC", nil)
	if ok, err := f.events.Cancel(ctx, cancelled.ID, nil, "", false); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	inGone, err := f.svc.Create(ctx, agcLeader, gone.ID, competition.CreateInput{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.events.Archive(ctx, gone.ID, nil); err != nil {
		t.Fatal(err)
	}
	made := f.copyOf(t, source.ID, target)
	archivedCopy := f.copyOf(t, source.ID, target)
	if err := f.svc.Archive(ctx, agcLeader, archivedCopy.ID); err != nil {
		t.Fatal(err)
	}
	blank := "  "
	for name, tc := range map[string]struct {
		event uuid.UUID
		in    competition.CopyInput
		want  error
	}{
		"archived source":           {target.ID, competition.CopyInput{ID: uuid.New(), SourceID: archived.ID}, competition.ErrNotFound},
		"source of archived Event":  {target.ID, competition.CopyInput{ID: uuid.New(), SourceID: inGone.ID}, competition.ErrNotFound},
		"no source":                 {target.ID, competition.CopyInput{ID: uuid.New(), SourceID: uuid.New()}, competition.ErrNotFound},
		"cancelled target":          {cancelled.ID, competition.CopyInput{ID: uuid.New(), SourceID: source.ID}, event.ErrCancelled},
		"archived target":           {gone.ID, competition.CopyInput{ID: uuid.New(), SourceID: source.ID}, competition.ErrNotFound},
		"no target":                 {uuid.New(), competition.CopyInput{ID: uuid.New(), SourceID: source.ID}, competition.ErrNotFound},
		"id of another source":      {target.ID, competition.CopyInput{ID: made.ID, SourceID: other.ID}, competition.ErrConflict},
		"id in another Event":       {elsewhere.ID, competition.CopyInput{ID: made.ID, SourceID: source.ID}, competition.ErrConflict},
		"id of an archived copy":    {target.ID, competition.CopyInput{ID: archivedCopy.ID, SourceID: source.ID}, competition.ErrConflict},
		"id of one that is no copy": {f.event.ID, competition.CopyInput{ID: other.ID, SourceID: source.ID}, competition.ErrConflict},
		"blank name":                {target.ID, competition.CopyInput{ID: uuid.New(), SourceID: source.ID, Name: &blank}, competition.ErrNameRequired},
		"no id":                     {target.ID, competition.CopyInput{SourceID: source.ID}, competition.ErrInvalid},
	} {
		if _, fresh, err := f.svc.Copy(ctx, agcLeader, tc.event, tc.in); !errors.Is(err, tc.want) || fresh {
			t.Errorf("%s: fresh %v, %v, want %v", name, fresh, err, tc.want)
		}
	}
	// The store checks the Events and the source again on its own.
	for name, tc := range map[string]struct {
		w    competition.CopyWrite
		want error
	}{
		"archived source":          {competition.CopyWrite{ID: uuid.New(), SourceID: archived.ID, EventID: target.ID}, competition.ErrNotFound},
		"source of archived Event": {competition.CopyWrite{ID: uuid.New(), SourceID: inGone.ID, EventID: target.ID}, competition.ErrNotFound},
		"no source":                {competition.CopyWrite{ID: uuid.New(), SourceID: uuid.New(), EventID: target.ID}, competition.ErrNotFound},
		"cancelled target":         {competition.CopyWrite{ID: uuid.New(), SourceID: source.ID, EventID: cancelled.ID}, event.ErrCancelled},
		"archived target":          {competition.CopyWrite{ID: uuid.New(), SourceID: source.ID, EventID: gone.ID}, competition.ErrNotFound},
		"id taken":                 {competition.CopyWrite{ID: made.ID, SourceID: source.ID, EventID: target.ID}, competition.ErrConflict},
	} {
		if _, err := f.store.Copy(ctx, tc.w); !errors.Is(err, tc.want) {
			t.Errorf("store, %s: %v, want %v", name, err, tc.want)
		}
	}
	// Nothing was written; the same Event may be the target, with a new name.
	if list, err := f.svc.ListByEvent(ctx, agcLeader, target.ID, lifecycle.All); err != nil || len(list) != 2 {
		t.Fatalf("copies in the target %+v %v", list, err)
	}
	name := " Final "
	same, _, err := f.svc.Copy(ctx, agcLeader, f.event.ID, competition.CopyInput{ID: uuid.New(), SourceID: source.ID, Name: &name})
	if err != nil || same.Name != "Final" || same.EventID != f.event.ID {
		t.Fatalf("into the same Event: %+v %v", same, err)
	}
}

// Both Events' Competitions have to be the copier's to manage; who may not
// read the source is not told that it is there.
func TestServiceCopyAuthorization(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	source := f.create(t) // AGC's
	inAGC, inWEBLAB := f.publishedEvent(t, "AGC", nil), f.publishedEvent(t, "WEBLAB", nil)
	draft, err := f.events.Create(t.Context(), event.Event{Name: "Taslak", Location: "YTÜ", OwnerTeam: "AGC", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	const agc, weblab = "/UYELER/ARGE/ALGOLAB/AGC", "/UYELER/ARGE/WEBLAB"
	person := func(groups ...string) authz.Principal {
		return authz.Principal{ID: uuid.NewString(), Groups: groups}
	}
	for _, tc := range []struct {
		name   string
		p      authz.Principal
		target event.Event
		want   error
	}{
		{"both", agcLeader, inAGC, nil},
		{"both, of two teams", person(agc+"/LIDERLER", weblab+"/LIDERLER"), inWEBLAB, nil},
		{"Privileged", ykMember, inWEBLAB, nil},
		{"both, into a draft", agcLeader, draft, nil},
		{"no right on the target", agcLeader, inWEBLAB, competition.ErrForbidden},
		{"none on the source", person(weblab + "/LIDERLER"), inWEBLAB, competition.ErrNotFound},
		{"a member on the source", person(agc, weblab+"/LIDERLER"), inWEBLAB, competition.ErrNotFound},
		{"reads the source only", person("/UYELER/DK", weblab+"/LIDERLER"), inWEBLAB, competition.ErrForbidden},
		{"a member of both", agcMember, inAGC, competition.ErrForbidden},
		{"neither", person(), inAGC, competition.ErrForbidden},
		{"a draft they may not see", person(weblab + "/LIDERLER"), draft, competition.ErrNotFound},
	} {
		_, fresh, err := f.svc.Copy(t.Context(), tc.p, tc.target.ID, competition.CopyInput{ID: uuid.New(), SourceID: source.ID})
		if !errors.Is(err, tc.want) || fresh != (tc.want == nil) {
			t.Errorf("%s: fresh %v, %v, want %v", tc.name, fresh, err, tc.want)
		}
	}
	// The team's setting lets its members.
	members := f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	in := competition.CopyInput{ID: uuid.New(), SourceID: source.ID}
	if _, _, err := members.svc.Copy(t.Context(), agcMember, inAGC.ID, in); err != nil {
		t.Fatalf("a member through the setting: %v", err)
	}
	if history, err := members.svc.History(t.Context(), agcMember, in.ID); err != nil || history[0].Basis != "member_setting" {
		t.Fatalf("history %+v %v", history, err)
	}
	// The retry is the copy's organizer's, not whoever knows the id.
	if _, _, err := f.svc.Copy(t.Context(), agcMember, inAGC.ID, in); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("the same id without the right: %v", err)
	}
}

// stage gives the Competition's one stage dates, and a second without.
func stage(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, start, end *time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `UPDATE competition_stages
		SET name = 'Ön eleme', config = '{"tieChain": ["shared"]}', config_version = 2, starts_at = $2, ends_at = $3
		WHERE competition_id = $1`, id, start, end); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO competition_stages (id, competition_id, position, name, strategy)
		VALUES ($1, $2, 2, 'Final', 'manual')`, uuid.New(), id); err != nil {
		t.Fatal(err)
	}
}

// The stages come with their settings; their dates move with the two
// Events' starts on Istanbul's wall clock, or do not come.
func TestPostgresCopyMovesStageDates(t *testing.T) {
	f, pool := postgresFixture(t)
	for _, tc := range []struct {
		name                 string
		source, target       *time.Time
		stageStart, stageEnd string
		wantStart, wantEnd   string
	}{
		{"both dated", copyAt(t, "2026-11-04T18:00:00+03:00"), copyAt(t, "2026-11-11T19:30:00+03:00"),
			"2026-11-04T18:30:00+03:00", "2026-11-04T23:00:00+03:00", "2026-11-11T20:00:00+03:00", "2026-11-12T00:30:00+03:00"},
		// Türkiye kept summer time until 2016: 18:30 stays 18:30.
		{"across the clock change", copyAt(t, "2015-07-01T18:00:00+03:00"), copyAt(t, "2015-12-02T18:00:00+02:00"),
			"2015-07-01T18:30:00+03:00", "2015-07-01T20:00:00+03:00", "2015-12-02T18:30:00+02:00", "2015-12-02T20:00:00+02:00"},
		{"source undated", nil, copyAt(t, "2026-11-11T18:00:00+03:00"), "2026-11-04T18:30:00+03:00", "2026-11-04T20:00:00+03:00", "", ""},
		{"target undated", copyAt(t, "2026-11-04T18:00:00+03:00"), nil, "2026-11-04T18:30:00+03:00", "2026-11-04T20:00:00+03:00", "", ""},
		{"neither", nil, nil, "2026-11-04T18:30:00+03:00", "2026-11-04T20:00:00+03:00", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := f.publishedEvent(t, "AGC", tc.source)
			source, err := f.svc.Create(t.Context(), agcLeader, from.ID, competition.CreateInput{Name: tc.name})
			if err != nil {
				t.Fatal(err)
			}
			stage(t, pool, source.ID, copyAt(t, tc.stageStart), copyAt(t, tc.stageEnd))
			got := f.copyOf(t, source.ID, f.publishedEvent(t, "AGC", tc.target))
			if len(got.Stages) != 2 || got.Stages[0].Name != "Ön eleme" || got.Stages[0].ConfigVersion != 2 ||
				string(got.Stages[0].Config) != `{"tieChain": ["shared"]}` || got.Stages[1].Name != "Final" || got.Stages[1].Position != 2 {
				t.Fatalf("stages %+v", got.Stages)
			}
			for _, date := range []struct {
				got  *time.Time
				want string
			}{{got.Stages[0].StartsAt, tc.wantStart}, {got.Stages[0].EndsAt, tc.wantEnd}, {got.Stages[1].StartsAt, ""}} {
				switch {
				case date.want == "" && date.got != nil:
					t.Errorf("date %v, want none", date.got)
				case date.want != "" && (date.got == nil || !date.got.Equal(*copyAt(t, date.want))):
					t.Errorf("date %v, want %s", date.got, date.want)
				}
			}
		})
	}
}

// What hangs on a Competition stays behind, table by table.
func TestPostgresCopyLeavesPeopleAndResults(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	source := f.create(t)
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, source.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, source.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(10)}); err != nil {
		t.Fatal(err)
	}
	bonus := pts(1)
	if _, err := f.svc.Adjust(ctx, agcLeader, source.ID, competition.AdjustmentInput{EntrantID: entrants[0].ID, Kind: "bonus", Points: &bonus, Reason: "Erken"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(ctx, agcLeader, source.ID); err != nil {
		t.Fatal(err)
	}
	preview, err := f.svc.PreviewResult(ctx, agcLeader, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, source.ID, competition.PublishInput{BasedOn: preview.BasedOn}); err != nil {
		t.Fatal(err)
	}
	copied := f.copyOf(t, source.ID, f.publishedEvent(t, "AGC", nil))
	for table, want := range map[string][2]int{
		"competition_stages":          {1, 1},
		"competition_entrants":        {1, 0},
		"competition_entrant_members": {1, 0},
		"competition_submissions":     {1, 0},
		"competition_adjustments":     {1, 0},
		"competition_results":         {1, 0},
	} {
		for i, id := range []uuid.UUID{source.ID, copied.ID} {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE competition_id = $1`, id).Scan(&n); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			if n != want[i] {
				t.Errorf("%s: %d rows of %s, want %d", table, n, []string{"the source", "the copy"}[i], want[i])
			}
		}
	}
}

// Requests with one id at once write one copy; from two sources, one of them
// is refused.
func TestPostgresConcurrentCopies(t *testing.T) {
	f, _ := postgresFixture(t)
	source, other := f.create(t), f.create(t)
	target := f.publishedEvent(t, "AGC", nil)
	type answer struct {
		fresh bool
		err   error
	}
	run := func(sources ...uuid.UUID) []answer {
		id := uuid.New()
		start, answers := make(chan struct{}), make(chan answer)
		for _, s := range sources {
			go func() {
				<-start
				_, fresh, err := f.svc.Copy(t.Context(), agcLeader, target.ID, competition.CopyInput{ID: id, SourceID: s})
				answers <- answer{fresh, err}
			}()
		}
		close(start)
		out := make([]answer, 0, len(sources))
		for range sources {
			out = append(out, <-answers)
		}
		return out
	}
	isFresh := func(a answer) bool { return a.fresh }
	same := run(source.ID, source.ID, source.ID, source.ID)
	if slices.ContainsFunc(same, func(a answer) bool { return a.err != nil }) || len(slices.DeleteFunc(slices.Clone(same), func(a answer) bool { return !a.fresh })) != 1 {
		t.Fatalf("one source: %+v", same)
	}
	two := run(source.ID, other.ID)
	if !slices.ContainsFunc(two, isFresh) || !slices.ContainsFunc(two, func(a answer) bool { return errors.Is(a.err, competition.ErrConflict) }) {
		t.Fatalf("two sources: %+v", two)
	}
	if list, err := f.svc.ListByEvent(t.Context(), agcLeader, target.ID, lifecycle.CurrentOnly); err != nil || len(list) != 2 {
		t.Fatalf("copies %+v %v", list, err)
	}
}

// A Competition is not created in a cancelled Event, whoever asks; those it
// had stay readable, and an archived one stays archived until the
// cancellation is undone, unless it is cancelled itself.
func TestServiceCreateInACancelledEvent(t *testing.T) {
	t.Parallel()
	runCreateInACancelledEvent(t, newFixture(t, memoryStore))
}

func TestPostgresCreateInACancelledEvent(t *testing.T) {
	f, _ := postgresFixture(t)
	runCreateInACancelledEvent(t, f)
}

func runCreateInACancelledEvent(t *testing.T, f fixture) {
	ctx := t.Context()
	kept, archived, called := f.create(t), f.create(t), f.create(t)
	if _, err := f.svc.Cancel(ctx, agcLeader, called.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{archived.ID, called.ID} {
		if err := f.svc.Archive(ctx, agcLeader, id); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := f.events.Cancel(ctx, f.event.ID, nil, "", false); err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	for name, tc := range map[string]struct {
		p    authz.Principal
		want error
	}{
		"the Leader": {agcLeader, event.ErrCancelled},
		"Privileged": {ykMember, event.ErrCancelled},
		"a member":   {agcMember, competition.ErrForbidden},
	} {
		if _, err := f.svc.Create(ctx, tc.p, f.event.ID, competition.CreateInput{Name: "x"}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if list, err := f.svc.ListByEvent(ctx, agcLeader, f.event.ID, lifecycle.All); err != nil || len(list) != 3 {
		t.Errorf("competitions %+v %v", list, err)
	}
	if _, err := f.svc.Restore(ctx, agcLeader, archived.ID); !errors.Is(err, event.ErrCancelled) {
		t.Errorf("restore: %v", err)
	}
	if history, err := f.store.History(ctx, archived.ID); err != nil || history[0].Kind != audit.Archived {
		t.Errorf("history after the refused restore %+v %v", history, err)
	}
	// One cancelled itself comes back, cancelled.
	if got, err := f.svc.Restore(ctx, agcLeader, called.ID); err != nil || got.ArchivedAt != nil || got.Status != competition.StatusCancelled {
		t.Errorf("restore of a cancelled one: %+v %v", got, err)
	}
	// One that is not archived has nothing to restore: no refusal.
	if _, err := f.svc.Restore(ctx, agcLeader, kept.ID); err != nil {
		t.Errorf("restore of one not archived: %v", err)
	}
	// Undone, it takes them again.
	if ok, err := f.events.Uncancel(ctx, f.event.ID, nil, false); err != nil || !ok {
		t.Fatalf("uncancel: %v %v", ok, err)
	}
	if got, err := f.svc.Restore(ctx, agcLeader, archived.ID); err != nil || got.ArchivedAt != nil || got.Status != competition.StatusDraft {
		t.Errorf("restore after the cancellation is undone: %+v %v", got, err)
	}
	f.create(t)
}

// A copy, a new Competition or a restored one that races the Event's
// cancellation waits for it, and is refused.
func TestPostgresNewCompetitionWaitsForTheEventsCancellation(t *testing.T) {
	f, pool := postgresFixture(t)
	for name, write := range map[string]func(source, target, archived uuid.UUID) error{
		"copy": func(source, target, _ uuid.UUID) error {
			_, _, err := f.svc.Copy(t.Context(), agcLeader, target, competition.CopyInput{ID: uuid.New(), SourceID: source})
			return err
		},
		"restore": func(_, _, archived uuid.UUID) error {
			_, err := f.svc.Restore(t.Context(), agcLeader, archived)
			return err
		},
		"create": func(_, target, _ uuid.UUID) error {
			_, err := f.svc.Create(t.Context(), agcLeader, target, competition.CreateInput{Name: "x"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { runWaitsForCancellation(t, f, pool, write) })
	}
}

func runWaitsForCancellation(t *testing.T, f fixture, pool *pgxpool.Pool, write func(source, target, archived uuid.UUID) error) {
	ctx := t.Context()
	source := f.create(t)
	target := f.publishedEvent(t, "AGC", nil)
	archived := f.copyOf(t, source.ID, target)
	if err := f.svc.Archive(ctx, agcLeader, archived.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE events SET status = 'cancelled', cancelled_at = now() WHERE id = $1`, target.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write(source.ID, target.ID, archived.ID) }()
	deadline := time.Now().Add(10 * time.Second)
	for waiting := 0; waiting == 0; {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the write did not wait for the cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, event.ErrCancelled) {
		t.Fatalf("after the cancellation: %v", err)
	}
}
