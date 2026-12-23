package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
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

	// The organizers' table of a moment is the public one's, and theirs says
	// it holds more.
	asOf, err := f.svc.LeaderboardAt(ctx, agcLeader, c.ID, &at)
	if err != nil {
		t.Fatal(err)
	}
	if len(asOf.Rows) != 3 || asOf.Rows[0].EntrantID != pr.entrants[1] || *asOf.Rows[0].Score != pts(200) || *asOf.Rows[1].Score != pts(150) ||
		asOf.Rows[0].EntryID != nil || asOf.AheadOfPublic || asOf.AsOf == nil {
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
	if err != nil || board.Version != 1 || board.PublishedAt == nil || fmt.Sprint(board.Rows) != fmt.Sprint(result.Rows) {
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
	f, pool := postgresFixture(t)
	c := runTableNames(t, f)
	// An erased account is not named, by an older table either.
	if _, err := pool.Exec(t.Context(), `UPDATE users SET first_name = '', last_name = '', deleted_at = now() WHERE first_name = 'Grace'`); err != nil {
		t.Fatal(err)
	}
	if got := f.open(t, c.Slug); strings.Contains(got, "Grace") || !strings.Contains(got, user.DeletedDisplayName) {
		t.Errorf("an erased member: %s", got)
	}
}

// A frozen table freezes scores, not names: an objection is heard on it.
func runTableNames(t *testing.T, f fixture) competition.Competition {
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
	return c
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
	if got := gate.reads.Load(); got != 1 {
		t.Errorf("%d readings of one name for 21 requests", got)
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
