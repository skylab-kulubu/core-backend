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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// alone leaves the judged Stage the only one: its table is the result.
func (j jury) alone(t *testing.T) {
	t.Helper()
	if _, err := j.svc.ArchiveStage(t.Context(), agcLeader, j.id, j.final, "Tek aşama"); err != nil {
		t.Fatal(err)
	}
}

func (j jury) progress(t *testing.T) []string {
	t.Helper()
	progress, err := j.judging.Progress(t.Context(), agcLeader, j.id, j.first)
	if err != nil {
		t.Fatal(err)
	}
	name := map[uuid.UUID]string{}
	for _, judge := range progress.Judges {
		name[judge.ID] = judge.Name
	}
	out := []string{}
	for _, sub := range progress.Submissions {
		for _, state := range sub.Judges {
			row := j.named([]uuid.UUID{sub.EntrantID}) + " " + name[state.JudgeID] + " " + state.State
			if state.Given != nil {
				row += " " + state.Given.Comment
			}
			out = append(out, row)
		}
	}
	return out
}

// counted is the database through a pool that counts what is sent to it.
func (j jury) counted(t *testing.T) (*pgxpool.Pool, *countedReads) {
	t.Helper()
	reads := new(countedReads)
	config := j.pool.Config()
	config.ConnConfig.Tracer = reads
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, reads
}

// inTheFinal has judges score the final too; what it returns puts Entrants in it.
func (j jury) inTheFinal(t *testing.T) func(names ...string) competition.Advancement {
	t.Helper()
	j.score(t, j.final, `{"preset":"devpost"}`)
	j.set(t, j.final, openSettings())
	return func(names ...string) competition.Advancement {
		t.Helper()
		return j.advance(t, j.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: j.ids(names...)})
	}
}

// scoredInTheFinal has a judge score what each hands in for it.
func (j jury) scoredInTheFinal(t *testing.T, names ...string) {
	t.Helper()
	item, err := j.svc.CreateItem(t.Context(), agcLeader, j.id, j.final, competition.ItemInput{Key: new("sunum"), Name: new("sunum"), Reason: "Kriter"})
	if err != nil {
		t.Fatal(err)
	}
	grace := j.person(t, "Grace")
	j.assigned(t, grace, j.final)
	for _, name := range names {
		sub, _, err := j.subs.Submit(t.Context(), j.people[name], j.id, j.final, link("https://example.com/"+name))
		if err != nil {
			t.Fatal(err)
		}
		j.gives(t, grace, sub, competition.JudgeCardInput{Scores: []competition.JudgePointsInput{{ItemID: item.ID, Points: new(pts(4))}}})
	}
}

// finalists are the ones whose submission the final's progress has.
func (j jury) finalists(t *testing.T) string {
	t.Helper()
	progress, err := j.judging.Progress(t.Context(), agcLeader, j.id, j.final)
	if err != nil {
		t.Fatal(err)
	}
	of := []uuid.UUID{}
	for _, sub := range progress.Submissions {
		of = append(of, sub.EntrantID)
	}
	return j.named(of)
}

