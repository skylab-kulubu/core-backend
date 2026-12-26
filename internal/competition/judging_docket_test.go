package competition

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// testDocket is a Competition with a judged Stage of two criteria, design 1–5
// and code 0–10, and what Ada and Bob handed in for it. grace judges it.
type testDocket struct {
	docket
	grace        judgeSeat
	design, code uuid.UUID
	ada, bob     lastVersion
}

func newTestDocket() testDocket {
	d := testDocket{design: uuid.New(), code: uuid.New(), grace: judgeSeat{id: uuid.New(), person: uuid.New()}}
	st := Stage{ID: uuid.New(), Name: "Jüri", Position: 1, Strategy: scoring.StrategyRubric, Config: json.RawMessage(`{"preset":"weighted"}`), items: []Item{
		{ID: d.design, Key: "tasarim", Name: "Tasarım", Config: json.RawMessage(`{"scale":[1,5]}`)},
		{ID: d.code, Key: "kod", Name: "Kod", Config: json.RawMessage(`{"scale":[0,10]}`)},
	}}
	d.docket = docket{stages: []Stage{st}, entrants: map[uuid.UUID]Entrant{}, recused: map[[2]uuid.UUID]bool{}, cards: map[[2]uuid.UUID]judgeCard{}}
	for i, name := range []string{"Ada", "Bob"} {
		owner := uuid.New()
		e := Entrant{ID: uuid.New(), Status: EntrantActive, DisplayName: name, Members: []Member{{OwnerID: &owner}}}
		d.entrants[e.ID] = e
		d.last = append(d.last, lastVersion{id: uuid.New(), stageID: st.ID, entrantID: e.ID, version: i + 1, stands: true})
	}
	d.ada, d.bob = d.last[0], d.last[1]
	return d
}

func (d testDocket) names(t *testing.T) string {
	t.Helper()
	queues, err := d.queues(d.grace)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, q := range queues {
		for _, sub := range q.Submissions {
			out = append(out, sub.EntrantName)
		}
	}
	return strings.Join(out, " ")
}

func (d testDocket) scored(t *testing.T) bool {
	t.Helper()
	queue, err := d.queue(d.grace, d.stages[0])
	if err != nil {
		t.Fatal(err)
	}
	return queue.Submissions[0].Scored
}

