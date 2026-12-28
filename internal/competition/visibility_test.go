package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// pause is a moment later than everything written before it and earlier than
// everything after, in either store's clock.
func pause() time.Time {
	time.Sleep(5 * time.Millisecond)
	at := time.Now()
	time.Sleep(5 * time.Millisecond)
	return at
}

// open is the public table as its JSON, read past every kept answer; "" when
// there is none to show.
func (f fixture) open(t *testing.T, slug string) string {
	t.Helper()
	board, err := f.public().Leaderboard(t.Context(), slug)
	if errors.Is(err, competition.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(board)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// seen is the public table as "state: rank name score, ...".
func (f fixture) seen(t *testing.T, slug string) string {
	t.Helper()
	return shownTable(t, f.open(t, slug))
}

func shownTable(t *testing.T, raw string) string {
	t.Helper()
	if raw == "" {
		return "none"
	}
	var board competition.PublicLeaderboard
	if err := json.Unmarshal([]byte(raw), &board); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, r := range board.Rows {
		rows = append(rows, fmt.Sprintf("%d %s %s", r.Rank, r.DisplayName, r.Score))
	}
	return board.State + ": " + strings.Join(rows, ", ")
}

// withLate is pr with the Entrants added after its own.
func (pr problems) withLate(ids ...uuid.UUID) problems {
	pr.entrants = append(slices.Clone(pr.entrants), ids...)
	return pr
}

func (f fixture) show(t *testing.T, c competition.Competition, in competition.StageInput) competition.Competition {
	t.Helper()
	if in.Reason == "" {
		in.Reason = "Tablo ayarı"
	}
	got, err := f.svc.UpdateStage(t.Context(), agcLeader, c.ID, c.Stages[0].ID, in)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// correct replaces the first row's manual score.
func (f fixture) correct(t *testing.T, id uuid.UUID, points float64) {
	t.Helper()
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, id)
	if err != nil {
		t.Fatal(err)
	}
	row := board.Rows[0]
	if _, err := f.svc.SetScore(t.Context(), agcLeader, id, competition.ScoreInput{EntrantID: row.EntrantID, ReplacesID: row.EntryID, Points: pts(points), Reason: "Düzeltme"}); err != nil {
		t.Fatal(err)
	}
}

func wantSeen(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func TestServiceFrozenTableHidesWhatFollows(t *testing.T) {
	t.Parallel()
	runFrozenTable(t, newFixture(t, memoryStore))
}

func TestPostgresFrozenTableHidesWhatFollows(t *testing.T) {
	f, _ := postgresFixture(t)
	runFrozenTable(t, f)
}

// From the freeze on nothing the organizers do reaches the public table: it is
// the same bytes after every kind of change, while theirs shows each.
func runFrozenTable(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 3)
	c := f.get(t, pr.id)
	f.run(t, c)
	late, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Hiç", "Puansız").ID})
	if err != nil {
		t.Fatal(err)
	}
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	first := pr.verdict(t, 0, pr.a, scoring.Accepted, 5)
	pr.verdict(t, 1, pr.b, scoring.Rejected, 6)
	pr.verdict(t, 1, pr.b, scoring.Accepted, 7)
	pr.verdict(t, 2, pr.a, scoring.Accepted, 8)
	bonus, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: pr.entrants[0], Kind: competition.AdjustmentBonus, Points: new(pts(50)), Reason: "Bonus"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, pr.entrants[2], "Ayrıldı"); err != nil {
		t.Fatal(err)
	}
	const before = "1 Yarışmacı B 200, 2 Yarışmacı A 150"
	wantSeen(t, "live", f.seen(t, c.Slug), "live: "+before)
	live := pause()
	pr.verdict(t, 0, pr.b, scoring.Rejected, 9)
	at := pause()
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	frozen := f.open(t, c.Slug)
	wantSeen(t, "frozen", shownTable(t, frozen), "frozen: "+before)
	inside := pr.withLate(late[0].ID).table(t)

	var penalty competition.Adjustment
	var accepted competition.Entry
	var fourth uuid.UUID
	for _, step := range []struct {
		what string
		do   func() error
	}{
		{"an accepted one", func() error { accepted = pr.verdict(t, 0, pr.b, scoring.Accepted, 10); return nil }},
		{"a rejected one", func() error { pr.verdict(t, 1, pr.a, scoring.Rejected, 11); return nil }},
		{"one that occurred before the freeze", func() error { pr.verdict(t, 1, pr.a, scoring.Accepted, 1); return nil }},
		{"a revoked verdict", func() error {
			_, err := f.svc.Revoke(ctx, agcLeader, c.ID, first.ID, "Yanlış")
			return err
		}},
		{"a revoked bonus", func() error {
			_, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, bonus.ID, "Yanlış")
			return err
		}},
		{"a penalty", func() (err error) {
			penalty, err = f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: pr.entrants[1], Kind: competition.AdjustmentPenalty, Points: new(pts(120)), Reason: "Geç"})
			return err
		}},
		{"a disqualification", func() error {
			_, err := f.svc.Disqualify(ctx, agcLeader, c.ID, pr.entrants[1], "Kopya")
			return err
		}},
		{"a reinstatement", func() error {
			_, err := f.svc.Reinstate(ctx, agcLeader, c.ID, pr.entrants[2], "Döndü")
			return err
		}},
		{"a second change of the same status", func() error {
			_, err := f.svc.Reinstate(ctx, agcLeader, c.ID, pr.entrants[1], "İtiraz")
			return err
		}},
		{"a revoked penalty", func() error {
			_, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, penalty.ID, "İtiraz")
			return err
		}},
		{"a new Entrant with points", func() error {
			added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Geç", "Gelen").ID})
			if err != nil {
				return err
			}
			fourth = added[0].ID
			_, err = f.svc.AddVerdict(ctx, agcLeader, c.ID, pr.stage, competition.VerdictInput{EntrantID: fourth, ItemID: pr.b.ID, Verdict: scoring.Accepted, OccurredAt: minute(2)})
			return err
		}},
		{"a first score", func() error {
			_, err := f.svc.AddVerdict(ctx, agcLeader, c.ID, pr.stage, competition.VerdictInput{EntrantID: late[0].ID, ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(2)})
			return err
		}},
		{"a question's points", func() error {
			_, err := pr.edit(t, pr.a.ID, competition.ItemInput{Config: json.RawMessage(`{"points": 700}`), Reason: "Düzeltme"})
			return err
		}},
		{"a question renamed", func() error {
			_, err := pr.edit(t, pr.b.ID, competition.ItemInput{Key: new("Z"), Reason: "Düzeltme"})
			return err
		}},
		{"a new question", func() error {
			_, err := f.svc.CreateItem(ctx, agcLeader, c.ID, pr.stage, competition.ItemInput{Key: new("C"), Config: json.RawMessage(`{"points": 10}`), Reason: "Ek"})
			return err
		}},
		{"another way to score", func() error {
			_, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset": "fixed", "tieChain": ["shared"]}`), StartsAt: sent(minute(-10)), Reason: "Kural"})
			return err
		}},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if got := f.open(t, c.Slug); got != frozen {
			t.Fatalf("%s reached the frozen table:\n%s\nwas\n%s", step.what, got, frozen)
		}
	}
	if got := pr.withLate(late[0].ID, fourth).table(t)[:3]; slices.Equal(got, inside[:3]) {
		t.Errorf("the organizers' table did not change: %v", got)
	}

	// The organizers' table of a moment is the public one's, with who had no
	// score then, and says it holds more.
	asOf, err := f.svc.LeaderboardAt(ctx, agcLeader, c.ID, nil, &at)
	if err != nil {
		t.Fatal(err)
	}
	if len(asOf.Rows) != 3 || asOf.Rows[0].EntrantID != pr.entrants[1] || *asOf.Rows[0].Score != pts(200) || *asOf.Rows[1].Score != pts(150) ||
		asOf.Rows[0].EntryID != nil || !asOf.AheadOfPublic || asOf.AsOf == nil {
		t.Errorf("as of the freeze %+v", asOf)
	}
	now, err := f.svc.Leaderboard(ctx, agcLeader, c.ID)
	if err != nil || !now.AheadOfPublic || now.AsOf != nil || now.Public.State != competition.TableFrozen ||
		now.Public.Audience != competition.AudienceEveryone || !now.Public.AsOf.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("now %+v %v", now.Public, err)
	}

	// Freezing it earlier leaves out what was seen since; the bytes differ by
	// the moment alone here, the rejected one shows in no row.
	f.show(t, c, competition.StageInput{FreezeAt: sent(&live)})
	wantSeen(t, "frozen earlier", f.seen(t, c.Slug), "frozen: "+before)
	f.show(t, c, competition.StageInput{FreezeAt: sent(minute(3))})
	wantSeen(t, "frozen before everything", f.seen(t, c.Slug), "frozen: ")
	f.show(t, c, competition.StageInput{FreezeAt: sent(&at)})
	if got := f.open(t, c.Slug); got != frozen {
		t.Errorf("frozen as before: %s", got)
	}

	// Closing changes the state and nothing else; a revoked row after it is
	// not seen either.
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "ended", f.seen(t, c.Slug), "ended: "+before)
	if _, err := f.svc.Revoke(ctx, agcLeader, c.ID, accepted.ID, "Yanlış"); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "corrected after the end", f.seen(t, c.Slug), "ended: "+before)

	published := f.publish(t, c.ID, "")
	raw := f.open(t, c.Slug)
	if got := shownTable(t, raw); !strings.HasPrefix(got, "published: ") || len(published.Rows) < 4 || strings.Contains(raw, "freezeAt") {
		t.Errorf("published %s", raw)
	}
	result, err := f.public().Result(ctx, c.Slug)
	if err != nil {
		t.Fatal(err)
	}
	board, err := f.public().Leaderboard(ctx, c.Slug)
	if err != nil || board.Version != 1 || board.PublishedAt == nil || !reflect.DeepEqual(board.Rows, result.Rows) {
		t.Errorf("published table %+v, result %+v, %v", board, result, err)
	}
	// What follows the publication waits for the next one.
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: fourth, Kind: competition.AdjustmentBonus, Points: new(pts(1)), Reason: "Ek"}); err != nil {
		t.Fatal(err)
	}
	if got := f.open(t, c.Slug); got != raw {
		t.Errorf("a correction reached the published table: %s", got)
	}
}

