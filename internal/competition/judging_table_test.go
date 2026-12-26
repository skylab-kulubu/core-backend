package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// judgedStore is a store with what the judges gave.
type judgedStore struct {
	competition.Store
	given *[]competition.JudgedScore
}

func (s judgedStore) JudgedScores(context.Context, uuid.UUID) ([]competition.JudgedScore, error) {
	return *s.given, nil
}

// panel is several with a first Stage that judges score by two criteria,
// tasarim of weight 3 and kod of 1, and with what they gave.
type panel struct {
	several
	given  *[]competition.JudgedScore
	queues left
	items  []competition.Item
}

func newPanel(t *testing.T, names ...string) panel {
	t.Helper()
	p := panel{several: newFixture(t, memoryStore).several(t, names...), given: &[]competition.JudgedScore{}, queues: left{}}
	p.fixture = p.withJudges(judgedStore{Store: p.store, given: p.given}, p.queues)
	if _, err := p.svc.UpdateStage(t.Context(), agcLeader, p.id, p.first,
		competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(`{"preset":"weighted","minJudges":2}`), Reason: "Jüri"}); err != nil {
		t.Fatal(err)
	}
	for key, config := range map[string]string{"tasarim": `{"weight":3}`, "kod": `{}`} {
		if _, err := p.svc.CreateItem(t.Context(), agcLeader, p.id, p.first, competition.ItemInput{Key: &key, Name: &key, Config: json.RawMessage(config), Reason: "Kriter"}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := p.svc.Items(t.Context(), agcLeader, p.id, p.first)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(items, func(a, b competition.Item) int { return len(b.Key) - len(a.Key) })
	p.items = items
	return p
}

// gives writes a judge's points on the first Stage's criteria, at.
func (p panel) gives(judge uuid.UUID, name string, at time.Time, design, code float64) {
	*p.given = append(*p.given, competition.JudgedScore{ID: uuid.New(), StageID: p.first, RecordedAt: at,
		JudgeScore: scoring.JudgeScore{JudgeID: judge, EntrantID: p.entrants[name], Points: map[uuid.UUID]scoring.Points{p.items[0].ID: pts(design), p.items[1].ID: pts(code)}}})
}

func codes(p competition.ResultPreview) map[string][]uuid.UUID {
	out := map[string][]uuid.UUID{}
	for _, w := range p.Warnings {
		out[w.Code] = w.EntrantIDs
	}
	return out
}

// What the judges gave is the organizers' table, now and at any moment before,
// and the preview says whose judges are not complete.
func TestJudgedTable(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada", "Bob", "Cem")
	ctx := t.Context()
	grace, linus := uuid.New(), uuid.New()
	before, later := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	p.gives(grace, "Ada", before, 4, 8)
	p.gives(linus, "Ada", before, 6, 8)
	p.gives(grace, "Bob", before, 10, 10)
	(*p.given)[2].RevokedAt = &later
	p.gives(grace, "Bob", later, 4, 4)

	board := p.several.board(t, p.first)
	if got := p.table(t, p.first); got != "1 Ada 23, 2 Bob 16, - Cem" {
		t.Fatalf("table %q", got)
	}
	ada, bob, cem := board.Rows[0], board.Rows[1], board.Rows[2]
	if ada.PartiallyJudged || !bob.PartiallyJudged || cem.PartiallyJudged || cem.Score != nil {
		t.Fatalf("partially judged: %t, %t, %t", ada.PartiallyJudged, bob.PartiallyJudged, cem.PartiallyJudged)
	}
	if design := ada.Items[0]; design.ItemID != board.Rows[1].Items[0].ItemID || design.Judges == nil || *design.Judges != 2 {
		t.Fatalf("Ada's criterion %+v", design)
	}
	then, err := p.svc.LeaderboardAt(ctx, agcLeader, p.id, &p.first, new(time.Now().Add(time.Minute)))
	if err != nil || then.Rows[0].EntrantID != p.entrants["Bob"] || *then.Rows[0].Score != pts(40) {
		t.Fatalf("before Bob's changed: %+v, %v", then.Rows, err)
	}
	if then.Public.Audience != competition.AudienceNobody || !then.AheadOfPublic {
		t.Fatalf("public: %+v", then.Public)
	}

	// The final alone decides; made of both Stages, whoever is judged in part
	// in one of them is.
	p.advance(t, p.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: p.ids("Ada", "Bob")})
	p.several.score(t, p.final, "Ada 10, Bob 20")
	if got := codes(p.preview(t, p.id)); got[competition.WarningPartiallyJudged] != nil {
		t.Fatalf("the final's warnings %v", got)
	}
	if _, err := p.rule(t, competition.Composite{Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax}, 50, 50); err != nil {
		t.Fatal(err)
	}
	preview := p.preview(t, p.id)
	if got := codes(preview)[competition.WarningPartiallyJudged]; !slices.Equal(got, p.ids("Bob")) {
		t.Fatalf("partially judged: %q", p.named(got))
	}
	for _, row := range preview.Rows {
		if row.PartiallyJudged != (row.EntrantID == p.entrants["Bob"]) {
			t.Errorf("row %+v", row)
		}
	}
	// Another score is another result.
	p.gives(linus, "Bob", time.Now(), 4, 4)
	if again := p.preview(t, p.id); again.BasedOn == preview.BasedOn || codes(again)[competition.WarningPartiallyJudged] != nil {
		t.Errorf("after the second judge: %v", codes(again))
	}
}