// What counts is what the judges gave the last version, whoever they are now,
// but nobody's for their own Entrant; and what is published stays.
func TestPostgresJudgedResult(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	j.alone(t)
	j.score(t, j.first, `{"preset":"weighted","minJudges":2}`)
	ctx := t.Context()
	grace, linus, ada := j.person(t, "Grace"), j.person(t, "Linus"), j.people["Ada"]
	j.assigned(t, grace)
	second, own := j.assigned(t, linus), j.assigned(t, ada)
	adas, bobs := j.sent(t, ada, link("https://example.com/a")), j.sent(t, j.people["Bob"], link("https://example.com/b"))
	table := func(what, want string) {
		t.Helper()
		if got := j.table(t, j.first); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	table("nobody scored", "- Ada, - Bob")
	j.gives(t, grace, adas, j.card(4, 8, ""))
	j.gives(t, linus, adas, j.card(2, 10, ""))
	j.gives(t, grace, bobs, j.card(5, 4, "Tam"))
	table("scored", "1 Bob 19, 2 Ada 18")
	if _, err := j.pool.Exec(ctx, `INSERT INTO competition_judge_scores (id, judge_id, version_id, scores, recorded_at)
		VALUES ($1, $2, $3, jsonb_build_object($4::text, 5000, $5::text, 10000), now())`, uuid.New(), own.ID, adas.ID, j.design.ID.String(), j.code.ID.String()); err != nil {
		t.Fatal(err)
	}
	table("with her own", "1 Bob 19, 2 Ada 18")
	if err := j.judging.Revoke(ctx, agcLeader, j.id, second.ID); err != nil {
		t.Fatal(err)
	}
	table("without the second judge", "1 Bob 19, 2 Ada 18")
	if got, want := j.progress(t), []string{"Ada Grace Jüri scored", "Ada Ada Işık own_entrant", "Ada Linus Jüri scored",
		"Bob Grace Jüri scored", "Bob Ada Işık pending"}; !slices.Equal(got, want) {
		t.Errorf("progress %q, want %q", got, want)
	}

	again := j.sent(t, ada, link("https://example.com/a2"))
	table("another version", "1 Bob 19, - Ada")
	seen := j.preview(t, j.id)
	j.gives(t, grace, again, j.card(4, 8, ""))
	table("scored again", "1 Ada 20, 2 Bob 19")
	if _, err := j.svc.PublishResult(ctx, agcLeader, j.id, competition.PublishInput{BasedOn: seen.BasedOn}); !errors.Is(err, competition.ErrResultChanged) {
		t.Fatalf("published what was not previewed: %v", err)
	}
	if got := codes(j.preview(t, j.id))[competition.WarningPartiallyJudged]; len(got) != 2 {
		t.Errorf("partially judged %q, want both", j.named(got))
	}
	published := j.publish(t, j.id, "")
	if len(published.Rows) != 2 || published.Rows[0].Score != pts(20) || !published.Rows[0].PartiallyJudged || *published.Rows[0].Items[0].Judges != 1 {
		t.Fatalf("published %+v", published.Rows)
	}

	// The judges are done, and a version handed in now changes nothing.
	if _, err := j.judging.Score(ctx, grace, bobs.ID, j.card(1, 1, "")); !errors.Is(err, competition.ErrResultPublished) {
		t.Errorf("a score after the result: %v", err)
	}
	if err := j.judging.Recuse(ctx, grace, bobs.ID); !errors.Is(err, competition.ErrResultPublished) {
		t.Errorf("a recusal after it: %v", err)
	}
	bob := j.entrants["Bob"]
	j.sent(t, agcLeader, competition.SubmissionInput{EntrantID: &bob, Links: []string{"https://example.com/b2"}})
	table("a version after the result", "1 Ada 20, 2 Bob 19")
	if now := j.result(t, j.id, 1); now.Rows[0].Score != pts(20) || now.Rows[1].Score != pts(19) || now.Rows[1].EntrantID != bob {
		t.Errorf("published, read again: %+v", now.Rows)
	}
	if preview := j.preview(t, j.id); !preview.NothingToPublish {
		t.Errorf("something to publish: %+v", preview.Rows)
	}
	if got, want := j.progress(t), []string{"Bob Grace Jüri scored Tam", "Bob Ada Işık pending", "Ada Grace Jüri scored ", "Ada Ada Işık own_entrant"}; !slices.Equal(got, want) {
		t.Errorf("progress after the result %q, want %q", got, want)
	}
	if _, err := j.judging.Progress(ctx, agcLeader, j.id, j.final); !errors.Is(err, competition.ErrStageNotFound) {
		t.Errorf("progress of a Stage that is gone: %v", err)
	}
	if _, err := j.judging.Progress(ctx, grace, j.id, j.first); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("progress for a judge: %v", err)
	}
}

// The only organizer may judge too. The table is theirs once their queue is
// done, and nobody has to finish it for the result to be published: they can
// leave the judges.
func TestPostgresTheOnlyOrganizerJudges(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	j.alone(t)
	ctx := t.Context()
	me := j.assigned(t, agcLeader)
	open := func(what string, want bool) {
		t.Helper()
		_, table := j.svc.Leaderboard(ctx, agcLeader, j.id)
		_, preview := j.svc.PreviewResult(ctx, agcLeader, j.id)
		for name, err := range map[string]error{"table": table, "preview": preview} {
			if want && err != nil || !want && !errors.Is(err, competition.ErrJudgesHere) {
				t.Errorf("%s: %s %v, want open: %t", what, name, err, want)
			}
		}
	}
	open("nothing handed in", true)
	adas := j.sent(t, j.people["Ada"], link("https://example.com/a"))
	open("one to score", false)
	j.gives(t, agcLeader, adas, j.card(4, 4, ""))
	open("scored", true)
	j.gives(t, agcLeader, adas, j.card(5, 4, ""))
	open("changed", true)
	if got := j.told(t); !slices.Equal(got, []string{"judge_assigned Org leader", "judge_rescored Org judge"}) {
		t.Errorf("history %q", got)
	}
	bobs := j.sent(t, j.people["Bob"], link("https://example.com/b"))
	open("another one handed in", false)
	if err := j.judging.Recuse(ctx, agcLeader, bobs.ID); err != nil {
		t.Fatal(err)
	}
	open("recused from it", true)
	j.sent(t, j.people["Ada"], link("https://example.com/a2"))
	open("a new version", false)
	if err := j.judging.Revoke(ctx, agcLeader, j.id, me.ID); err != nil {
		t.Fatal(err)
	}
	open("no judge any more", true)
	other := j.person(t, "Grace")
	j.assigned(t, other)
	last := j.mine(t, j.people["Ada"]).Submissions[0]
	j.gives(t, other, last, j.card(4, 4, ""))
	j.publish(t, j.id, "")
	// Nobody scores any more, so nothing is kept from them.
	j.assigned(t, agcLeader)
	open("published", true)
}