func TestAJudgesQueue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*testDocket)
		want   string
	}{
		"everybody":                   {func(*testDocket) {}, "Ada Bob"},
		"one who recused themselves":  {func(d *testDocket) { d.recused[[2]uuid.UUID{d.grace.id, d.ada.entrantID}] = true }, "Bob"},
		"another judge's recusal":     {func(d *testDocket) { d.recused[[2]uuid.UUID{uuid.New(), d.ada.entrantID}] = true }, "Ada Bob"},
		"one of the Entrant's people": {func(d *testDocket) { d.grace.person = *d.entrants[d.bob.entrantID].Members[0].OwnerID }, "Ada"},
		"a rejected submission":       {func(d *testDocket) { d.last[0].stands = false }, "Bob"},
		"an Entrant who withdrew": {func(d *testDocket) {
			e := d.entrants[d.ada.entrantID]
			e.Status = EntrantWithdrawn
			d.entrants[e.ID] = e
		}, "Bob"},
		"a judge of this Stage":       {func(d *testDocket) { d.grace.stageIDs = []uuid.UUID{d.stages[0].ID} }, "Ada Bob"},
		"a judge of another Stage":    {func(d *testDocket) { d.grace.stageIDs = []uuid.UUID{uuid.New()} }, ""},
		"a Stage judges do not score": {func(d *testDocket) { d.stages[0].Strategy = scoring.SourceManual }, ""},
		"a Stage nobody advanced to":  {func(d *testDocket) { d.stages[0].Position = 2 }, ""},
		"a Stage one advanced to": {func(d *testDocket) {
			d.stages[0].Position = 2
			d.stages[0].advanced = map[uuid.UUID]bool{d.bob.entrantID: true}
		}, "Bob"},
		"a Stage without criteria": {func(d *testDocket) { d.stages[0].items = nil }, ""},
		"a Stage of picks without any": {func(d *testDocket) {
			d.stages[0].items, d.stages[0].Config = nil, json.RawMessage(`{"preset":"mlh-stack"}`)
		}, "Ada Bob"},
	} {
		d := newTestDocket()
		tc.change(&d)
		if got := d.names(t); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Scored is about what the Stage asks for now, not about what it asked for
// when the judge scored it.
func TestAScoredSubmissionIsWhole(t *testing.T) {
	t.Parallel()
	d := newTestDocket()
	key := [2]uuid.UUID{d.grace.id, d.ada.id}
	give := func(points map[uuid.UUID]scoring.Points, pick int) {
		d.cards[key] = judgeCard{points: points, pick: pick}
	}
	if d.scored(t) {
		t.Error("nothing given")
	}
	give(map[uuid.UUID]scoring.Points{d.design: 5000, d.code: 0}, 0)
	if !d.scored(t) {
		t.Error("both criteria given")
	}
	give(map[uuid.UUID]scoring.Points{d.design: 5000}, 0)
	if d.scored(t) {
		t.Error("a criterion added since")
	}
	give(map[uuid.UUID]scoring.Points{d.design: 6000, d.code: 0}, 0)
	if d.scored(t) {
		t.Error("a scale that shrank")
	}
	d.stages[0].Config, d.stages[0].items = json.RawMessage(`{"preset":"mlh-stack","picks":2}`), nil
	if d.scored(t) {
		t.Error("points where the judges pick now")
	}
	for pick, want := range map[int]bool{0: true, 2: true, 3: false} {
		if give(nil, pick); d.scored(t) != want {
			t.Errorf("pick %d of 2: %t", pick, !want)
		}
	}
	// The card is the version's: another one is to be scored again.
	d.last[0].id = uuid.New()
	if d.scored(t) {
		t.Error("a new version")
	}
}

func TestWhatAJudgeGives(t *testing.T) {
	t.Parallel()
	d := newTestDocket()
	sheet, err := d.stages[0].sheet()
	if err != nil {
		t.Fatal(err)
	}
	picks := JudgingStage{Picks: 3, Criteria: []JudgingCriterion{}}
	points := func(design, code scoring.Points) []JudgePointsInput {
		return []JudgePointsInput{{ItemID: d.code, Points: &code}, {ItemID: d.design, Points: &design}}
	}
	for name, tc := range map[string]struct {
		sheet JudgingStage
		in    JudgeCardInput
		want  error
	}{
		"both":                 {sheet, JudgeCardInput{Scores: points(1000, 10_000), Comment: strings.Repeat("ş", MaxJudgeCommentRunes)}, nil},
		"half a point":         {sheet, JudgeCardInput{Scores: points(4500, 0)}, nil},
		"above the scale":      {sheet, JudgeCardInput{Scores: points(5001, 0)}, ErrJudgeScores},
		"below it":             {sheet, JudgeCardInput{Scores: points(999, 0)}, ErrJudgeScores},
		"one missing":          {sheet, JudgeCardInput{Scores: points(1000, 0)[:1]}, ErrJudgeScores},
		"one twice":            {sheet, JudgeCardInput{Scores: []JudgePointsInput{points(1000, 0)[0], points(1000, 0)[0]}}, ErrJudgeScores},
		"another's":            {sheet, JudgeCardInput{Scores: []JudgePointsInput{points(1000, 0)[0], {ItemID: uuid.New(), Points: new(scoring.Points(1000))}}}, ErrJudgeScores},
		"nothing":              {sheet, JudgeCardInput{}, ErrJudgeScores},
		"one without points":   {sheet, JudgeCardInput{Scores: []JudgePointsInput{points(1000, 0)[1], {ItemID: d.code}}}, ErrJudgeScores},
		"a pick with criteria": {sheet, JudgeCardInput{Scores: points(1000, 0), Pick: new(1)}, ErrJudgePick},
		"a long comment":       {sheet, JudgeCardInput{Scores: points(1000, 0), Comment: strings.Repeat("ş", MaxJudgeCommentRunes+1)}, ErrJudgeCommentTooLong},
		"the first":            {picks, JudgeCardInput{Pick: new(1)}, nil},
		"the third":            {picks, JudgeCardInput{Pick: new(3)}, nil},
		"not picked":           {picks, JudgeCardInput{}, nil},
		"the fourth":           {picks, JudgeCardInput{Pick: new(4)}, ErrJudgePick},
		"the zeroth":           {picks, JudgeCardInput{Pick: new(0)}, ErrJudgePick},
		"points for a pick":    {picks, JudgeCardInput{Scores: points(1000, 0)}, ErrJudgeScores},
	} {
		card, err := tc.sheet.card(tc.in)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		if err == nil && !tc.sheet.complete(card) {
			t.Errorf("%s is not whole", name)
		}
	}
	card, err := sheet.card(JudgeCardInput{Scores: points(4500, 7000), Comment: " Temiz "})
	if err != nil {
		t.Fatal(err)
	}
	if got := sheet.shown(card); got.Comment != "Temiz" || !slices.Equal(got.Scores, []JudgePoints{{d.design, 4500}, {d.code, 7000}}) {
		t.Errorf("shown: %+v", got)
	}
}

// Another way of scoring needs its reason once a judge gave something that
// counts, as with a score that was typed in.
func TestARescoreOfWhatJudgesGaveNeedsAReason(t *testing.T) {
	t.Parallel()
	st, now := Stage{ID: uuid.New(), Strategy: scoring.StrategyRubric}, time.Now()
	for name, c := range map[string]struct {
		given JudgedScore
		want  bool
	}{
		"a score":             {JudgedScore{StageID: st.ID}, true},
		"one that is changed": {JudgedScore{StageID: st.ID, RevokedAt: &now}, false},
		"another Stage's":     {JudgedScore{StageID: uuid.New()}, false},
	} {
		if got := rescoreNeedsReason(StatusOpen, st, stageLedger{judged: []JudgedScore{c.given}}); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

// From when an Entrant may be handed in for until the first result, and never
// past the staff's 30 days.
func TestWhenACompetitionIsJudged(t *testing.T) {
	t.Parallel()
	old := time.Now().AddDate(0, 0, -40)
	for name, tc := range map[string]struct {
		seat judgeSeat
		want error
	}{
		"open":               {judgeSeat{competition: StaffCompetitionInfo{Status: StatusOpen}}, nil},
		"running":            {judgeSeat{competition: StaffCompetitionInfo{Status: StatusRunning}}, nil},
		"closed":             {judgeSeat{competition: StaffCompetitionInfo{Status: StatusClosed}}, nil},
		"a draft":            {judgeSeat{competition: StaffCompetitionInfo{Status: StatusDraft}}, ErrStatus},
		"cancelled":          {judgeSeat{competition: StaffCompetitionInfo{Status: StatusCancelled}}, ErrStatus},
		"published":          {judgeSeat{competition: StaffCompetitionInfo{Status: StatusClosed}, published: true}, ErrResultPublished},
		"40 days after":      {judgeSeat{competition: StaffCompetitionInfo{Status: StatusClosed}, event: MyCompetitionEvent{StartDate: &old}}, ErrJudgingEnded},
		"published long ago": {judgeSeat{competition: StaffCompetitionInfo{Status: StatusClosed}, event: MyCompetitionEvent{StartDate: &old}, published: true}, ErrResultPublished},
	} {
		if err := tc.seat.refusal(); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestHowFarTheJudgesAre(t *testing.T) {
	t.Parallel()
	d := newTestDocket()
	account := func(id uuid.UUID) *uuid.UUID { return &id }
	grace := Judge{ID: d.grace.id, UserID: &d.grace.person}
	bobs := Judge{ID: uuid.New(), UserID: d.entrants[d.bob.entrantID].Members[0].OwnerID}
	elsewhere := Judge{ID: uuid.New(), UserID: account(uuid.New()), StageIDs: []uuid.UUID{uuid.New()}}
	gone := Judge{ID: uuid.New(), RevokedAt: new(time.Now())}
	useless := Judge{ID: uuid.New(), RevokedAt: new(time.Now())}
	full := map[uuid.UUID]scoring.Points{d.design: 4000, d.code: 0}
	d.cards[[2]uuid.UUID{grace.ID, d.ada.id}] = judgeCard{points: full, comment: "Güzel"}
	d.cards[[2]uuid.UUID{gone.ID, d.bob.id}] = judgeCard{points: map[uuid.UUID]scoring.Points{d.design: 4000}}
	d.recused[[2]uuid.UUID{bobs.ID, d.ada.entrantID}] = true
	judges := []Judge{grace, bobs, elsewhere, gone, useless}
	name := map[uuid.UUID]string{grace.ID: "grace", bobs.ID: "bobs", elsewhere.ID: "elsewhere", gone.ID: "gone", useless.ID: "useless"}
	for _, published := range []bool{false, true} {
		progress, err := d.progress(judges, d.stages[0], published)
		if err != nil {
			t.Fatal(err)
		}
		var rows []string
		for _, sub := range progress.Submissions {
			row := sub.EntrantName + ":"
			for _, j := range sub.Judges {
				row += " " + name[j.JudgeID] + " " + j.State
				if j.Given != nil {
					row += "+"
				}
			}
			rows = append(rows, row)
		}
		want := []string{"Ada: grace scored bobs recused", "Bob: grace pending bobs own_entrant gone incomplete"}
		if published {
			want = []string{"Ada: grace scored+ bobs recused", "Bob: grace pending bobs own_entrant gone incomplete+"}
		}
		if !slices.Equal(rows, want) {
			t.Errorf("published %t: %q, want %q", published, rows, want)
		}
		if len(progress.Judges) != 3 || progress.Judges[2].ID != gone.ID || len(progress.Stage.Criteria) != 2 {
			t.Errorf("judges %+v of %+v", progress.Judges, progress.Stage)
		}
	}
}

// Of what the judges gave the public result has the score alone.
func TestPublicRowOfAJudgedResult(t *testing.T) {
	t.Parallel()
	row := publicRow(ResultRow{Rank: 1, DisplayName: "Ada", NameState: NameShown, Score: 4500, ScoreBreakdown: ScoreBreakdown{RawScore: 4500, PartiallyJudged: true,
		Items: []scoring.ItemResult{{ItemID: uuid.New(), Key: "tasarim", Points: 4500, Judges: new(2)}}}})
	if row.Score != 4500 || row.Solved != nil || row.Items != nil {
		t.Errorf("row %+v", row)
	}
}