// frozenRules are the ways to score that came with fields of their own, each
// with the settings of two questions and the row a frozen table shows of an
// Entrant who solved B and tried A before the freeze.
var frozenRules = []struct{ preset, a, b, row string }{
	{"icpc", `{}`, `{}`, `{"rank":1,"displayName":"Yarışmacı A","score":1,"awards":[],"solved":1,"penaltyTime":20,"items":[{"key":"A","solved":false},{"key":"B","solved":true}]}`},
	{"atcoder", `{"points":100}`, `{"points":200}`, `{"rank":1,"displayName":"Yarışmacı A","score":200,"awards":[],"solved":1,"penaltySeconds":1200,"items":[{"key":"A","solved":false},{"key":"B","solved":true}]}`},
	{"decay", `{"points":100}`, `{"points":250}`, `{"rank":1,"displayName":"Yarışmacı A","score":230,"awards":[],"solved":1,"items":[{"key":"A","solved":false},{"key":"B","solved":true}]}`},
	{"ioi", `{"subtasks":[30,70]}`, `{"subtasks":[60,40]}`, `{"rank":1,"displayName":"Yarışmacı A","score":130,"awards":[],"solved":1,"items":[{"key":"A","solved":false},{"key":"B","solved":true}]}`},
}

func TestServiceFrozenTableByEveryRule(t *testing.T) {
	t.Parallel()
	for _, rule := range frozenRules {
		t.Run(rule.preset, func(t *testing.T) {
			t.Parallel()
			runFrozenTableByRule(t, newFixture(t, memoryStore), rule.preset, rule.a, rule.b, rule.row)
		})
	}
}

func TestPostgresFrozenTableByEveryRule(t *testing.T) {
	for _, rule := range frozenRules {
		t.Run(rule.preset, func(t *testing.T) {
			f, pool := postgresFixture(t)
			changes := runFrozenTableByRule(t, f, rule.preset, rule.a, rule.b, rule.row)
			var kept, versions int
			if err := pool.QueryRow(t.Context(), `SELECT count(*), count(DISTINCT config_version) FROM competition_stage_past_settings`).Scan(&kept, &versions); err != nil {
				t.Fatal(err)
			}
			if kept != changes || versions != changes {
				t.Errorf("%d earlier settings of %d versions kept after %d changes", kept, versions, changes)
			}
		})
	}
}