// decide is what an organizer decides on the submission.
func (j jury) decide(t *testing.T, sub competition.StageSubmission, status string) {
	t.Helper()
	if _, err := j.subs.SetStatus(t.Context(), agcLeader, j.id, j.first, sub.ID, competition.SubmissionStatusInput{Status: status, Reason: "Karar"}); err != nil {
		t.Fatalf("%s: %v", status, err)
	}
}

func (j jury) wantTable(t *testing.T, what, want string) {
	t.Helper()
	if got := j.table(t, j.first); got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// What an organizer took out is neither in a judge's queue, nor in how far the
// judges are, nor in the scores, the other Entrants' normalized ones included,
// and counts again once it is back. What was published stays what it is,
// whatever is decided afterwards.
func TestPostgresWhatIsTakenOutIsNotScored(t *testing.T) {
	j := newJury(t, "Ada", "Bob", "Cem")
	j.alone(t)
	j.score(t, j.first, `{"preset":"weighted","normalization":"minmax"}`)
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	subs := map[string]competition.StageSubmission{}
	for i, name := range []string{"Ada", "Bob", "Cem"} {
		subs[name] = j.sent(t, j.people[name], link("https://example.com/"+name))
		j.gives(t, grace, subs[name], j.card(float64(1+2*i), float64(4+i), "Not"))
	}
	const all = "1 Cem 4, 2 Bob 2, 3 Ada 0"
	j.wantTable(t, "all three", all)
	for _, status := range []string{competition.SubmissionRejected, competition.SubmissionHidden, competition.SubmissionDisqualified} {
		j.decide(t, subs["Cem"], status)
		// Bob is the highest of who is left.
		j.wantTable(t, status, "1 Bob 4, 2 Ada 0, - Cem")
		if got := j.queue(t, grace); !slices.Equal(got, []string{"Ada✓", "Bob✓"}) {
			t.Errorf("%s: queue %v", status, got)
		}
		if got := j.progress(t); !slices.Equal(got, []string{"Ada Grace Jüri scored", "Bob Grace Jüri scored"}) {
			t.Errorf("%s: progress %q", status, got)
		}
		j.decide(t, subs["Cem"], competition.SubmissionPending)
		j.wantTable(t, "back from "+status, all)
	}
	if got := j.rows(t, `s.revoked_at IS NULL AND s.comment = 'Not'`); got != 3 {
		t.Errorf("%d of the judge's three scores kept", got)
	}
	j.decide(t, subs["Cem"], competition.SubmissionRejected)
	const left = "1 Bob 4, 2 Ada 0, - Cem"
	// Out is out from the first decision on, whatever is decided about it
	// after that but to take it back.
	rejected := time.Now()
	time.Sleep(time.Millisecond)
	if _, err := j.subs.SetStatus(t.Context(), agcLeader, j.id, j.first, subs["Cem"].ID, competition.SubmissionStatusInput{Status: competition.SubmissionRejected, Reason: "Kural 4"}); err != nil {
		t.Fatal(err)
	}
	j.decide(t, subs["Cem"], competition.SubmissionHidden)
	then, err := j.svc.LeaderboardAt(t.Context(), agcLeader, j.id, &j.first, &rejected)
	if err != nil || then.Rows[0].EntrantID != j.entrants["Bob"] || then.Rows[2].Score != nil {
		t.Errorf("between two decisions: %+v, %v", then.Rows, err)
	}
	j.publish(t, j.id, "")
	j.wantTable(t, "published", left)
	j.decide(t, subs["Cem"], competition.SubmissionAccepted)
	j.decide(t, subs["Bob"], competition.SubmissionDisqualified)
	j.wantTable(t, "decided after the result", left)
	if preview := j.preview(t, j.id); !preview.NothingToPublish || len(preview.Rows) != 2 {
		t.Errorf("something to publish: %+v", preview)
	}
	if now := j.result(t, j.id, 1); len(now.Rows) != 2 || now.Rows[0].EntrantID != j.entrants["Bob"] || now.Rows[0].Score != pts(4) {
		t.Errorf("published, read again: %+v", now.Rows)
	}
}

// An organizer leaves out what a judge they took off gave: nobody's average or
// normalization has it, and nothing is deleted. It is theirs to take back until
// the first result, in the history, and no new assignment does it.
func TestPostgresAJudgesScoresAreLeftOut(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	j.alone(t)
	j.score(t, j.first, `{"preset":"weighted"}`)
	ctx := t.Context()
	grace, can := j.person(t, "Grace"), j.person(t, "Can")
	j.assigned(t, grace)
	off := j.assigned(t, can)
	for i, name := range []string{"Ada", "Bob"} {
		sub := j.sent(t, j.people[name], link("https://example.com/"+name))
		j.gives(t, grace, sub, j.card(float64(4+i), 4, ""))
		j.gives(t, can, sub, j.card(1, 0, ""))
	}
	exclude := func(p authz.Principal, id uuid.UUID, out bool) error {
		reason := ""
		if out {
			reason = " Herkese 1 verdi "
		}
		return j.judging.ExcludeScores(ctx, p, j.id, id, out, reason)
	}
	set := func(out bool) {
		t.Helper()
		if err := exclude(agcLeader, off.ID, out); err != nil {
			t.Fatal(err)
		}
	}
	with, without := "1 Bob 11, 2 Ada 9.5", "1 Bob 19, 2 Ada 16"
	j.wantTable(t, "both judges", with)
	wantErr(t, "of one who still judges", exclude(agcLeader, off.ID, true), competition.ErrJudgeStillAssigned)
	if err := j.judging.Revoke(ctx, agcLeader, j.id, off.ID); err != nil {
		t.Fatal(err)
	}
	j.wantTable(t, "taken off", with)
	seen := j.preview(t, j.id)
	wantErr(t, "without a reason", j.judging.ExcludeScores(ctx, agcLeader, j.id, off.ID, true, " "), competition.ErrReasonRequired)
	wantErr(t, "with a long one", j.judging.ExcludeScores(ctx, agcLeader, j.id, off.ID, true, strings.Repeat("ş", competition.MaxReasonRunes+1)), competition.ErrReasonTooLong)
	set(true)
	set(true)
	j.wantTable(t, "left out", without)
	if _, err := j.svc.PublishResult(ctx, agcLeader, j.id, competition.PublishInput{BasedOn: seen.BasedOn}); !errors.Is(err, competition.ErrResultChanged) {
		t.Errorf("published what was not previewed: %v", err)
	}
	if got := j.list(t); len(got) != 2 || got[0].ScoresExcludedAt != nil || got[1].ID != off.ID || got[1].ScoresExcludedAt == nil {
		t.Errorf("the judges: %+v", got)
	}
	if got := j.progress(t); !slices.Contains(got, "Bob Can Jüri scored") {
		t.Errorf("progress %q", got)
	}
	if again := j.assigned(t, can); again.ID != off.ID || again.ScoresExcludedAt == nil {
		t.Errorf("assigned again: %+v", again)
	}
	j.wantTable(t, "assigned again", without)
	set(false)
	j.wantTable(t, "taken back in", with)
	if err := j.judging.Revoke(ctx, agcLeader, j.id, off.ID); err != nil {
		t.Fatal(err)
	}
	set(true)

	wantErr(t, "nobody's", exclude(agcLeader, uuid.New(), true), competition.ErrJudgeNotFound)
	wantErr(t, "by a judge", exclude(grace, off.ID, true), competition.ErrForbidden)
	wantErr(t, "by one who competes", exclude(authz.Principal{ID: j.people["Ada"].ID, Groups: agcLeader.Groups}, off.ID, false), competition.ErrCompetesHere)
	if got, want := j.told(t), []string{"judge_assigned Grace Jüri leader", "judge_assigned Can Jüri leader", "judge_revoked Can Jüri leader",
		"judge_scores_excluded Can Jüri leader", "judge_assigned Can Jüri leader", "judge_scores_restored Can Jüri leader",
		"judge_revoked Can Jüri leader", "judge_scores_excluded Can Jüri leader"}; !slices.Equal(got, want) {
		t.Errorf("history %q, want %q", got, want)
	}
	events, err := j.svc.History(ctx, agcLeader, j.id)
	if err != nil || events[0].Data.Reason != "Herkese 1 verdi" {
		t.Errorf("the reason %+v, %v", events[0], err)
	}
	if got := j.rows(t, `s.revoked_at IS NULL`); got != 4 {
		t.Errorf("%d scores kept, want all 4", got)
	}
	j.publish(t, j.id, "")
	wantErr(t, "after the result", exclude(agcLeader, off.ID, false), competition.ErrResultPublished)
	j.wantTable(t, "published", without)
}

// The list of judges does not tell an organizer who competes what the history
// does not: that a judge's scores were left out. Nor does the answer to
// assigning one again.
func TestPostgresWhoCompetesIsNotToldOfScoresLeftOut(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	grace, can := j.person(t, "Grace"), j.person(t, "Can")
	j.assigned(t, grace)
	off := j.assigned(t, can)
	j.gives(t, can, j.sent(t, j.people["Bob"], link("https://example.com/Bob")), j.card(1, 0, ""))
	if err := j.judging.Revoke(ctx, agcLeader, j.id, off.ID); err != nil {
		t.Fatal(err)
	}
	if err := j.judging.ExcludeScores(ctx, agcLeader, j.id, off.ID, true, "Herkese 1 verdi"); err != nil {
		t.Fatal(err)
	}
	ada := authz.Principal{ID: j.people["Ada"].ID, Groups: agcLeader.Groups}
	reads := func(what string, p authz.Principal, told bool) {
		t.Helper()
		judges, err := j.judging.Judges(ctx, p, j.id)
		if err != nil || len(judges) != 2 || judges[1].ID != off.ID || judges[1].RevokedAt == nil {
			t.Fatalf("%s: %+v, %v", what, judges, err)
		}
		if got := judges[1].ScoresExcludedAt != nil; got != told {
			t.Errorf("%s: told %t, want %t", what, got, told)
		}
	}
	reads("one who does not compete", agcLeader, true)
	reads("one who competes", ada, false)
	again, err := j.judging.Assign(ctx, ada, j.id, competition.JudgeInput{UserID: *off.UserID})
	if err != nil || again.ID != off.ID || again.ScoresExcludedAt != nil {
		t.Errorf("assigned by one who competes: %+v, %v", again, err)
	}
	if err := j.judging.Revoke(ctx, ada, j.id, off.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := j.svc.Withdraw(ctx, ykMember, j.id, j.entrants["Ada"], "Gelemiyor"); err != nil {
		t.Fatal(err)
	}
	reads("one who competed", ada, true)
}

// A Competition without a judge's score, as every one scored by hand, costs no
// read of what the organizers decided.
func TestPostgresNoScoresNoDecisions(t *testing.T) {
	j := newJury(t, "Ada")
	counted, sent := j.counted(t)
	reads := func() int64 {
		t.Helper()
		before := sent.Load()
		if _, err := competition.NewPostgresStore(counted).JudgedScores(t.Context(), j.id); err != nil {
			t.Fatal(err)
		}
		return sent.Load() - before
	}
	if got := reads(); got != 1 {
		t.Errorf("%d reads without a score, want 1", got)
	}
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	j.gives(t, grace, j.sent(t, j.people["Ada"], link("https://example.com/Ada")), j.card(4, 4, ""))
	if got := reads(); got != 2 {
		t.Errorf("%d reads with one, want 2", got)
	}
}

// Whoever gets the Competition second is told of the other's write: a judge
// that the result is out, whoever publishes that a score came in, and that a
// judge's scores were left out.
func TestPostgresJudgingRacesThePublication(t *testing.T) {
	j := newJury(t, "Ada")
	j.alone(t)
	grace := j.person(t, "Grace")
	judge := j.assigned(t, grace)
	adas := j.sent(t, j.people["Ada"], link("https://example.com/a"))
	j.gives(t, grace, adas, j.card(4, 4, ""))
	seen := j.preview(t, j.id)
	race := func(what, hold, change string, write func(ctx context.Context) error, want error) {
		t.Helper()
		var got error
		waited(t, j.pool, j.id, hold, change, func() error { got = write(context.Background()); return nil })
		wantErr(t, what, got, want)
	}
	publish := func(ctx context.Context) error {
		_, err := j.svc.PublishResult(ctx, agcLeader, j.id, competition.PublishInput{BasedOn: seen.BasedOn})
		return err
	}
	const judging = `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`
	race("a publication while a score is changed", judging, `UPDATE competition_judge_scores SET revoked_at = clock_timestamp()
		WHERE judge_id IN (SELECT id FROM competition_judges WHERE competition_id = $1)`, publish, competition.ErrResultChanged)
	j.gives(t, grace, adas, j.card(5, 5, ""))
	seen = j.preview(t, j.id)
	race("a publication while a judge's scores are left out", judging, `UPDATE competition_judges SET scores_excluded_at = clock_timestamp() WHERE competition_id = $1`,
		publish, competition.ErrResultChanged)
	const published = `INSERT INTO competition_results (id, competition_id, version, stage_id, strategy, actor_basis, standings_hash)
		SELECT gen_random_uuid(), competition_id, 1, id, strategy, 'leader', repeat('0', 64) FROM competition_stages WHERE competition_id = $1 AND archived_at IS NULL`
	race("a score while the result is published", holdCompetition, published, func(ctx context.Context) error {
		_, err := j.judging.Score(ctx, grace, adas.ID, j.card(1, 1, ""))
		return err
	}, competition.ErrResultPublished)
	if got := j.rows(t, `s.revoked_at IS NULL AND s.scores->>'`+j.code.ID.String()+`' = '5000'`); got != 1 {
		t.Errorf("the score before it: %d", got)
	}
	race("scores left out, held up", holdCompetition, "", func(ctx context.Context) error {
		return j.judging.ExcludeScores(ctx, agcLeader, j.id, judge.ID, false, "")
	}, competition.ErrResultPublished)
}

// Before the Competition runs, another way of scoring asks for a reason once a
// judge gave something that counts.
func TestPostgresARescoreOfWhatJudgesGave(t *testing.T) {
	j := newJury(t, "Ada")
	j.alone(t)
	ctx := t.Context()
	if _, err := j.pool.Exec(ctx, `UPDATE competitions SET status = 'open' WHERE id = $1`, j.id); err != nil {
		t.Fatal(err)
	}
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	first := func(position int) error {
		_, err := j.svc.UpdateItem(ctx, agcLeader, j.id, j.first, j.code.ID, competition.ItemInput{Position: &position})
		return err
	}
	if err := first(1); err != nil {
		t.Errorf("before any score: %v", err)
	}
	adas := j.sent(t, j.people["Ada"], link("https://example.com/a"))
	j.gives(t, grace, adas, j.card(4, 4, ""))
	wantErr(t, "another order", first(2), competition.ErrReasonRequired)
	_, err := j.svc.UpdateStage(ctx, agcLeader, j.id, j.first, competition.StageInput{Config: json.RawMessage(`{"preset":"weighted","normalization":"zscore"}`)})
	wantErr(t, "another normalization", err, competition.ErrReasonRequired)
	if err := j.judging.Recuse(ctx, grace, adas.ID); err != nil {
		t.Fatal(err)
	}
	if err := first(2); err != nil {
		t.Errorf("with nothing that counts: %v", err)
	}
}

// A Competition that adds up z-scores by the highest, saved before that was
// refused, is read and published as before. Nothing about its scoring is saved
// until the rule is another one.
func TestPostgresAnOldSumOfZScoresIsRead(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	j.score(t, j.first, `{"preset":"weighted","normalization":"zscore"}`)
	if _, err := j.rule(t, weighted(scoring.NormalizeMinMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := j.pool.Exec(ctx, `UPDATE competitions SET composite = jsonb_set(composite, '{normalization}', '"max"') WHERE id = $1`, j.id); err != nil {
		t.Fatal(err)
	}
	grace := j.person(t, "Grace")
	j.assigned(t, grace, j.first)
	j.gives(t, grace, j.sent(t, j.people["Ada"], link("https://example.com/a")), j.card(8, 8, ""))
	j.gives(t, grace, j.sent(t, j.people["Bob"], link("https://example.com/b")), j.card(4, 4, ""))
	j.advance(t, j.first, competition.AdvanceInput{Rule: competition.AdvanceManual, EntrantIDs: j.ids("Ada", "Bob")})

	wantSeen(t, "the old sum", resultRows(j.preview(t, j.id).Rows), "1 Ada 50 (50+0), 2 Bob 0 (0+0)")
	if got := j.get(t, j.id).Composite; got == nil || got.Normalization != scoring.NormalizeMax {
		t.Errorf("the rule as it is read: %+v", got)
	}
	if _, err := j.svc.UpdateStage(ctx, agcLeader, j.id, j.first, competition.StageInput{Name: new("Eleme")}); err != nil {
		t.Errorf("another name: %v", err)
	}
	stricter := func() error {
		_, err := j.svc.UpdateStage(ctx, agcLeader, j.id, j.first, competition.StageInput{Config: json.RawMessage(`{"preset":"weighted","normalization":"zscore","minJudges":2}`), Reason: "İki jüri"})
		return err
	}
	wantErr(t, "another setting under the old sum", stricter(), competition.ErrZScoresNeedMinMax)
	_, err := j.rule(t, weighted(scoring.NormalizeMax), 40, 60)
	wantErr(t, "the old sum again", err, competition.ErrZScoresNeedMinMax)
	if _, err := j.rule(t, weighted(scoring.NormalizeMinMax), 50, 50); err != nil {
		t.Fatal(err)
	}
	if err := stricter(); err != nil {
		t.Errorf("another setting by min and max: %v", err)
	}
}

// The erasure of a judge's account, or of whoever assigned them, and an
// organizer's write about the judge never wait for each other: both take the
// Competition before the judge's row.
func TestPostgresAnErasureAndAJudgeTakeTurns(t *testing.T) {
	const holdJudge = `SELECT 1 FROM competition_judges WHERE id = $1 FOR NO KEY UPDATE`
	for _, whose := range []string{"the judge", "who assigned them"} {
		for _, write := range []string{"taken off", "left out"} {
			for _, erasedFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s, erased first %t", whose, write, erasedFirst), func(t *testing.T) {
					j := newJury(t, "Ada")
					ctx := t.Context()
					grace := j.person(t, "Grace")
					judge := j.assigned(t, grace)
					do := func() error { return j.judging.Revoke(ctx, ykMember, j.id, judge.ID) }
					if write == "left out" {
						if err := j.judging.Revoke(ctx, agcLeader, j.id, judge.ID); err != nil {
							t.Fatal(err)
						}
						do = func() error { return j.judging.ExcludeScores(ctx, ykMember, j.id, judge.ID, true, "Rastgele") }
					}
					of := uuid.MustParse(agcLeader.ID)
					if whose == "the judge" {
						of = uuid.MustParse(grace.ID)
					}
					if _, err := j.users.RequestDeletion(ctx, of, nil); err != nil {
						t.Fatal(err)
					}
					erase := func() error {
						return user.NewPostgresStore(j.pool).AnonymizeAccount(ctx, of, time.Now().UTC(), nil)
					}
					var erased, wrote error
					if erasedFirst {
						erased, wrote = inTurn(t, j.pool, holdJudge, judge.ID, erase, do)
					} else {
						wrote, erased = inTurn(t, j.pool, holdJudge, judge.ID, do, erase)
					}
					var want error
					if erasedFirst && whose == "the judge" && write == "taken off" {
						want = competition.ErrJudgeNotFound // the erasure took them off
					}
					if erased != nil || !errors.Is(wrote, want) {
						t.Errorf("the erasure: %v, the write: %v, want %v", erased, wrote, want)
					}
				})
			}
		}
	}
}

// Once a result is published, how far the judges are is how far they were when
// it was: what they gave a submission that counted stays readable, whatever
// became of it or of its Entrant since.
func TestPostgresProgressKeepsWhatWasPublished(t *testing.T) {
	names := []string{"Ada", "Bob", "Cem", "Dora", "Ece", "Fuat"}
	j := newJury(t, names...)
	j.alone(t)
	ctx := t.Context()
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	subs := map[string]competition.StageSubmission{}
	for _, name := range names {
		subs[name] = j.sent(t, j.people[name], link("https://example.com/"+name))
		if name != "Fuat" {
			j.gives(t, grace, subs[name], j.card(4, 4, name))
		}
	}
	empty := func(name string) {
		t.Helper()
		if err := j.remove(agcLeader, subs[name]); err != nil {
			t.Fatal(err)
		}
	}
	leaves := func(name string) {
		t.Helper()
		if _, err := j.svc.Disqualify(ctx, agcLeader, j.id, j.entrants[name], "Kural"); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, want ...string) {
		t.Helper()
		if got := j.progress(t); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	// Nobody scores what is empty, and Fuat's nobody did.
	empty("Ada")
	empty("Fuat")
	j.decide(t, subs["Bob"], competition.SubmissionRejected)
	want("before the result", "Cem Grace Jüri scored", "Dora Grace Jüri scored", "Ece Grace Jüri scored")
	j.publish(t, j.id, "")
	published := []string{"Ada Grace Jüri scored ", "Cem Grace Jüri scored Cem", "Dora Grace Jüri scored Dora", "Ece Grace Jüri scored Ece"}
	want("published", published...)
	j.decide(t, subs["Bob"], competition.SubmissionAccepted)
	j.decide(t, subs["Cem"], competition.SubmissionDisqualified)
	leaves("Dora")
	empty("Ece")
	published[3] = "Ece Grace Jüri scored "
	want("after what came since", published...)
}

// A later result may have an Entrant the first one had not: one who was out then
// and is back. The progress has them, and still whoever counted in the first.
func TestPostgresProgressHasWhoCameBack(t *testing.T) {
	names := []string{"Ada", "Bob", "Cem"}
	j := newJury(t, names...)
	j.alone(t)
	ctx := t.Context()
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	for i, name := range names {
		j.gives(t, grace, j.sent(t, j.people[name], link("https://example.com/"+name)), j.card(5-float64(i), 4, name))
	}
	if _, err := j.svc.Disqualify(ctx, agcLeader, j.id, j.entrants["Ada"], "Kural"); err != nil {
		t.Fatal(err)
	}
	j.publish(t, j.id, "")
	if got, want := j.progress(t), []string{"Bob Grace Jüri scored Bob", "Cem Grace Jüri scored Cem"}; !slices.Equal(got, want) {
		t.Errorf("without Ada: %q, want %q", got, want)
	}
	if _, err := j.svc.Reinstate(ctx, agcLeader, j.id, j.entrants["Ada"], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.svc.Disqualify(ctx, agcLeader, j.id, j.entrants["Bob"], "Kural"); err != nil {
		t.Fatal(err)
	}
	j.wantTable(t, "the table now", "1 Ada 19, 2 Cem 13")
	j.publish(t, j.id, "İtiraz")
	if got, want := j.progress(t), []string{"Ada Grace Jüri scored Ada", "Bob Grace Jüri scored Bob", "Cem Grace Jüri scored Cem"}; !slices.Equal(got, want) {
		t.Errorf("with Ada again: %q, want %q", got, want)
	}
}

// It has whoever counted in any result: one who was out of the first, in the
// second, and is out again. That takes no more reads the more results there are.
func TestPostgresProgressHasEveryResult(t *testing.T) {
	names := []string{"Ada", "Dora"}
	j := newJury(t, names...)
	j.alone(t)
	ctx := t.Context()
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	for i, name := range names {
		j.gives(t, grace, j.sent(t, j.people[name], link("https://example.com/"+name)), j.card(5-float64(i), 4, name))
	}
	counted, sent := j.counted(t)
	reads := func() int64 {
		t.Helper()
		before := sent.Load()
		if _, err := competition.NewPostgresJudging(counted).Progress(ctx, j.id, j.first, uuid.New()); err != nil {
			t.Fatal(err)
		}
		return sent.Load() - before
	}
	if _, err := j.svc.Disqualify(ctx, agcLeader, j.id, j.entrants["Dora"], "Kural"); err != nil {
		t.Fatal(err)
	}
	j.publish(t, j.id, "")
	once := reads()
	if _, err := j.svc.Reinstate(ctx, agcLeader, j.id, j.entrants["Dora"], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	j.publish(t, j.id, "İtiraz")
	if _, err := j.svc.Withdraw(ctx, agcLeader, j.id, j.entrants["Dora"], "Çekildi"); err != nil {
		t.Fatal(err)
	}
	want := []string{"Ada Grace Jüri scored Ada", "Dora Grace Jüri scored Dora"}
	if got := j.progress(t); !slices.Equal(got, want) {
		t.Errorf("out again: %q, want %q", got, want)
	}
	j.publish(t, j.id, "Çekildi")
	if got := j.progress(t); !slices.Equal(got, want) {
		t.Errorf("out of the third result: %q, want %q", got, want)
	}
	if got := reads(); got != once {
		t.Errorf("%d reads with three results, %d with one", got, once)
	}
}

// Whoever counted at no moment is not in it: in the final but disqualified when
// the result was published, and put back when they were not in it any more.
func TestPostgresProgressHasNobodyWhoNeverCounted(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	in := j.inTheFinal(t)
	both := in("Ada", "Bob")
	j.scoredInTheFinal(t, "Ada", "Bob")
	if _, err := j.svc.Disqualify(ctx, agcLeader, j.id, j.entrants["Ada"], "Kural"); err != nil {
		t.Fatal(err)
	}
	j.publish(t, j.id, "")
	j.undo(t, both.ID)
	if _, err := j.svc.Reinstate(ctx, agcLeader, j.id, j.entrants["Ada"], "İtiraz"); err != nil {
		t.Fatal(err)
	}
	bob := in("Bob")
	if got := j.finalists(t); got != "Bob" {
		t.Errorf("the final has %q, want only Bob", got)
	}
	// In it again, she counts now.
	j.undo(t, bob.ID)
	in("Ada", "Bob")
	if got := j.finalists(t); got != "Ada Bob" {
		t.Errorf("with Ada again, the final has %q", got)
	}
}

// So it is with who is in a later Stage: whoever was when the first result was
// published, and whoever is now.
func TestPostgresProgressHasWhoAdvancedSince(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	in := j.inTheFinal(t)
	both := in("Ada", "Bob")
	j.scoredInTheFinal(t, "Ada", "Bob")
	j.undo(t, both.ID)
	ada := in("Ada")
	j.publish(t, j.id, "")
	j.undo(t, ada.ID)
	in("Bob")
	if got := j.finalists(t); got != "Ada Bob" {
		t.Errorf("the final has %q", got)
	}
}

// Whoever the judges' scores of a Stage are closed to reads who advanced by
// name, and neither whether others would now nor whether a tiebreak still
// holds: each says who is ahead. So it is for who advanced while judges scored
// the Stage, also when it is scored by hand since.
func TestPostgresNoOrderForWhomTheTableIsClosedTo(t *testing.T) {
	j := newJury(t, "Cem", "Ada", "Bob")
	ctx := t.Context()
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	for name, points := range map[string]float64{"Cem": 4, "Ada": 4, "Bob": 5} {
		j.gives(t, grace, j.sent(t, j.people[name], link("https://example.com/"+name)), j.card(points, 4, ""))
	}
	if _, err := j.svc.Adjust(ctx, ykMember, j.id, competition.AdjustmentInput{StageID: &j.first, EntrantID: j.entrants["Cem"], Kind: competition.AdjustmentTiebreak, Reason: "Kura"}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.svc.Advance(ctx, ykMember, j.id, j.first, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(3), Reason: "İlk üç"}); err != nil {
		t.Fatal(err)
	}
	reads := func(what string, p authz.Principal, order string, outdated, lapsed bool) {
		t.Helper()
		advanced, err := j.svc.Advancements(ctx, p, j.id)
		if err != nil || len(advanced) != 1 {
			t.Fatalf("%s: %+v, %v", what, advanced, err)
		}
		if got := j.named(advanced[0].EntrantIDs); got != order || (advanced[0].Outdated != nil) != outdated {
			t.Errorf("%s: %s, outdated told: %t", what, got, advanced[0].Outdated != nil)
		}
		adjusted, err := j.svc.Adjustments(ctx, p, j.id)
		if err != nil || len(adjusted) != 1 || (adjusted[0].Lapsed != nil) != lapsed {
			t.Errorf("%s: %+v, %v", what, adjusted, err)
		}
	}
	ada := authz.Principal{ID: j.people["Ada"].ID, Groups: agcLeader.Groups}
	reads("one who neither competes nor judges", agcLeader, "Bob Cem Ada", true, true)
	reads("one who competes", ada, "Ada Bob Cem", false, false)
	me := j.assigned(t, agcLeader)
	reads("one with submissions to score", agcLeader, "Ada Bob Cem", false, false)
	if err := j.judging.Revoke(ctx, ykMember, j.id, me.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := j.svc.UpdateStage(ctx, ada, j.id, j.first, competition.StageInput{Strategy: new("manual"), Reason: "Elle"}); err != nil {
		t.Fatal(err)
	}
	reads("scored by hand since", ada, "Ada Bob Cem", false, true)
	reads("by hand, for one who does not compete", ykMember, "Bob Cem Ada", true, true)
}