// reads are the ways to what the judges gave in the first Stage, an answer to
// a decision about it included.
func (p panel) reads(ctx context.Context) map[string]func(authz.Principal) error {
	return map[string]func(authz.Principal) error{
		"the table": func(o authz.Principal) error {
			_, err := p.svc.LeaderboardAt(ctx, o, p.id, &p.first, nil)
			return err
		},
		"the table before": func(o authz.Principal) error {
			_, err := p.svc.LeaderboardAt(ctx, o, p.id, &p.first, new(time.Now()))
			return err
		},
		"the file": func(o authz.Principal) error {
			_, err := p.svc.ExportLeaderboard(ctx, o, p.id, &p.first, false)
			return err
		},
		"whom it takes": func(o authz.Principal) error {
			_, err := p.svc.Advance(ctx, o, p.id, p.first, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(1), EntrantIDs: []uuid.UUID{}, Reason: "Kim önde"})
			return err
		},
		"who is tied": func(o authz.Principal) error {
			_, err := p.svc.Adjust(ctx, o, p.id, competition.AdjustmentInput{StageID: &p.first, EntrantID: p.entrants[p.names[len(p.names)-1]], Kind: competition.AdjustmentTiebreak, Reason: "Kim eşit"})
			return err
		},
	}
}

// An organizer who competes sees nothing of what the judges gave the others
// before the first result, however they ask and whether judging is still on:
// they would know whom to beat. What is typed in they see as ever.
func TestAnOrganizerWhoCompetesSeesNoJudgedScore(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada", "Bob")
	ctx, on := t.Context(), p.fixture
	p.gives(uuid.New(), "Bob", time.Now(), 4, 4)
	ada, off := authz.Principal{ID: p.people["Ada"].ID, Groups: agcLeader.Groups}, p.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy()))
	closed := func(what string, want bool, reads map[string]func(authz.Principal) error) {
		t.Helper()
		for name, read := range reads {
			if err := read(ada); errors.Is(err, competition.ErrCompetesHere) != want {
				t.Errorf("%s: %s %v, want closed: %t", what, name, err, want)
			}
			if err := read(ykMember); errors.Is(err, competition.ErrCompetesHere) {
				t.Errorf("%s: %s, for one who does not compete: %v", what, name, err)
			}
		}
	}
	closed("before the result", true, p.reads(ctx))
	p.fixture = off
	closed("with judging off", true, p.reads(ctx))
	p.fixture = on
	if err := p.reads(ctx)["whom it takes"](p.people["Bob"]); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("one who is no organizer: %v", err)
	}
	preview := map[string]func(authz.Principal) error{"the result": func(o authz.Principal) error {
		_, err := p.svc.PreviewResult(ctx, o, p.id)
		return err
	}, "the final's table": func(o authz.Principal) error {
		_, err := p.svc.LeaderboardAt(ctx, o, p.id, &p.final, nil)
		return err
	}}
	p.advance(t, p.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: p.ids("Ada", "Bob")})
	p.several.score(t, p.final, "Ada 10, Bob 20")
	closed("of the final, typed in", false, preview)
	if _, err := p.rule(t, competition.Composite{Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax}, 50, 50); err != nil {
		t.Fatal(err)
	}
	delete(preview, "the final's table")
	closed("of both", true, preview)
	*p.given = nil // the store publishes what it has itself
	p.publish(t, p.id, "")
	closed("published", false, preview)
	closed("published", false, p.reads(ctx))
}