// Whatever the rule, the frozen table is the same bytes after every change of
// a submission, of a question and of the rule itself. It says how many times
// the scoring changed since the freeze.
func runFrozenTableByRule(t *testing.T, f fixture, preset, a, b, row string) int {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 2)
	configure := func(preset, a, b string) {
		t.Helper()
		if _, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"` + preset + `"}`), ClearItemConfigs: true, Reason: "Kural"}); err != nil {
			t.Fatal(err)
		}
		for item, config := range map[uuid.UUID]string{pr.a.ID: a, pr.b.ID: b} {
			if _, err := pr.edit(t, item, competition.ItemInput{Config: json.RawMessage(config), Reason: "Kural"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	configure(preset, a, b)
	c := f.get(t, pr.id)
	f.run(t, c)
	tried := competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Rejected, OccurredAt: minute(10)}
	if preset == "ioi" {
		tried.Subtasks = []scoring.Points{pts(30), 0}
	}
	if _, err := f.svc.AddVerdict(ctx, agcLeader, c.ID, pr.stage, tried); err != nil {
		t.Fatal(err)
	}
	solved := pr.verdict(t, 0, pr.b, scoring.Accepted, 20)
	at := pause()
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	frozen := f.open(t, c.Slug)
	if !strings.Contains(frozen, `"rows":[`+row+`]`) {
		t.Fatalf("frozen %s, want the row %s", frozen, row)
	}

	other := "icpc"
	if preset == other {
		other = "ioi"
	}
	version := c.Stages[0].ConfigVersion
	for _, step := range []struct {
		what string
		do   func() error
	}{
		{"an accepted one", func() error { pr.verdict(t, 0, pr.a, scoring.Accepted, 30); return nil }},
		{"one of another Entrant, from before the freeze", func() error { pr.verdict(t, 1, pr.a, scoring.Accepted, 1); return nil }},
		{"a revoked one", func() error {
			_, err := f.svc.Revoke(ctx, agcLeader, c.ID, solved.ID, "Yanlış")
			return err
		}},
		{"the dates", func() error {
			_, err := pr.set(t, competition.StageInput{StartsAt: sent(minute(-10)), Reason: "Başlangıç"})
			return err
		}},
		{"another rule, with the questions' settings taken off", func() error {
			_, err := pr.set(t, competition.StageInput{Config: json.RawMessage(`{"preset":"` + other + `"}`), ClearItemConfigs: true, Reason: "Kural"})
			return err
		}},
		{"a new question", func() error {
			_, err := f.svc.CreateItem(ctx, agcLeader, c.ID, pr.stage, competition.ItemInput{Key: new("C"), Position: new(1), Reason: "Ek"})
			return err
		}},
		{"scores by hand", func() error {
			_, err := pr.set(t, competition.StageInput{Strategy: new("manual"), Config: json.RawMessage(`{}`), Reason: "Elle"})
			return err
		}},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if got := f.open(t, c.Slug); got != frozen {
			t.Fatalf("%s reached the frozen table:\n%s\nwas\n%s", step.what, got, frozen)
		}
	}
	return f.get(t, pr.id).Stages[0].ConfigVersion - version
}

func TestServiceTableClosedWithTheQuestions(t *testing.T) {
	t.Parallel()
	runTableClosedWithQuestions(t, newFixture(t, memoryStore))
}

func TestPostgresTableClosedWithTheQuestions(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableClosedWithQuestions(t, f)
}

// A write that rescores and hides the table at once, each question a row of
// the history, drops the kept table; two people who change who sees it at once
// do not write over each other.
func runTableClosedWithQuestions(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	pr := f.problems(t, 1)
	pr.verdict(t, 0, pr.b, scoring.Accepted, 20)
	c := f.get(t, pr.id)
	f.run(t, c)
	read := f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)}).Stages[0]
	if _, err := public.Leaderboard(ctx, c.Slug); err != nil {
		t.Fatal(err)
	}
	closed, err := pr.set(t, competition.StageInput{
		Config: json.RawMessage(`{"preset":"icpc"}`), ClearItemConfigs: true, Visibility: new(competition.VisibilityHidden),
		ConfigVersion: &read.ConfigVersion, BasedOn: &read.UpdatedAt, Reason: "Kural",
	})
	if err != nil {
		t.Fatal(err)
	}
	if board, err := public.Leaderboard(ctx, c.Slug); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("still shown: %+v %v", board, err)
	}

	// Both read it hidden; who sees it is no new config version.
	read = closed.Stages[0]
	first := competition.StageInput{Visibility: new(competition.VisibilityParticipants), ConfigVersion: &read.ConfigVersion, BasedOn: &read.UpdatedAt, Reason: "Salon"}
	opened, err := pr.set(t, first)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.Visibility = new(competition.VisibilityLive)
	if _, err := pr.set(t, second); !errors.Is(err, competition.ErrStageChanged) {
		t.Errorf("on what the other one changed: %v", err)
	}
	if got := f.get(t, pr.id).Stages[0]; got.Visibility != competition.VisibilityParticipants || got.ConfigVersion != read.ConfigVersion {
		t.Errorf("after the refused change %+v", got)
	}
	second.BasedOn = &opened.Stages[0].UpdatedAt
	if got, err := pr.set(t, second); err != nil || got.Stages[0].Visibility != competition.VisibilityLive {
		t.Errorf("once read again: %+v %v", got.Stages, err)
	}
}

func TestServiceTableAudience(t *testing.T) {
	t.Parallel()
	runTableAudience(t, newFixture(t, memoryStore))
}

func TestPostgresTableAudience(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAudience(t, f)
}

// Who sees the table in every state of the Competition.
func runTableAudience(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	in, out := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds")
	participant, stranger := authz.Principal{ID: in.OwnerID.String()}, authz.Principal{ID: out.OwnerID.String()}
	c := f.create(t)
	if st := c.Stages[0]; st.Visibility != competition.VisibilityHidden || st.FreezeAt != nil {
		t.Fatalf("a new Stage %+v", st)
	}
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{in.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(50)}); err != nil {
		t.Fatal(err)
	}
	mine := func(p authz.Principal) string {
		t.Helper()
		board, err := f.public().MyLeaderboard(ctx, p, c.ID)
		if errors.Is(err, competition.ErrNotFound) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		return board.State
	}
	want := func(what, everyone, participants string) {
		t.Helper()
		state, _, _ := strings.Cut(f.seen(t, c.Slug), ":")
		if state != everyone || mine(participant) != participants || mine(stranger) != "none" {
			t.Errorf("%s: everyone %s, participants %s, stranger %s; want %s, %s, none", what, state, mine(participant), mine(stranger), everyone, participants)
		}
		view := f.leaderboardView(t, c.ID)
		if (view.Audience == competition.AudienceNobody) != (participants == "none") || (view.Audience == competition.AudienceEveryone) != (everyone != "none") {
			t.Errorf("%s: the organizers read %+v", what, view)
		}
	}
	set := func(visibility string) {
		t.Helper()
		f.show(t, c, competition.StageInput{Visibility: &visibility})
	}
	private := func(yes bool) {
		t.Helper()
		if _, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{PublicResults: new(!yes)}); err != nil {
			t.Fatal(err)
		}
	}
	set(competition.VisibilityLive)
	want("a draft", "none", "none")
	if _, err := f.svc.Open(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	want("open", "none", "none")
	if _, err := f.svc.Start(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	want("live", "live", "live")
	private(true)
	want("live and not public", "none", "none")
	set(competition.VisibilityParticipants)
	want("participants, not public", "none", "live")
	private(false)
	want("participants", "none", "live")
	if _, err := f.public().MyLeaderboard(ctx, authz.Principal{ID: uuid.NewString(), ServiceAccount: true}, c.ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a service: %v", err)
	}
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, added[0].ID, "Ayrıldı"); err != nil {
		t.Fatal(err)
	}
	if got := mine(participant); got != "none" {
		t.Errorf("withdrawn: %s", got)
	}
	if _, err := f.svc.Reinstate(ctx, agcLeader, c.ID, added[0].ID, "Döndü"); err != nil {
		t.Fatal(err)
	}
	set(competition.VisibilityHidden)
	want("hidden", "none", "none")
	set(competition.VisibilityParticipants)
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	want("participants, ended", "none", "ended")
	set(competition.VisibilityLive)
	want("ended", "ended", "ended")
	// Closed: what follows is not seen until the Competition runs again.
	f.correct(t, c.ID, 70)
	wantSeen(t, "a correction after the end", f.seen(t, c.Slug), "ended: 1 Ada Lovelace 50")
	if _, err := f.svc.Reopen(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "running again", f.seen(t, c.Slug), "live: 1 Ada Lovelace 70")
	set(competition.VisibilityParticipants)
	f.publish(t, c.ID, "")
	want("published", "published", "published")
	private(true)
	want("published and not public", "none", "published")
	set(competition.VisibilityHidden)
	want("published, not public and hidden", "none", "none")
	private(false)
	want("published, hidden before", "published", "published")
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.seen(t, c.Slug) + mine(participant); got != "nonenone" {
		t.Errorf("archived: %s", got)
	}
}

func (f fixture) leaderboardView(t *testing.T, id uuid.UUID) competition.TableView {
	t.Helper()
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, id)
	if err != nil {
		t.Fatal(err)
	}
	return board.Public
}

func TestServiceTableNames(t *testing.T) {
	t.Parallel()
	runTableNames(t, newFixture(t, memoryStore))
}

func TestPostgresTableNames(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableNames(t, f)
}

// A frozen table freezes scores, not names: an objection is heard on it.
func runTableNames(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c := f.createMode(t, competition.CreateInput{EntrantMode: competition.ModeBoth, TeamMin: 2, TeamMax: 3})
	ada, grace, linus := f.guest(t, "Ada", "Lovelace"), f.registered(t, "Grace", "Hopper"), f.guest(t, "Linus", "Torvalds")
	team := f.team(t, c.ID, "İkili", ada.ID, grace.ID)
	alone, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{linus.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []uuid.UUID{team.ID, alone[0].ID} {
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: id, Points: pts(float64(50 - i))}); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, c)
	at := pause()
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	raw := f.open(t, c.Slug)
	for _, name := range []string{"İkili", "Ada Lovelace", "Grace Hopper", "Linus Torvalds"} {
		if !strings.Contains(raw, name) {
			t.Errorf("no %s: %s", name, raw)
		}
	}
	for _, id := range []uuid.UUID{c.ID, c.Stages[0].ID, team.ID, alone[0].ID, ada.ID, grace.ID, *grace.OwnerID} {
		if strings.Contains(raw, id.String()) {
			t.Errorf("an id: %s", raw)
		}
	}
	if err := f.svc.HideMemberName(ctx, agcLeader, c.ID, team.ID, ada.ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, alone[0].ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	raw = f.open(t, c.Slug)
	if strings.Contains(raw, "Ada") || strings.Contains(raw, "Linus") || !strings.Contains(raw, "Grace Hopper") || strings.Count(raw, competition.HiddenDisplayName) != 2 {
		t.Errorf("hidden names: %s", raw)
	}
	if _, err := f.users.RequestDeletion(ctx, *grace.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	if raw = f.open(t, c.Slug); strings.Contains(raw, "Grace") || !strings.Contains(raw, user.DeletedDisplayName) || !strings.HasPrefix(shownTable(t, raw), "frozen: 1 İkili 50, 2 ") {
		t.Errorf("a member whose account is being deleted: %s", raw)
	}
}

// seriesRound is a running round of a Series, its table live: the team Kediler
// of Ada and Grace solved the question A, 50 points, and Linus alone B, 40.
// alone are the Entrants of Ada and of Linus in a round before it, by which the
// Series hides them.
type seriesRound struct {
	fixture
	public      *competition.Public
	series      uuid.UUID
	competition competition.Competition
	alone       []competition.Entrant
	team, linus competition.Entrant
	ada, grace  ticket.Ticket
}

func (f fixture) seriesRound(t *testing.T) seriesRound {
	t.Helper()
	ctx := t.Context()
	public := f.public()
	f.store = public.Watch(f.store)
	f = f.withTeams()
	out := seriesRound{fixture: f, public: public, series: f.series(t).ID}
	ada, grace, linus := f.person(t, "Ada", "Lovelace"), f.person(t, "Grace", "Hopper"), f.person(t, "Linus", "Torvalds")
	_, out.alone = f.week(t, out.series, event.Event{StartDate: istanbulTime(t, "2026-10-01T18:00:00")}, weekScore{ada, 5}, weekScore{linus, 4})
	ev := f.publishedEvent(t, "AGC", istanbulTime(t, "2026-10-08T18:00:00"))
	c, err := f.svc.CreateInSeries(ctx, ykMember, out.series, ev.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, ykMember, c.ID, competition.UpdateInput{EntrantMode: new(competition.ModeBoth)}); err != nil {
		t.Fatal(err)
	}
	enters := func(p player) ticket.Ticket {
		t.Helper()
		tk, err := f.tickets.Create(ctx, ticket.Ticket{EventID: ev.ID, TicketType: ticket.Registered, OwnerID: p.owner})
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	out.competition, out.ada, out.grace = c, enters(ada), enters(grace)
	out.team = f.team(t, c.ID, "Kediler", out.ada.ID, out.grace.ID)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{enters(linus).ID})
	if err != nil {
		t.Fatal(err)
	}
	out.linus = added[0]
	pr := problems{fixture: f, id: c.ID, stage: c.Stages[0].ID, entrants: []uuid.UUID{out.team.ID, out.linus.ID}}
	if _, err := pr.set(t, competition.StageInput{Strategy: new("problems"), Config: json.RawMessage(`{"preset": "fixed"}`), StartsAt: sent(minute(0))}); err != nil {
		t.Fatal(err)
	}
	for i, item := range []competition.Item{
		pr.item(t, competition.ItemInput{Key: new("A"), Config: json.RawMessage(`{"points": 50}`)}),
		pr.item(t, competition.ItemInput{Key: new("B"), Config: json.RawMessage(`{"points": 40}`)}),
	} {
		pr.verdict(t, i, item, scoring.Accepted, 5)
	}
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	return out
}

func TestServiceTableHiddenNames(t *testing.T) {
	t.Parallel()
	for name, inSeries := range map[string]bool{"in the Competition": false, "in the Series": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runTableHiddenNames(t, newFixture(t, memoryStore), inSeries)
		})
	}
}

func TestPostgresTableHiddenNames(t *testing.T) {
	for name, inSeries := range map[string]bool{"in the Competition": false, "in the Series": true} {
		t.Run(name, func(t *testing.T) {
			f, _ := postgresFixture(t)
			runTableHiddenNames(t, f, inSeries)
		})
	}
}

// A name hidden in the Competition, or in its Series alone, is in no table
// outside the organizers' screens, a person's own and a team member's alike,
// whatever the table is and whoever reads it, from the moment it is hidden.
// Which questions a person solved goes with their name; a team's stay with its
// own.
func runTableHiddenNames(t *testing.T, f fixture, inSeries bool) {
	t.Helper()
	ctx := t.Context()
	r := f.seriesRound(t)
	const (
		shown  = "Kediler [Ada Lovelace Grace Hopper] 1 [{A true} {B false}], Linus Torvalds [] 1 [{A false} {B true}]"
		hidden = "Kediler [Gizli yarışmacı Grace Hopper] 1 [{A true} {B false}], Gizli yarışmacı [] 1 []"
	)
	want := func(state, everyone, participants string) {
		t.Helper()
		for who, read := range map[string]struct {
			want string
			read func() (competition.PublicLeaderboard, error)
		}{
			"anyone": {everyone, func() (competition.PublicLeaderboard, error) { return r.public.Leaderboard(ctx, r.competition.Slug) }},
			"a participant": {participants, func() (competition.PublicLeaderboard, error) {
				return r.public.MyLeaderboard(ctx, authz.Principal{ID: r.grace.OwnerID.String()}, r.competition.ID)
			}},
		} {
			board, err := read.read()
			if read.want == "" {
				if !errors.Is(err, competition.ErrNotFound) {
					t.Errorf("%s, %s: %+v %v", state, who, board, err)
				}
				continue
			}
			var rows []string
			for _, row := range board.Rows {
				rows = append(rows, fmt.Sprintf("%s %v %d %v", row.DisplayName, slices.Sorted(slices.Values(row.Members)), *row.Solved, row.Items))
			}
			if got := strings.Join(rows, ", "); err != nil || board.State != state || got != read.want {
				t.Errorf("%s, %s: %s %q %v, want %q", state, who, board.State, got, err, read.want)
			}
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	hide := func() {
		t.Helper()
		if !inSeries {
			must(r.svc.HideName(ctx, agcLeader, r.competition.ID, r.linus.ID, "İtiraz"))
			must(r.svc.HideMemberName(ctx, agcLeader, r.competition.ID, r.team.ID, r.ada.ID, "İtiraz"))
			return
		}
		for _, e := range r.alone {
			must(r.svc.HideSeriesName(ctx, agcLeader, r.series, e.ID, nil))
		}
	}
	want(competition.TableLive, shown, shown)
	hide()
	want(competition.TableLive, hidden, hidden)
	at := pause()
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	want(competition.TableFrozen, hidden, hidden)
	if inSeries {
		for _, e := range r.alone {
			must(r.svc.ShowSeriesName(ctx, agcLeader, r.series, e.ID, nil))
		}
		want(competition.TableFrozen, shown, shown)
		hide()
		want(competition.TableFrozen, hidden, hidden)
	}
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityParticipants)})
	want(competition.TableLive, "", hidden)
	_, err := r.svc.Close(ctx, agcLeader, r.competition.ID)
	must(err)
	want(competition.TableEnded, "", hidden)
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	want(competition.TableEnded, hidden, hidden)
	r.publish(t, r.competition.ID, "")
	want(competition.TablePublished, hidden, hidden)
}

func TestServiceTableAheadOfPublic(t *testing.T) {
	t.Parallel()
	runTableAheadOfPublic(t, newFixture(t, memoryStore))
}

func TestPostgresTableAheadOfPublic(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAheadOfPublic(t, f)
}

// The organizers' table may be projected only while everything on it is on the
// public one: every name, and every row.
func runTableAheadOfPublic(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	r := f.seriesRound(t)
	id := r.competition.ID
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ahead := func(what string, asOf *time.Time, want bool) {
		t.Helper()
		board, err := r.svc.LeaderboardAt(ctx, agcLeader, id, nil, asOf)
		if err != nil || board.AheadOfPublic != want {
			t.Errorf("%s: ahead %t, want %t (%v)", what, board.AheadOfPublic, want, err)
		}
	}
	ahead("the same as the live table", nil, false)

	// Taken back while nobody saw the table: only an earlier moment tells it.
	stage := r.competition.Stages[0].ID
	items, err := r.svc.Items(ctx, agcLeader, id, stage)
	do(err)
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
	wrong, err := r.svc.AddVerdict(ctx, agcLeader, id, stage, competition.VerdictInput{EntrantID: r.linus.ID, ItemID: items[0].ID, Verdict: scoring.Accepted, OccurredAt: minute(6)})
	do(err)
	before := pause()
	_, err = r.svc.Revoke(ctx, agcLeader, id, wrong.ID, "Yanlış")
	do(err)
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	ahead("a score taken back before the table was open", nil, false)
	ahead("the moment before it was taken back", &before, true)

	for i, who := range []string{"a member", "a person"} {
		do(r.svc.HideSeriesName(ctx, agcLeader, r.series, r.alone[i].ID, nil))
		ahead(who+" hidden in the Series", nil, true)
		do(r.svc.ShowSeriesName(ctx, agcLeader, r.series, r.alone[i].ID, nil))
		ahead(who+" shown again", nil, false)
	}
	late, err := r.tickets.Create(ctx, ticket.Ticket{EventID: r.competition.EventID, TicketType: ticket.Guest, GuestFirstName: "Puansız", GuestLastName: "Yarışmacı"})
	do(err)
	added, err := r.svc.AddEntrants(ctx, agcLeader, id, []uuid.UUID{late.ID})
	do(err)
	ahead("a row without a score", nil, true)
	_, err = r.svc.Withdraw(ctx, agcLeader, id, added[0].ID, "Ayrıldı")
	do(err)
	ahead("that one gone", nil, false)

	pause()
	_, err = r.svc.Close(ctx, agcLeader, id)
	do(err)
	closed, err := r.svc.Leaderboard(ctx, agcLeader, id)
	do(err)
	ahead("the moment of the closing", closed.Public.AsOf, false)
	ahead("a moment before the closing", &before, true)
	_, err = r.svc.Reopen(ctx, agcLeader, id)
	do(err)

	at := pause()
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	ahead("the frozen table", &at, false)
	ahead("a moment before the freeze", &before, true)
	do(r.svc.HideName(ctx, agcLeader, id, r.linus.ID, "İtiraz"))
	ahead("the frozen table, a name hidden", &at, true)
	r.show(t, r.competition, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	ahead("a name hidden", nil, true)
	_, err = r.svc.Withdraw(ctx, agcLeader, id, r.linus.ID, "Ayrıldı")
	do(err)
	ahead("the hidden one gone", nil, false)
	do(r.svc.HideMemberName(ctx, agcLeader, id, r.team.ID, r.grace.ID, "İtiraz"))
	ahead("a member's name hidden", nil, true)
}

func TestServiceTableWithoutPublicPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t, memoryStore)
	c, _, _, _ := f.scored(t)
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	if view := f.leaderboardView(t, c.ID); view.State != competition.TableLive || view.Audience != competition.AudienceEveryone {
		t.Errorf("with the public pages: %+v", view)
	}
	f.svc = competition.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.WithPublic(nil))
	board, err := f.svc.Leaderboard(t.Context(), agcLeader, c.ID)
	if err != nil || board.Public.State != competition.TableHidden || board.Public.Audience != competition.AudienceNobody || !board.AheadOfPublic {
		t.Errorf("without them nobody sees one: %+v %v", board, err)
	}
}

func TestServiceLiveTableWaitsForWhatIsAhead(t *testing.T) {
	t.Parallel()
	runTableOfTheFuture(t, newFixture(t, memoryStore))
}

func TestPostgresLiveTableWaitsForWhatIsAhead(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableOfTheFuture(t, f)
}

// A submission may be typed in with a time a little ahead of ours. It is in
// no table until that time comes, so the end takes nothing back that was seen.
func runTableOfTheFuture(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 1)
	c := f.get(t, pr.id)
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	pr.verdict(t, 0, pr.b, scoring.Accepted, 5)
	if board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID); err != nil || board.AheadOfPublic {
		t.Errorf("nothing is ahead: %+v %v", board, err)
	}
	soon := time.Now().Add(3 * time.Minute)
	if _, err := f.svc.AddVerdict(ctx, agcLeader, c.ID, pr.stage, competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: &soon}); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "live", f.seen(t, c.Slug), "live: 1 Yarışmacı A 200")
	if board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID); err != nil || *board.Rows[0].Score != pts(300) || !board.AheadOfPublic {
		t.Errorf("the organizers' table %+v %v", board, err)
	}
	later := time.Now().Add(time.Hour)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&later)})
	wantSeen(t, "live until a freeze to come", f.seen(t, c.Slug), "live: 1 Yarışmacı A 200")
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "ended", f.seen(t, c.Slug), "ended: 1 Yarışmacı A 200")
}

func TestServiceTableKeepsItsAddress(t *testing.T) {
	t.Parallel()
	runTableAddress(t, newFixture(t, memoryStore))
}

func TestPostgresTableKeepsItsAddress(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAddress(t, f)
}

// The address of a table that anyone could open is printed and shared: a new
// name of the Competition leaves it, also once the table is hidden again.
func runTableAddress(t *testing.T, f fixture) {
	t.Helper()
	c := f.create(t)
	slug := c.Slug
	rename := func(what, name string, kept bool) {
		t.Helper()
		got, err := f.svc.Update(t.Context(), agcLeader, c.ID, competition.UpdateInput{Name: &name})
		if err != nil {
			t.Fatal(err)
		}
		if (got.Slug == slug) != kept {
			t.Errorf("%s: %q was %q", what, got.Slug, slug)
		}
		slug = got.Slug
	}
	rename("a hidden table", "Birinci", false)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityParticipants)})
	rename("a table by the Competition, not by its address", "İkinci", false)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	rename("a live table", "Üçüncü", true)
	if _, err := f.svc.Update(t.Context(), agcLeader, c.ID, competition.UpdateInput{Name: new("İkinci")}); err != nil {
		t.Fatal(err)
	}
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
	rename("a table hidden again", "Dördüncü", true)
	// An organizer may still choose another one.
	got, err := f.svc.Update(t.Context(), agcLeader, c.ID, competition.UpdateInput{Slug: new("guz-finali")})
	if err != nil || got.Slug != "guz-finali" {
		t.Errorf("an address of their own: %q %v", got.Slug, err)
	}

	// Nobody chose a copy's table for it: its address follows its name until
	// they do, or until it starts with the one it came with.
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	source := c.ID
	for _, started := range []bool{false, true} {
		c = f.copyOf(t, source, f.publishedEvent(t, "AGC", nil))
		if c.Stages[0].Visibility != competition.VisibilityLive {
			t.Fatalf("the copy's table: %+v", c.Stages[0])
		}
		slug = c.Slug
		rename("a copy with an open table", "Beşinci", false)
		if started {
			f.run(t, c)
			rename("one that started so", "Altıncı", true)
			f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
			rename("one that started so, hidden since", "Yedinci", true)
			continue
		}
		f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
		rename("one hidden before it started", "Altıncı", false)
		f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
		rename("one opened by the organizers", "Yedinci", true)
	}
}

// brokenTickets fails to name whoever has a Ticket once broken is set.
type brokenTickets struct {
	ticket.Store
	broken *atomic.Bool
}

func (s brokenTickets) Get(ctx context.Context, id uuid.UUID) (ticket.Ticket, error) {
	if s.broken.Load() {
		return ticket.Ticket{}, errors.New("no names now")
	}
	return s.Store.Get(ctx, id)
}

func TestServiceTableNotForEveryoneIsNotRead(t *testing.T) {
	t.Parallel()
	broken := new(atomic.Bool)
	f := newFixtureWith(t, event.NewMemoryStore(), brokenTickets{ticket.NewMemoryStore(), broken}, user.NewMemoryStore(), memoryStore)
	runTableNotForEveryone(t, f, func() { broken.Store(true) })
}

func TestPostgresTableNotForEveryoneIsNotRead(t *testing.T) {
	f, pool := postgresFixture(t)
	slug := runTableNotForEveryone(t, f, func() {
		if _, err := pool.Exec(t.Context(), `UPDATE competition_stages SET strategy = 'bozuk'`); err != nil {
			t.Fatal(err)
		}
	})

	// It costs what a slug nobody has costs, the first time and the next.
	reads := new(countedReads)
	config := pool.Config()
	config.ConnConfig.Tracer = reads
	counted, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer counted.Close()
	public := competition.NewPublic(competition.NewPostgresStore(counted), time.Hour)
	count := func(slug string) int64 {
		t.Helper()
		before := reads.Load()
		if _, err := public.Leaderboard(t.Context(), slug); !errors.Is(err, competition.ErrNotFound) {
			t.Fatal(err)
		}
		return reads.Load() - before
	}
	none := count("agc-hafta-3-000000")
	for _, state := range []struct {
		what   string
		change []string
	}{
		{"for the participants", nil},
		{"hidden", []string{`UPDATE competition_stages SET visibility = 'hidden'`}},
		{"publicResults off", []string{`UPDATE competition_stages SET visibility = 'live'`, `UPDATE competitions SET public_results = false`}},
		{"closed at no known moment", []string{`UPDATE competitions SET public_results = true, status = 'closed', closed_at = NULL`}},
		{"not started", []string{`UPDATE competitions SET status = 'open'`}},
		{"a draft Event", []string{`UPDATE competitions SET status = 'running'`, `UPDATE events SET status = 'draft'`}},
	} {
		for _, sql := range state.change {
			if _, err := pool.Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
		}
		if first, again := count(slug), count(slug); none == 0 || first != none || again != none {
			t.Errorf("%s: %d and %d reads, %d for a slug nobody has", state.what, first, again, none)
		}
	}
}

// countedReads counts what is sent to the database.
type countedReads struct{ atomic.Int64 }

func (r *countedReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	r.Add(1)
	return ctx
}

func (r *countedReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A table that anyone may not see is not computed for the public address, so
// that a failure of it, or the time it takes, does not tell that it is there.
func runTableNotForEveryone(t *testing.T, f fixture, breaks func()) string {
	t.Helper()
	ctx := t.Context()
	in := f.registered(t, "Ada", "Lovelace")
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{in.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(50)}); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityParticipants)})
	public := f.public()
	if _, err := public.Leaderboard(ctx, c.Slug); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("a participants' table, for anyone: %v", err)
	}
	board, err := public.MyLeaderboard(ctx, authz.Principal{ID: in.OwnerID.String()}, c.ID)
	if err != nil || len(board.Rows) != 1 {
		t.Errorf("for a participant, after it was asked for by anyone: %+v %v", board, err)
	}
	breaks()
	if _, err := f.public().Leaderboard(ctx, c.Slug); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("a participants' table that cannot be computed, for anyone: %v", err)
	}
	return c.Slug
}

func TestServiceVisibilitySetting(t *testing.T) {
	t.Parallel()
	runVisibilitySetting(t, newFixture(t, memoryStore))
}

func TestPostgresVisibilitySetting(t *testing.T) {
	f, _ := postgresFixture(t)
	runVisibilitySetting(t, f)
}

// Who sees the table is a setting of the Stage: checked, recorded with its
// values, and no rescore.
func runVisibilitySetting(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	pr := f.problems(t, 1)
	if _, err := pr.set(t, competition.StageInput{EndsAt: sent(minute(60))}); err != nil {
		t.Fatal(err)
	}
	_, err := pr.set(t, competition.StageInput{Visibility: new("everyone")})
	wantFields(t, err, competition.ErrVisibilityUnknown, "visibility")
	_, err = pr.set(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen)})
	wantFields(t, err, competition.ErrFreezeRequired, "freezeAt")
	for what, in := range map[string]competition.StageInput{
		"for a live table":   {Visibility: new(competition.VisibilityLive), FreezeAt: sent(minute(30))},
		"for a hidden table": {FreezeAt: sent(minute(30))},
		"before the start":   {Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(minute(-1))},
		"after the end":      {Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(minute(61))},
	} {
		_, err := pr.set(t, in)
		if err == nil {
			t.Fatalf("a freeze %s", what)
		}
		wantFields(t, err, competition.ErrFreeze, "freezeAt")
	}
	// Nothing has begun: no reason.
	got, err := pr.set(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(minute(30))})
	if err != nil {
		t.Fatal(err)
	}
	version := got.Stages[0].ConfigVersion
	if st := got.Stages[0]; st.Visibility != competition.VisibilityFrozen || !st.FreezeAt.Equal(*minute(30)) || version != 5 {
		t.Fatalf("stage %+v", st)
	}
	_, err = pr.set(t, competition.StageInput{EndsAt: sent(minute(20))})
	wantFields(t, err, competition.ErrFreeze, "freezeAt")
	_, err = pr.set(t, competition.StageInput{FreezeAt: sent(nil)})
	wantFields(t, err, competition.ErrFreezeRequired, "freezeAt")

	f.run(t, got)
	pr.verdict(t, 0, pr.a, scoring.Accepted, 5)
	preview := f.preview(t, pr.id)
	_, err = pr.set(t, competition.StageInput{FreezeAt: sent(minute(20))})
	if !errors.Is(err, competition.ErrReasonRequired) {
		t.Fatalf("without a reason: %v", err)
	}
	if got, err = pr.set(t, competition.StageInput{FreezeAt: sent(minute(20)), Reason: "Final"}); err != nil || got.Stages[0].ConfigVersion != version {
		t.Fatalf("%+v %v", got.Stages, err)
	}
	if again := f.preview(t, pr.id); again.BasedOn != preview.BasedOn {
		t.Error("who sees the table changed the previewed result")
	}
	// The same again is no change; another visibility drops the moment.
	if _, err := pr.set(t, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(minute(20)), Reason: "Final"}); err != nil {
		t.Fatal(err)
	}
	if got, err = pr.set(t, competition.StageInput{Visibility: new(competition.VisibilityHidden), Reason: "Gizli"}); err != nil || got.Stages[0].FreezeAt != nil {
		t.Fatalf("%+v %v", got.Stages, err)
	}
	history, err := f.svc.History(ctx, agcLeader, pr.id)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, h := range history {
		if h.Kind == audit.Updated && h.Data.Reason != "" {
			raw, err := json.Marshal(h.Data)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, string(raw))
		}
	}
	if len(rows) != 2 || !strings.Contains(rows[1], "2026-12-01T10:30:00Z") || !strings.Contains(rows[1], "2026-12-01T10:20:00Z") || !strings.Contains(rows[1], "Final") ||
		strings.Contains(rows[1], "configVersion") || !strings.Contains(rows[0], `"frozen"`) || !strings.Contains(rows[0], `"hidden"`) {
		t.Errorf("history %q", rows)
	}
	// A member without the Team's setting, and one outside it, change nothing.
	if _, err := f.svc.UpdateStage(ctx, agcMember, pr.id, pr.stage, competition.StageInput{Visibility: new(competition.VisibilityLive), Reason: "x"}); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member: %v", err)
	}
}

func TestServiceCopiesVisibility(t *testing.T) {
	t.Parallel()
	runCopiedVisibility(t, newFixture(t, memoryStore))
}

func TestPostgresCopiesVisibility(t *testing.T) {
	f, _ := postgresFixture(t)
	runCopiedVisibility(t, f)
}

// A copy's table freezes as far into it, or is hidden: never live instead.
func runCopiedVisibility(t *testing.T, f fixture) {
	t.Helper()
	source := f.publishedEvent(t, "AGC", &stageStart)
	c, err := f.svc.Create(t.Context(), agcLeader, source.ID, competition.CreateInput{Name: "Kaynak"})
	if err != nil {
		t.Fatal(err)
	}
	f.show(t, c, competition.StageInput{StartsAt: sent(minute(0)), Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(minute(30))})
	next := stageStart.AddDate(0, 0, 7)
	if st := f.copyOf(t, c.ID, f.publishedEvent(t, "AGC", &next)).Stages[0]; st.Visibility != competition.VisibilityFrozen || st.FreezeAt == nil || !st.FreezeAt.Equal(next.Add(30*time.Minute)) {
		t.Errorf("the week after %+v", st)
	}
	if st := f.copyOf(t, c.ID, f.publishedEvent(t, "AGC", nil)).Stages[0]; st.Visibility != competition.VisibilityHidden || st.FreezeAt != nil {
		t.Errorf("without a date %+v", st)
	}
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityParticipants)})
	if st := f.copyOf(t, c.ID, f.publishedEvent(t, "AGC", nil)).Stages[0]; st.Visibility != competition.VisibilityParticipants {
		t.Errorf("a participants' table %+v", st)
	}
}

// An Event's cancellation shows nothing, and its undoing the table as it was:
// the closing is still the one before it.
func TestPostgresTableOfACancelledEvent(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c, _, _, _ := f.scored(t)
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	f.correct(t, c.ID, 99)
	const ended = "ended: 1 Ada Lovelace 60"
	wantSeen(t, "closed", f.seen(t, c.Slug), ended)
	if _, err := f.events.Cancel(ctx, f.event.ID, nil, "Salon yok", false); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "cancelled", f.seen(t, c.Slug), "none")
	if _, err := f.events.Uncancel(ctx, f.event.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "published again", f.seen(t, c.Slug), ended)
	// Without the moment of the closing nothing says what was seen last.
	if _, err := pool.Exec(ctx, `UPDATE competitions SET closed_at = NULL WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "closed by an older release", f.seen(t, c.Slug), "none")
	if _, err := pool.Exec(ctx, `UPDATE events SET status = 'draft' WHERE id = $1`, f.event.ID); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "a draft event", f.seen(t, c.Slug), "none")
}

