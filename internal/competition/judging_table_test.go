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

// An organizer who judges sees no table with the judges' scores while there is
// something left in their queue.
func TestAnOrganizerWhoJudgesScoresFirst(t *testing.T) {
	t.Parallel()
	p := newPanel(t, "Ada")
	ctx := t.Context()
	p.gives(uuid.New(), "Ada", time.Now(), 4, 4)
	reads := map[string]func(authz.Principal) error{
		"the table": func(o authz.Principal) error { _, err := p.svc.Leaderboard(ctx, o, p.id); return err },
		"the file":  func(o authz.Principal) error { _, err := p.svc.ExportLeaderboard(ctx, o, p.id, nil, false); return err },
		"whom it takes": func(o authz.Principal) error {
			_, err := p.svc.Advance(ctx, o, p.id, p.first, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(1), EntrantIDs: []uuid.UUID{}, Reason: "Kim önde"})
			return err
		},
	}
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