// Nor does the organizer who competes and has the Stage scored by hand see what
// it was while judges scored it.
func TestAJudgedMomentStaysClosedToWhoeverCompetes(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada", "Bob")
	ctx := t.Context()
	p.gives(uuid.New(), "Bob", time.Now().Add(-time.Hour), 4, 4)
	ada := authz.Principal{ID: p.people["Ada"].ID, Groups: agcLeader.Groups}
	judged := time.Now()
	time.Sleep(time.Millisecond)
	if _, err := p.svc.UpdateStage(ctx, ada, p.id, p.first, competition.StageInput{Strategy: new("manual"), Reason: "Elle"}); err != nil {
		t.Fatal(err)
	}
	by := func(who authz.Principal, at *time.Time) error {
		_, err := p.svc.LeaderboardAt(ctx, who, p.id, &p.first, at)
		return err
	}
	wantErr(t, "a moment it was judged", by(ada, &judged), competition.ErrCompetesHere)
	for what, err := range map[string]error{"now": by(ada, nil), "a moment since": by(ada, new(time.Now())), "for one who does not compete": by(ykMember, &judged)} {
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// Who advanced from a Stage judges scored says no order to the organizer who
// competes once the Stage is archived either, whether judging is still on or
// not.
func TestWhoAdvancedFromAnArchivedStageSaysNoOrder(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Cem", "Ada", "Bob")
	ctx := t.Context()
	if _, err := p.svc.AddStage(ctx, agcLeader, p.id, competition.AddStageInput{Name: "Büyük final"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.UpdateStage(ctx, agcLeader, p.id, p.final, competition.StageInput{Strategy: new("rubric"), Config: json.RawMessage(`{"preset":"weighted"}`), Reason: "Jüri"}); err != nil {
		t.Fatal(err)
	}
	into := p.advance(t, p.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: p.ids("Cem", "Ada", "Bob")})
	from := p.advance(t, p.final, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: p.ids("Bob", "Cem", "Ada")})
	p.undo(t, from.ID)
	p.undo(t, into.ID)
	if _, err := p.svc.ArchiveStage(ctx, agcLeader, p.id, p.final, "Tek eleme"); err != nil {
		t.Fatal(err)
	}
	ada := authz.Principal{ID: p.people["Ada"].ID, Groups: agcLeader.Groups}
	on, off := p.fixture, p.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy()))
	for _, c := range []struct {
		name  string
		f     fixture
		p     authz.Principal
		order string
	}{
		{"judging on, one who competes", on, ada, "Ada Bob Cem"},
		{"judging off, one who competes", off, ada, "Ada Bob Cem"},
		{"judging off, one who does not", off, ykMember, "Bob Cem Ada"},
	} {
		list, err := c.f.svc.Advancements(ctx, c.p, p.id)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(list, func(a competition.Advancement) bool { return a.ID == from.ID })
		if got := p.named(list[at].EntrantIDs); got != c.order || (list[at].Outdated == nil) != (c.order == "Ada Bob Cem") {
			t.Errorf("%s: %s, outdated %v", c.name, got, list[at].Outdated)
		}
	}
}