// slowTickets answers a guest's name after waiting, so that requests meet.
type slowTickets struct {
	ticket.Store
	reads *atomic.Int64
	wait  chan struct{}
}

func (s slowTickets) Get(ctx context.Context, id uuid.UUID) (ticket.Ticket, error) {
	if s.wait != nil {
		s.reads.Add(1)
		<-s.wait
	}
	return s.Store.Get(ctx, id)
}

// A live table is computed once at a time and kept; scores do not drop it,
// and a change of who sees it does.
func TestServiceTableIsComputedOnce(t *testing.T) {
	t.Parallel()
	var events event.Store = event.NewMemoryStore()
	tickets, users := ticket.NewMemoryStore(), user.NewMemoryStore()
	gate := &slowTickets{Store: tickets, reads: new(atomic.Int64)}
	f := newFixtureWith(t, events, gate, users, memoryStore)
	ctx := t.Context()
	public := competition.NewPublic(f.store.(competition.PublicStore), time.Hour, competition.WithLiveTTL(time.Hour))
	f.svc = competition.NewService(public.Watch(f.store), f.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	c, _, _, _ := f.scored(t)
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	score := func() string {
		t.Helper()
		board, err := public.Leaderboard(ctx, c.Slug)
		if err != nil {
			t.Fatal(err)
		}
		return board.Rows[0].Score.String()
	}

	gate.wait = make(chan struct{})
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() {
			if _, err := public.Leaderboard(ctx, c.Slug); err != nil {
				t.Error(err)
			}
		})
	}
	// Whoever asked first and left does not stop the reading.
	left, cancel := context.WithCancel(ctx)
	cancel()
	all.Go(func() {
		if _, err := public.Leaderboard(left, c.Slug); err != nil {
			t.Error(err)
		}
	})
	time.Sleep(50 * time.Millisecond)
	close(gate.wait)
	all.Wait()
	got := gate.reads.Swap(0)
	f.open(t, c.Slug)
	if one := gate.reads.Load(); got != one || one == 0 {
		t.Errorf("%d readings of the Ticket for 21 requests, %d for one", got, one)
	}
	f.correct(t, c.ID, 70)
	if got := score(); got != "60" {
		t.Errorf("a score dropped the kept table: %s", got)
	}
	at := time.Now().Add(time.Hour)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)})
	if got := score(); got != "70" {
		t.Errorf("after a change of who sees it: %s", got)
	}
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityHidden)})
	if _, err := public.Leaderboard(ctx, c.Slug); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("hidden: %v", err)
	}
}
