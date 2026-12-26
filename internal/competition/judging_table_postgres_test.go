package competition_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition"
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
	if _, err := j.svc.Adjust(ctx, agcLeader, j.id, competition.AdjustmentInput{EntrantID: j.entrants["Ada"], Kind: competition.AdjustmentBonus, Points: new(pts(1)), Reason: "Ek"}); err != nil {
		t.Fatal(err)
	}
	other := j.person(t, "Grace")
	j.assigned(t, other)
	last := j.mine(t, j.people["Ada"]).Submissions[0]
	j.gives(t, other, last, j.card(4, 4, ""))
	j.publish(t, j.id, "")
	// Nobody scores any more, so nothing is kept from them.
	j.assigned(t, agcLeader)
	open("published", true)
}