// toldStore is a store whose history has a row of each of kinds.
type toldStore struct {
	competition.Store
	kinds []audit.Kind
}

func (s toldStore) History(context.Context, uuid.UUID) (out []competition.HistoryEvent, err error) {
	for _, kind := range s.kinds {
		out = append(out, competition.HistoryEvent{Kind: kind})
	}
	return out, nil
}

// The history of an organizer who competes has nothing of what was handed in or
// of what judges did about an Entrant, nor of a kind of either there is not yet.
// Who judges they read, as in the list of judges, and all the rest.
func TestTheHistoryOfAnOrganizerWhoCompetes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore).several(t, "Ada", "Bob")
	told := toldStore{Store: f.store, kinds: []audit.Kind{
		audit.JudgeAssigned, audit.JudgeRevoked, audit.Created, audit.Status, audit.EntrantStatus, audit.StageAdvanced, audit.Published, audit.StaffGranted, audit.EmailsExported,
	}}
	open := slices.Clone(told.kinds)
	told.kinds = append(told.kinds, audit.SubmissionSent, audit.SubmissionStatus, audit.SubmissionRemoved, "submission_later",
		audit.JudgeRecused, audit.JudgeRescored, audit.JudgeScoresExcluded, audit.JudgeScoresRestored, "judge_later")
	svc := f.withJudges(told, left{}).svc
	reads := func(what string, p authz.Principal, want []audit.Kind) {
		t.Helper()
		history, err := svc.History(t.Context(), p, f.id)
		if err != nil {
			t.Fatal(err)
		}
		got := []audit.Kind{}
		for _, e := range history {
			got = append(got, e.Kind)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	reads("one who does not compete", ykMember, told.kinds)
	reads("one who competes", authz.Principal{ID: f.people["Ada"].ID, Groups: agcLeader.Groups}, open)
	if _, err := svc.Withdraw(t.Context(), ykMember, f.id, f.entrants["Ada"], "Gelemiyor"); err != nil {
		t.Fatal(err)
	}
	reads("one who competed", authz.Principal{ID: f.people["Ada"].ID, Groups: agcLeader.Groups}, told.kinds)
}

// An organizer who judges sees no table with the judges' scores while there is
// something left in their queue.
func TestAnOrganizerWhoJudgesScoresFirst(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada")
	ctx := t.Context()
	p.gives(uuid.New(), "Ada", time.Now(), 4, 4)
	reads := p.reads(ctx)
	p.queues[agcLeader.ID] = []uuid.UUID{p.first}
	for name, read := range reads {
		if err := read(agcLeader); !errors.Is(err, competition.ErrJudgesHere) {
			t.Errorf("%s: %v", name, err)
		}
		if err := read(ykMember); errors.Is(err, competition.ErrJudgesHere) {
			t.Errorf("%s, for one who does not judge: %v", name, err)
		}
	}
	// The final has a table and a result of its own.
	if _, err := p.svc.LeaderboardAt(ctx, agcLeader, p.id, &p.final, nil); err != nil {
		t.Errorf("the final's table: %v", err)
	}
	if _, err := p.svc.PreviewResult(ctx, agcLeader, p.id); err != nil {
		t.Errorf("the final's result: %v", err)
	}
	if _, err := p.rule(t, competition.Composite{Kind: scoring.WeightedSum, Normalization: scoring.NormalizeMax}, 50, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.PreviewResult(ctx, agcLeader, p.id); !errors.Is(err, competition.ErrJudgesHere) {
		t.Errorf("a result of both: %v", err)
	}
	delete(p.queues, agcLeader.ID)
	if _, err := p.svc.PreviewResult(ctx, agcLeader, p.id); err != nil {
		t.Errorf("with nothing left: %v", err)
	}
	for name, read := range reads {
		if err := read(agcLeader); errors.Is(err, competition.ErrJudgesHere) {
			t.Errorf("%s, with nothing left: %v", name, err)
		}
	}
}
