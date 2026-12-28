package competition_test

import (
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
)

// several is a running Competition with a qualifier and a final, typed in
// scores in both, and one member of the club for each name.
type several struct {
	fixture
	id           uuid.UUID
	slug         string
	first, final uuid.UUID
	names        []string
	entrants     map[string]uuid.UUID
	people       map[string]authz.Principal
}

func (f fixture) several(t *testing.T, names ...string) several {
	t.Helper()
	ctx := t.Context()
	c := f.create(t)
	out := several{fixture: f, id: c.ID, slug: c.Slug, first: c.Stages[0].ID, names: names, entrants: map[string]uuid.UUID{}, people: map[string]authz.Principal{}}
	var tickets []uuid.UUID
	for _, name := range names {
		tk := f.registered(t, name, "Işık")
		tickets = append(tickets, tk.ID)
		out.people[name] = authz.Principal{ID: tk.OwnerID.String()}
	}
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, tickets)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range added {
		name, _, _ := strings.Cut(e.DisplayName, " ")
		out.entrants[name] = e.ID
	}
	out.final = out.add(t, "Final").Stages[1].ID
	f.run(t, c)
	return out
}

func (s several) add(t *testing.T, name string) competition.Competition {
	t.Helper()
	c, err := s.svc.AddStage(t.Context(), agcLeader, s.id, competition.AddStageInput{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s several) ids(names ...string) []uuid.UUID {
	out := []uuid.UUID{}
	for _, name := range names {
		out = append(out, s.entrants[name])
	}
	return out
}

func (s several) named(ids []uuid.UUID) string {
	out := []string{}
	for _, id := range ids {
		for name, entrant := range s.entrants {
			if entrant == id {
				out = append(out, name)
			}
		}
	}
	return strings.Join(out, " ")
}

// score writes "Ada 100, Bora 80" in the Stage, over what is there.
func (s several) score(t *testing.T, stage uuid.UUID, scores string) {
	t.Helper()
	for _, one := range strings.Split(scores, ", ") {
		var name string
		var points float64
		if _, err := fmt.Sscan(one, &name, &points); err != nil {
			t.Fatal(err)
		}
		in := competition.ScoreInput{EntrantID: s.entrants[name], StageID: &stage, Points: pts(points), Reason: "Düzeltme"}
		for _, row := range s.board(t, stage).Rows {
			if row.EntrantID == in.EntrantID {
				in.ReplacesID = row.EntryID
			}
		}
		if _, err := s.svc.SetScore(t.Context(), agcLeader, s.id, in); err != nil {
			t.Fatalf("%s: %v", one, err)
		}
	}
}

func (s several) board(t *testing.T, stage uuid.UUID) competition.Leaderboard {
	t.Helper()
	board, err := s.svc.LeaderboardAt(t.Context(), agcLeader, s.id, &stage, nil)
	if err != nil {
		t.Fatal(err)
	}
	return board
}

// wantOutside checks which Stage the organizers read the table outside is of,
// uuid.Nil for none.
func (s several) wantOutside(t *testing.T, what string, want uuid.UUID) {
	t.Helper()
	for _, stage := range []uuid.UUID{s.first, s.final} {
		var got uuid.UUID
		if of := s.board(t, stage).Public.StageID; of != nil {
			got = *of
		}
		if got != want {
			t.Errorf("%s: the table outside is of %v, want %v", what, got, want)
		}
	}
}

// inTies puts the rows that share a rank, or have none, in the names' order:
// Entrants added together are in no order of their own.
func inTies(rows []string) string {
	rank := func(row string) string { return strings.SplitN(row, " ", 2)[0] }
	for from := 0; from < len(rows); {
		to := from + 1
		for to < len(rows) && rank(rows[to]) == rank(rows[from]) {
			to++
		}
		slices.Sort(rows[from:to])
		from = to
	}
	return strings.Join(rows, ", ")
}

// table is the Stage's as "1 Ada 100, - Ece".
func (s several) table(t *testing.T, stage uuid.UUID) string {
	t.Helper()
	var out []string
	for _, row := range s.board(t, stage).Rows {
		name, _, _ := strings.Cut(row.DisplayName, " ")
		if row.Rank == nil {
			out = append(out, "- "+name)
			continue
		}
		out = append(out, fmt.Sprintf("%d %s %s", *row.Rank, name, *row.Score))
	}
	return inTies(out)
}

func (s several) advance(t *testing.T, stage uuid.UUID, in competition.AdvanceInput) competition.Advancement {
	t.Helper()
	in.Reason = "Finale kalanlar"
	made, err := s.svc.Advance(t.Context(), agcLeader, s.id, stage, in)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func (s several) undo(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := s.svc.RevokeAdvancement(t.Context(), agcLeader, s.id, id, "Yanlış"); err != nil {
		t.Fatal(err)
	}
}

func top(n int) competition.AdvanceInput {
	return competition.AdvanceInput{Rule: competition.AdvanceTopN, N: &n}
}

func threshold(p float64) competition.AdvanceInput {
	return competition.AdvanceInput{Rule: competition.AdvanceThreshold, Threshold: new(pts(p))}
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

func TestServiceAdvance(t *testing.T) {
	t.Parallel()
	runAdvance(t, newFixture(t, memoryStore))
}

func TestPostgresAdvance(t *testing.T) {
	f, _ := postgresFixture(t)
	runAdvance(t, f)
}

// Who goes to the next Stage by each rule, who may write what there, and how
// it is taken back.
func runAdvance(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can", "Derya", "Ece")
	s.score(t, s.first, "Ada 100, Bora 80, Can 80, Derya 50")
	const qualifier = "1 Ada 100, 2 Bora 80, 2 Can 80, 4 Derya 50, - Ece"
	wantSeen(t, "the qualifier", s.table(t, s.first), qualifier)
	wantSeen(t, "a final nobody is in", s.table(t, s.final), "")

	// Nobody is scored in a Stage they did not get to, whatever the write.
	inFinal := func(name string) competition.ScoreInput {
		return competition.ScoreInput{EntrantID: s.entrants[name], StageID: &s.final, Points: pts(5)}
	}
	refused := func(step, name string) {
		t.Helper()
		_, err := s.svc.SetScore(ctx, agcLeader, s.id, inFinal(name))
		wantErr(t, step+": a score", err, competition.ErrNotInStage)
		_, err = s.svc.SetScores(ctx, agcLeader, s.id, competition.ScoresInput{StageID: &s.final, Items: []competition.ScoreItem{{EntrantID: s.entrants[name], Points: pts(5)}}})
		var each *competition.ScoresError
		if !errors.As(err, &each) || len(each.Items) != 1 || !errors.Is(each.Items[0].Err, competition.ErrNotInStage) {
			t.Errorf("%s: scores together: %v", step, err)
		}
		_, err = s.svc.Adjust(ctx, agcLeader, s.id, competition.AdjustmentInput{EntrantID: s.entrants[name], StageID: &s.final, Kind: competition.AdjustmentBonus, Points: new(pts(5)), Reason: "Ek"})
		wantErr(t, step+": a bonus", err, competition.ErrNotInStage)
	}
	refused("before anybody advanced", "Ada")

	for what, in := range map[string]struct {
		in   competition.AdvanceInput
		want error
	}{
		"no rule":               {competition.AdvanceInput{}, competition.ErrAdvanceRule},
		"first none":            {top(0), competition.ErrAdvanceN},
		"places of a threshold": {competition.AdvanceInput{Rule: competition.AdvanceThreshold, N: new(2), Threshold: new(pts(1))}, competition.ErrAdvanceN},
		"no threshold":          {competition.AdvanceInput{Rule: competition.AdvanceThreshold}, competition.ErrAdvanceThreshold},
		"nobody picked":         {competition.AdvanceInput{Rule: competition.AdvanceManual}, competition.ErrAdvanceNoEntrants},
		"nobody meets it":       {threshold(1000), competition.ErrNobodyAdvances},
		"picked twice":          {competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ada", "Ada")}, competition.ErrDuplicateEntrant},
		"picked from elsewhere": {competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: []uuid.UUID{uuid.New()}}, competition.ErrUnknownEntrant},
	} {
		in.in.Reason = "Neden"
		_, err := s.svc.Advance(ctx, agcLeader, s.id, s.first, in.in)
		wantErr(t, what, err, in.want)
	}
	_, err := s.svc.Advance(ctx, agcLeader, s.id, s.first, top(2))
	wantErr(t, "no reason", err, competition.ErrReasonRequired)
	last := top(2)
	last.Reason = "Neden"
	_, err = s.svc.Advance(ctx, agcLeader, s.id, s.final, last)
	wantErr(t, "from the last Stage", err, competition.ErrLastStage)
	_, err = s.svc.Advance(ctx, agcLeader, s.id, uuid.New(), last)
	wantErr(t, "from no Stage", err, competition.ErrStageNotFound)
	_, err = s.svc.Advance(ctx, agcMember, s.id, s.first, last)
	wantErr(t, "a member", err, competition.ErrForbidden)
	_, err = s.svc.Advance(ctx, s.people["Ada"], s.id, s.first, last)
	wantErr(t, "a competitor", err, competition.ErrForbidden)

	// Who shares the last place goes along, in the ranking's order.
	made := s.advance(t, s.first, top(2))
	if got := s.named(made.EntrantIDs); got != "Ada Bora Can" && got != "Ada Can Bora" || made.Outdated == nil || *made.Outdated || made.Basis != "leader" || made.StageID != s.first || made.ToStageID != s.final {
		t.Errorf("first two places: %s, %+v", got, made)
	}
	wantSeen(t, "the qualifier after it", s.table(t, s.first), qualifier)
	wantSeen(t, "the final after it", s.table(t, s.final), "- Ada, - Bora, - Can")
	refused("left behind", "Derya")
	s.score(t, s.final, "Can 9, Ada 7")
	wantSeen(t, "the final", s.table(t, s.final), "1 Can 9, 2 Ada 7, - Bora")
	again := top(1)
	again.Reason = "Yeniden"
	_, err = s.svc.Advance(ctx, agcLeader, s.id, s.first, again)
	wantErr(t, "a second one", err, competition.ErrAdvanced)

	// A later correction changes the Stage's ranking and not who went.
	s.score(t, s.first, "Derya 90")
	list, err := s.svc.Advancements(ctx, agcLeader, s.id)
	if err != nil || len(list) != 1 || list[0].Outdated == nil || !*list[0].Outdated || !slices.Equal(list[0].EntrantIDs, made.EntrantIDs) {
		t.Errorf("after a correction %+v, %v", list, err)
	}
	wantSeen(t, "the final keeps its Entrants", s.table(t, s.final), "1 Can 9, 2 Ada 7, - Bora")
	s.score(t, s.first, "Derya 50")

	// Taken back, nobody is in the final; its scores wait for whoever comes.
	_, err = s.svc.RevokeAdvancement(ctx, agcLeader, s.id, made.ID, " ")
	wantErr(t, "taken back without a reason", err, competition.ErrReasonRequired)
	_, err = s.svc.RevokeAdvancement(ctx, agcMember, s.id, made.ID, "Yanlış")
	wantErr(t, "taken back by a member", err, competition.ErrForbidden)
	_, err = s.svc.RevokeAdvancement(ctx, agcLeader, s.id, uuid.New(), "Yanlış")
	wantErr(t, "one there is not", err, competition.ErrNotFound)
	s.undo(t, made.ID)
	_, err = s.svc.RevokeAdvancement(ctx, agcLeader, s.id, made.ID, "Yanlış")
	wantErr(t, "taken back twice", err, competition.ErrConflict)
	if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, s.first, competition.StageInput{Name: new("Ön eleme")}); err != nil {
		t.Fatalf("a name needs no reason: %v", err)
	}
	wantSeen(t, "the final taken back", s.table(t, s.final), "")
	refused("taken back", "Ada")

	// The caller names whom they saw; others now is a refusal with the list.
	seen := threshold(80)
	seen.EntrantIDs, seen.Reason = s.ids("Ada"), "Neden"
	_, err = s.svc.Advance(ctx, agcLeader, s.id, s.first, seen)
	var changed *competition.AdvanceChangedError
	if !errors.As(err, &changed) || len(changed.EntrantIDs) != 3 {
		t.Errorf("others than were seen: %v", err)
	}
	seen.EntrantIDs = s.ids("Can", "Bora", "Ada")
	at := s.advance(t, s.first, seen)
	wantSeen(t, "who is back is scored again", s.table(t, s.final), "1 Can 9, 2 Ada 7, - Bora")
	s.undo(t, at.ID)

	// By hand: whoever is active, with a score or without, but never oneself.
	pick := competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ece", "Can")}
	by := s.advance(t, s.first, pick)
	if got := s.named(by.EntrantIDs); got != "Ece Can" || by.Outdated == nil || *by.Outdated {
		t.Errorf("picked %s, %+v", got, by)
	}
	wantSeen(t, "the final of the picked", s.table(t, s.final), "1 Can 9, - Ece")
	if _, err := s.svc.Withdraw(ctx, agcLeader, s.id, s.entrants["Can"], "Gelemedi"); err != nil {
		t.Fatal(err)
	}
	wantSeen(t, "without who withdrew", s.table(t, s.final), "- Ece")
	s.undo(t, by.ID)
	gone := competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Can"), Reason: "Neden"}
	_, err = s.svc.Advance(ctx, agcLeader, s.id, s.first, gone)
	wantErr(t, "one who withdrew", err, competition.ErrUnknownEntrant)
	own := competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ada"), Reason: "Neden"}
	organizer := s.people["Ada"]
	organizer.Groups = agcLeader.Groups
	_, err = s.svc.Advance(ctx, organizer, s.id, s.first, own)
	wantErr(t, "oneself", err, competition.ErrOwnEntrant)

	var kinds []string
	history, err := s.svc.History(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range history {
		if h.Kind == audit.StageAdded || h.Kind == audit.StageAdvanced || h.Kind == audit.AdvancementRevoked {
			kinds = append(kinds, fmt.Sprintf("%s %s %d", h.Kind, h.Data.Stage, h.Data.Entrants))
		}
	}
	if want := []string{
		"advancement_revoked Ön eleme 2", "stage_advanced Ön eleme 2", "advancement_revoked Ön eleme 3", "stage_advanced Ön eleme 3",
		"advancement_revoked  3", "stage_advanced  3", "stage_added Final 0",
	}; !slices.Equal(kinds, want) {
		t.Errorf("history %q, want %q", kinds, want)
	}
}

func TestServiceAdvanceTwice(t *testing.T) {
	t.Parallel()
	runAdvanceTwice(t, newFixture(t, memoryStore))
}

func TestPostgresAdvanceTwice(t *testing.T) {
	f, _ := postgresFixture(t)
	runAdvanceTwice(t, f)
}

// Through three Stages: only who is in a Stage goes further, and the last
// advancement is the first one taken back.
func runAdvanceTwice(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can", "Derya")
	third := s.add(t, "Büyük final").Stages[2].ID
	s.score(t, s.first, "Ada 4, Bora 3, Can 2, Derya 1")
	one := s.advance(t, s.first, top(3))
	outsider := competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Derya"), Reason: "Neden"}
	_, err := s.svc.Advance(ctx, agcLeader, s.id, s.final, outsider)
	wantErr(t, "one who is not in the Stage", err, competition.ErrNotInStage)
	s.score(t, s.final, "Can 9, Bora 5, Ada 1")
	two := s.advance(t, s.final, top(2))
	wantSeen(t, "the third Stage", s.table(t, third), "- Bora, - Can")
	_, err = s.svc.RevokeAdvancement(ctx, agcLeader, s.id, one.ID, "Yanlış")
	wantErr(t, "one that others went further from", err, competition.ErrAdvanced)
	s.score(t, third, "Can 1, Bora 2")
	if got := s.preview(t, s.id); len(got.Rows) != 2 || got.Rows[0].EntrantID != s.entrants["Bora"] {
		t.Errorf("the result is the last Stage's: %+v", got.Rows)
	}
	_, err = s.svc.ArchiveStage(ctx, agcLeader, s.id, third, "Yapılmadı")
	wantErr(t, "a Stage with Entrants", err, competition.ErrAdvanced)
	s.undo(t, two.ID)
	if _, err := s.svc.ArchiveStage(ctx, agcLeader, s.id, third, "Yapılmadı"); err != nil {
		t.Fatal(err)
	}
	c := s.get(t, s.id)
	if len(c.Stages) != 2 || c.Stages[1].ID != s.final {
		t.Errorf("Stages after one is gone: %+v", c.Stages)
	}
	if got := s.preview(t, s.id); len(got.Rows) != 3 || got.Rows[0].EntrantID != s.entrants["Can"] {
		t.Errorf("the result is the final's again: %+v", got.Rows)
	}
	// The place of the one that is gone stays its own.
	c = s.add(t, "Yeni final")
	if len(c.Stages) != 3 || c.Stages[2].Position != 3 || c.Stages[2].Name != "Yeni final" {
		t.Errorf("a new last Stage: %+v", c.Stages)
	}
}

func TestServiceAdvancedTable(t *testing.T) {
	t.Parallel()
	runAdvancedTable(t, newFixture(t, memoryStore))
}

func TestPostgresAdvancedTable(t *testing.T) {
	f, _ := postgresFixture(t)
	runAdvancedTable(t, f)
}

// Outside the organizers' screens the table is the Stage's that somebody
// advanced to, and who did not is not in it: not for everyone, not for
// themselves.
func runAdvancedTable(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	s := f.several(t, "Ada", "Bora", "Can")
	s.score(t, s.first, "Ada 30, Bora 20, Can 10")
	see := func(stage uuid.UUID, visibility string) {
		t.Helper()
		if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, stage, competition.StageInput{Visibility: &visibility, Reason: "Tablo"}); err != nil {
			t.Fatal(err)
		}
	}
	// mine is the table as the person sees it, with the Stage it says it is of.
	mine := func(name string) string {
		t.Helper()
		board, err := s.public().MyLeaderboard(ctx, s.people[name], s.id)
		if errors.Is(err, competition.ErrNotFound) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(board)
		if err != nil {
			t.Fatal(err)
		}
		return board.Stage + " " + shownTable(t, string(raw))
	}
	want := func(what, everyone, person string) {
		t.Helper()
		wantSeen(t, what+", for everyone", s.seen(t, s.slug), everyone)
		for _, name := range s.names {
			wantSeen(t, what+", for "+name, mine(name), person)
		}
	}
	const qualifier = "live: 1 Ada Işık 30, 2 Bora Işık 20, 3 Can Işık 10"
	see(s.first, competition.VisibilityLive)
	want("the qualifier", qualifier, " "+qualifier)
	see(s.final, competition.VisibilityLive)
	want("a final nobody is in yet", qualifier, " "+qualifier)
	s.wantOutside(t, "a final nobody is in yet", s.first)
	see(s.final, competition.VisibilityHidden)

	made := s.advance(t, s.first, top(2))
	s.score(t, s.final, "Bora 9")
	want("a final that is hidden", "none", "none")
	s.wantOutside(t, "a final that is hidden", s.final)
	see(s.final, competition.VisibilityParticipants)
	want("a final for the competitors", "none", "Final live: 1 Bora Işık 9")
	see(s.final, competition.VisibilityLive)
	want("the final", "live: 1 Bora Işık 9", "Final live: 1 Bora Işık 9")
	s.score(t, s.first, "Can 25")
	want("a correction in the qualifier", "live: 1 Bora Işık 9", "Final live: 1 Bora Işık 9")
	if board := s.board(t, s.first); !board.AheadOfPublic {
		t.Error("the qualifier is not what everyone sees")
	}
	if board := s.board(t, s.final); !board.AheadOfPublic {
		t.Error("that Ada has no score there is not what everyone sees")
	}

	s.undo(t, made.ID)
	const corrected = "live: 1 Ada Işık 30, 2 Can Işık 25, 3 Bora Işık 20"
	want("taken back", corrected, " "+corrected)
	s.wantOutside(t, "taken back", s.first)
	s.advance(t, s.first, top(2))
	want("others advanced", "live: ", "Final live: ")
	s.score(t, s.final, "Can 4, Ada 3")
	want("the final again", "live: 1 Can Işık 4, 2 Ada Işık 3", "Final live: 1 Can Işık 4, 2 Ada Işık 3")

	s.publish(t, s.id, "")
	const result = "published: 1 Can Işık 4, 2 Ada Işık 3"
	want("published", result, " "+result)
	s.wantOutside(t, "published", uuid.Nil)
	if len(s.board(t, s.first).Rows) != 3 {
		t.Error("the qualifier keeps who did not advance")
	}
}

func TestServiceTableAfterItsEnd(t *testing.T) {
	t.Parallel()
	runTableAfterItsEnd(t, newFixture(t, memoryStore))
}

func TestPostgresTableAfterItsEnd(t *testing.T) {
	f, _ := postgresFixture(t)
	runTableAfterItsEnd(t, f)
}

// Who advances once the final's table stands still is not in it, so the table
// stays the one that was seen last, never an empty one.
func runTableAfterItsEnd(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	see := func(s several, stage uuid.UUID, in competition.StageInput) {
		t.Helper()
		in.Reason = "Tablo"
		if _, err := s.svc.UpdateStage(ctx, agcLeader, s.id, stage, in); err != nil {
			t.Fatal(err)
		}
	}
	live := competition.StageInput{Visibility: new(competition.VisibilityLive)}
	frozen := func(at time.Time) competition.StageInput {
		return competition.StageInput{Visibility: new(competition.VisibilityFrozen), FreezeAt: sent(&at)}
	}
	want := func(s several, what, want string) {
		t.Helper()
		wantSeen(t, what, s.seen(t, s.slug), want)
	}

	s := f.several(t, "Ada", "Bora", "Can")
	see(s, s.first, live)
	see(s, s.final, live)
	s.score(t, s.first, "Ada 30, Bora 20, Can 10")
	if _, err := s.svc.Close(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	const qualifier = "ended: 1 Ada Işık 30, 2 Bora Işık 20, 3 Can Işık 10"
	want(s, "closed", qualifier)
	made := s.advance(t, s.first, top(2))
	want(s, "advanced after the closing", qualifier)
	s.wantOutside(t, "advanced after the closing", s.first)
	if board := s.board(t, s.final); !board.AheadOfPublic || len(board.Rows) != 2 {
		t.Errorf("the organizers' final: %+v", board)
	}
	s.score(t, s.final, "Bora 9, Ada 8")
	want(s, "scored after the closing", qualifier)
	if _, err := s.svc.Reopen(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	const final = "1 Bora Işık 9, 2 Ada Işık 8"
	want(s, "running again", "live: "+final)
	see(s, s.final, frozen(pause()))
	want(s, "the final frozen", "frozen: "+final)
	s.undo(t, made.ID)
	want(s, "taken back after the freeze", "frozen: "+final)
	s.advance(t, s.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Can")})
	want(s, "others advanced after the freeze", "frozen: "+final)
	if _, err := s.svc.Close(ctx, agcLeader, s.id); err != nil {
		t.Fatal(err)
	}
	want(s, "closed after the freeze", "ended: "+final)

	// A final that froze before anybody was in it never comes to sight; the
	// qualifier goes on by its own rule.
	s = f.several(t, "Ada", "Bora")
	see(s, s.first, live)
	see(s, s.final, frozen(pause()))
	s.score(t, s.first, "Ada 30, Bora 20")
	s.advance(t, s.first, top(1))
	s.score(t, s.final, "Ada 5")
	want(s, "advanced after the freeze", "live: 1 Ada Işık 30, 2 Bora Işık 20")
	s.score(t, s.first, "Bora 40")
	want(s, "corrected after it", "live: 1 Bora Işık 40, 2 Ada Işık 30")
	s.publish(t, s.id, "")
	want(s, "published", "published: 1 Ada Işık 5")
}

func TestServiceStaffStages(t *testing.T) {
	t.Parallel()
	runStaffStages(t, newFixture(t, memoryStore))
}

func TestPostgresStaffStages(t *testing.T) {
	f, _ := postgresFixture(t)
	runStaffStages(t, f)
}

// The Competition's staff run its Stages as they run the rest of it. By a rule
// they advance themselves too, since somebody else wrote their score; by name
// they do not.
func runStaffStages(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	people := &club{}
	s := f.withClub(people).several(t, "Ada", "Bora")
	staff := s.member(t, people, "Görevli", "Kişi")
	s.assign(t, s.id, staff)
	added, err := s.svc.AddEntrants(ctx, agcLeader, s.id, []uuid.UUID{s.owned(t, staff).ID})
	if err != nil {
		t.Fatal(err)
	}
	s.entrants["Görevli"] = added[0].ID
	s.score(t, s.first, "Görevli 30, Ada 20, Bora 10")

	in := competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: s.ids("Ada", "Görevli"), Reason: "Finale kalanlar"}
	_, err = s.svc.Advance(ctx, staff, s.id, s.first, in)
	wantErr(t, "themselves by name", err, competition.ErrOwnEntrant)
	in = top(2)
	in.Reason = "İlk 2"
	made, err := s.svc.Advance(ctx, staff, s.id, s.first, in)
	if err != nil || s.named(made.EntrantIDs) != "Görevli Ada" || made.Basis != string(authz.BasisStaff) {
		t.Fatalf("by the rule: %s by %q, %v", s.named(made.EntrantIDs), made.Basis, err)
	}
	if _, err := s.svc.RevokeAdvancement(ctx, staff, s.id, made.ID, "Yanlış sayı"); err != nil {
		t.Fatal(err)
	}
	c, err := s.svc.AddStage(ctx, staff, s.id, competition.AddStageInput{Name: "Süper final"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.SetComposite(ctx, staff, s.id, competition.CompositeInput{Composite: places(3, 1), Reason: "Dereceyle"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.ArchiveStage(ctx, staff, s.id, c.Stages[2].ID, "Gerek kalmadı"); err != nil {
		t.Fatal(err)
	}
	history, err := s.svc.History(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range history {
		if e.ActorName == "Görevli Kişi" {
			kinds = append(kinds, string(e.Kind)+" "+e.Basis)
		}
	}
	slices.Sort(kinds)
	if want := []string{"advancement_revoked staff", "stage_added staff", "stage_advanced staff", "stage_archived staff", "updated staff"}; !slices.Equal(kinds, want) {
		t.Errorf("the history has %q", kinds)
	}
	if err := s.svc.RevokeStaff(ctx, agcLeader, s.id, uuid.MustParse(staff.ID)); err != nil {
		t.Fatal(err)
	}
	_, err = s.svc.Advance(ctx, staff, s.id, s.first, in)
	wantErr(t, "taken off the staff", err, competition.ErrForbidden)
}
