package competition_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// card is a judge's points on the two criteria.
func (j jury) card(design, code float64, comment string) competition.JudgeCardInput {
	return competition.JudgeCardInput{Comment: comment,
		Scores: []competition.JudgePointsInput{{ItemID: j.design.ID, Points: new(pts(design))}, {ItemID: j.code.ID, Points: new(pts(code))}}}
}

func (j jury) gives(t *testing.T, p authz.Principal, sub competition.StageSubmission, in competition.JudgeCardInput) competition.JudgeCard {
	t.Helper()
	card, err := j.judging.Score(t.Context(), p, sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	return card
}

// queue are the judge's submissions of the Competition, by their Entrant: a
// scored one with a tick.
func (j jury) queue(t *testing.T, p authz.Principal) []string {
	t.Helper()
	queue, err := j.judging.Queue(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, c := range queue {
		for _, st := range c.Stages {
			for _, sub := range st.Submissions {
				name := j.named([]uuid.UUID{sub.EntrantID})
				if sub.Scored {
					name += "✓"
				}
				out = append(out, name)
			}
		}
	}
	return out
}

func (j jury) rows(t *testing.T, where string) (n int) {
	t.Helper()
	if err := j.pool.QueryRow(t.Context(), `SELECT count(*) FROM competition_judge_scores s WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgresAJudgeScoresTheLastVersion(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	grace := j.person(t, "Grace")
	if now, err := j.judging.JudgesNow(ctx, grace); err != nil || now {
		t.Fatalf("before anything: %t, %v", now, err)
	}
	j.assigned(t, grace)
	if now, err := j.judging.JudgesNow(ctx, grace); err != nil || !now {
		t.Fatalf("assigned: %t, %v", now, err)
	}
	file := j.upload(t, j.people["Ada"], "application/pdf", 1<<10)
	first := j.sent(t, j.people["Ada"], competition.SubmissionInput{Links: []string{"https://example.com/ada"}, Files: []uuid.UUID{file}})
	j.sent(t, j.people["Bob"], link("https://example.com/bob"))
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Ada", "Bob"}) {
		t.Fatalf("queue %q", got)
	}

	view, err := j.judging.Submission(ctx, grace, first.ID)
	if err != nil || view.Given != nil || view.Scored || view.EntrantName != "Ada Işık" || !slices.Equal(view.Links, first.Links) || len(view.Files) != 1 ||
		view.Competition.ID != j.id || view.Stage.ID != j.first || len(view.Stage.Criteria) != 2 || view.Stage.Criteria[0].Weight != pts(3) || view.Stage.Criteria[0].Max != pts(5) {
		t.Fatalf("Ada's: %+v, %v", view, err)
	}
	if _, err := j.judging.FileLink(ctx, grace, first.ID, file); err != nil {
		t.Fatal(err)
	}
	if want := "competition_submission " + grace.ID; !slices.Contains(j.links.asked, want) {
		t.Fatalf("asked for %q, want %q", j.links.asked, want)
	}
	if _, err := j.judging.FileLink(ctx, grace, first.ID, uuid.New()); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("another file: %v", err)
	}

	given := j.gives(t, grace, first, j.card(4, 7.5, "Temiz"))
	if view, err = j.judging.Submission(ctx, grace, first.ID); err != nil || view.Given == nil || !view.Scored || view.Given.Comment != "Temiz" ||
		!slices.Equal(view.Given.Scores, []competition.JudgePoints{{ItemID: j.design.ID, Points: pts(4)}, {ItemID: j.code.ID, Points: pts(7.5)}}) || !view.Given.RecordedAt.Equal(given.RecordedAt) {
		t.Fatalf("scored: %+v, %v", view.Given, err)
	}
	// The same again writes nothing, another comment only the card, and other
	// points the history too.
	if again := j.gives(t, grace, first, j.card(4, 7.5, "Temiz ")); !again.RecordedAt.Equal(given.RecordedAt) || j.rows(t, "true") != 1 {
		t.Fatalf("again: %+v, %d rows", again, j.rows(t, "true"))
	}
	j.gives(t, grace, first, j.card(4, 7.5, "Çok temiz"))
	if got := j.told(t); len(got) != 1 {
		t.Fatalf("a comment in the history: %q", got)
	}
	j.gives(t, grace, first, j.card(5, 7.5, "Çok temiz"))
	if got, want := j.told(t), []string{"judge_assigned Grace Jüri leader", "judge_rescored Grace Jüri judge"}; !slices.Equal(got, want) {
		t.Fatalf("history %q, want %q", got, want)
	}
	if live, kept := j.rows(t, "s.revoked_at IS NULL"), j.rows(t, "s.revoked_at IS NOT NULL AND s.comment = ''"); live != 1 || kept != 2 {
		t.Fatalf("%d live and %d kept rows", live, kept)
	}
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Ada✓", "Bob"}) {
		t.Fatalf("queue %q", got)
	}

	// Another version is scored again; the first keeps what it was given.
	second := j.sent(t, j.people["Ada"], link("https://example.com/ada2"))
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Bob", "Ada"}) {
		t.Fatalf("after another version %q", got)
	}
	if _, err := j.judging.Submission(ctx, grace, first.ID); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Fatalf("the first version: %v", err)
	}
	if _, err := j.judging.Score(ctx, grace, first.ID, j.card(1, 1, "")); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Fatalf("scored the first version: %v", err)
	}
	j.gives(t, grace, second, j.card(1, 1, ""))
	if live := j.rows(t, "s.revoked_at IS NULL"); live != 2 {
		t.Fatalf("%d live rows, want one a version", live)
	}

	// Nor what an organizer took out.
	if _, err := j.subs.SetStatus(ctx, agcLeader, j.id, j.first, second.ID, competition.SubmissionStatusInput{Status: competition.SubmissionRejected, Reason: "Açılmıyor"}); err != nil {
		t.Fatal(err)
	}
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Bob"}) {
		t.Fatalf("with a rejected one %q", got)
	}
	if _, err := j.judging.Score(ctx, grace, second.ID, j.card(1, 2, "")); !errors.Is(err, competition.ErrSubmissionChanged) {
		t.Fatalf("scored a rejected one: %v", err)
	}
}

// Who reaches a submission as a judge: nobody but its judges, and none of them
// sees what another gave.
func TestPostgresJudgingAccess(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	judge, finalist, removed, elsewhere := j.person(t, "Grace"), j.person(t, "Linus"), j.person(t, "Alan"), j.person(t, "Barbara")
	j.assigned(t, judge)
	j.assigned(t, finalist, j.final)
	if err := j.judging.Revoke(ctx, agcLeader, j.id, j.assigned(t, removed).ID); err != nil {
		t.Fatal(err)
	}
	other := j.create(t)
	if _, err := j.judging.Assign(ctx, agcLeader, other.ID, competition.JudgeInput{UserID: uuid.MustParse(elsewhere.ID)}); err != nil {
		t.Fatal(err)
	}
	// Ada judges too, all but her own.
	j.assigned(t, j.people["Ada"])
	file := j.upload(t, j.people["Ada"], "application/pdf", 1<<10)
	adas := j.sent(t, j.people["Ada"], competition.SubmissionInput{Files: []uuid.UUID{file}})
	bobs := j.sent(t, j.people["Bob"], link("https://example.com/bob"))
	j.gives(t, judge, adas, j.card(3, 3, "Gizli"))
	j.gives(t, judge, bobs, j.card(5, 5, "Gizli"))

	refused := func(name string, p authz.Principal, sub uuid.UUID, want error) {
		t.Helper()
		if _, err := j.judging.Submission(ctx, p, sub); !errors.Is(err, want) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, err := j.judging.Score(ctx, p, sub, j.card(1, 1, "")); !errors.Is(err, want) {
			t.Errorf("%s scores: %v", name, err)
		}
		if err := j.judging.Recuse(ctx, p, sub); !errors.Is(err, want) {
			t.Errorf("%s recuses: %v", name, err)
		}
		if _, err := j.judging.FileLink(ctx, p, sub, file); !errors.Is(err, want) {
			t.Errorf("%s opens a file: %v", name, err)
		}
	}
	for name, p := range map[string]authz.Principal{"a judge of another Stage": finalist, "one taken off": removed, "a judge of another Competition": elsewhere,
		"an organizer": agcLeader, "YK": ykMember, "the Entrant, who judges": j.people["Ada"], "another Entrant": j.people["Bob"], "somebody": {ID: uuid.NewString()}} {
		refused(name, p, adas.ID, competition.ErrNotFound)
		if name == "the Entrant, who judges" {
			continue
		}
		if got := j.queue(t, p); len(got) != 0 {
			t.Errorf("%s has %q", name, got)
		}
	}
	refused("a judge, of none", judge, uuid.New(), competition.ErrNotFound)
	refused("a service account", authz.Principal{ID: judge.ID, ServiceAccount: true}, adas.ID, competition.ErrForbidden)

	if got := j.queue(t, j.people["Ada"]); !slices.Equal(got, []string{"Bob"}) {
		t.Errorf("Ada's queue %q", got)
	}
	if view, err := j.judging.Submission(ctx, j.people["Ada"], bobs.ID); err != nil || view.Given != nil || view.Scored {
		t.Errorf("another judge's score: %+v, %v", view.Given, err)
	}
	if j.rows(t, "true") != 2 {
		t.Errorf("%d rows, want the judge's two", j.rows(t, "true"))
	}

	if _, err := j.svc.Cancel(ctx, agcLeader, j.id, "Katılım yok"); err != nil {
		t.Fatal(err)
	}
	refused("the judge of a cancelled one", judge, adas.ID, competition.ErrStatus)
	if got := j.queue(t, judge); len(got) != 0 {
		t.Errorf("a cancelled one's queue: %q", got)
	}
}

// Recusing is for good and for every version, and takes what was given along.
func TestPostgresAJudgeRecuses(t *testing.T) {
	j := newJury(t, "Ada", "Bob")
	ctx := t.Context()
	grace := j.person(t, "Grace")
	judge := j.assigned(t, grace)
	first := j.sent(t, j.people["Ada"], link("https://example.com/1"))
	j.gives(t, grace, first, j.card(5, 10, "Arkadaşım"))
	last := j.sent(t, j.people["Ada"], link("https://example.com/2"))
	j.gives(t, grace, last, j.card(5, 10, "Arkadaşım"))
	bobs := j.sent(t, j.people["Bob"], link("https://example.com/b"))
	j.gives(t, grace, bobs, j.card(2, 2, ""))
	// From the version they have open, though another one came.
	for range 2 {
		if err := j.judging.Recuse(ctx, grace, first.ID); err != nil {
			t.Fatal(err)
		}
	}
	if live, comments := j.rows(t, "s.revoked_at IS NULL"), j.rows(t, "s.comment <> ''"); live != 1 || comments != 0 {
		t.Fatalf("%d live rows and %d comments, want Bob's alone", live, comments)
	}
	if _, err := j.judging.Score(ctx, grace, last.ID, j.card(1, 1, "")); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("scored afterwards: %v", err)
	}
	if err := j.judging.Revoke(ctx, agcLeader, j.id, judge.ID); err != nil {
		t.Fatal(err)
	}
	j.assigned(t, grace)
	j.sent(t, j.people["Ada"], link("https://example.com/3"))
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Bob✓"}) {
		t.Fatalf("assigned again: %q", got)
	}
	if got := j.told(t); got[1] != "judge_recused Grace Jüri judge" || len(got) != 4 {
		t.Fatalf("history %q", got)
	}
}

// newPickers is a jury that picks the best two.
func newPickers(t *testing.T, names ...string) jury {
	t.Helper()
	j := newJury(t, names...)
	for _, item := range []competition.Item{j.design, j.code} {
		if _, err := j.svc.UpdateItem(t.Context(), agcLeader, j.id, j.first, item.ID, competition.ItemInput{Archived: new(true), Reason: "Seçme"}); err != nil {
			t.Fatal(err)
		}
	}
	j.score(t, j.first, `{"preset":"mlh-stack","picks":2}`)
	return j
}

// picks gives the submission the place, none for 0.
func (j jury) picks(p authz.Principal, sub competition.StageSubmission, place int) error {
	in := competition.JudgeCardInput{}
	if place > 0 {
		in.Pick = &place
	}
	_, err := j.judging.Score(context.Background(), p, sub.ID, in)
	return err
}

// Where the judges pick, each place goes to one Entrant.
func TestPostgresAJudgePicks(t *testing.T) {
	j := newPickers(t, "Ada", "Bob")
	ctx := t.Context()
	grace, linus := j.person(t, "Grace"), j.person(t, "Linus")
	j.assigned(t, grace)
	j.assigned(t, linus)
	adas, bobs := j.sent(t, j.people["Ada"], link("https://example.com/a")), j.sent(t, j.people["Bob"], link("https://example.com/b"))
	for i, step := range []struct {
		p     authz.Principal
		sub   competition.StageSubmission
		place int
		want  error
	}{
		{grace, adas, 1, nil},
		{linus, bobs, 1, nil},
		{grace, bobs, 1, competition.ErrPickTaken},
		{grace, bobs, 3, competition.ErrJudgePick},
		{grace, bobs, 0, nil},
		// Another way round: the first is given back before it goes on.
		{grace, adas, 0, nil},
		{grace, bobs, 1, nil},
		{grace, adas, 2, nil},
	} {
		if err := j.picks(step.p, step.sub, step.place); !errors.Is(err, step.want) {
			t.Fatalf("step %d: %v, want %v", i+1, err, step.want)
		}
	}
	queue, err := j.judging.Queue(ctx, grace)
	if err != nil {
		t.Fatal(err)
	}
	if st := queue[0].Stages[0]; st.Picks != 2 || len(st.Criteria) != 0 || st.Submissions[0].Pick != 2 || st.Submissions[1].Pick != 1 || !st.Submissions[0].Scored {
		t.Fatalf("queue %+v", st)
	}
}

// A place whose submission left the queue is free again, and once it went to
// another it is not the first's any more, whatever becomes of that one: no judge
// has two first places. The history says so.
func TestPostgresAPlaceGoesToOneSubmission(t *testing.T) {
	j := newPickers(t, "Ada", "Bob")
	ctx := t.Context()
	grace, linus := j.person(t, "Grace"), j.person(t, "Linus")
	j.assigned(t, grace)
	j.assigned(t, linus)
	adas, bobs := j.sent(t, j.people["Ada"], link("https://example.com/a")), j.sent(t, j.people["Bob"], link("https://example.com/b"))
	decide := func(status string) {
		t.Helper()
		if _, err := j.subs.SetStatus(ctx, agcLeader, j.id, j.first, bobs.ID, competition.SubmissionStatusInput{Status: status, Reason: "Karar"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []authz.Principal{grace, linus} {
		if err := j.picks(p, bobs, 1); err != nil {
			t.Fatal(err)
		}
	}
	decide(competition.SubmissionRejected)
	if err := j.picks(grace, adas, 1); err != nil {
		t.Fatal(err)
	}
	decide(competition.SubmissionAccepted)
	for _, c := range []struct {
		name string
		p    authz.Principal
		want [2]int
	}{{"Grace", grace, [2]int{1, 0}}, {"Linus", linus, [2]int{0, 1}}} {
		queue, err := j.judging.Queue(ctx, c.p)
		if err != nil {
			t.Fatal(err)
		}
		if subs := queue[0].Stages[0].Submissions; len(subs) != 2 || subs[0].Pick != c.want[0] || subs[1].Pick != c.want[1] {
			t.Errorf("%s has %+v", c.name, subs)
		}
	}
	if got := j.rows(t, `s.pick = 1 AND s.revoked_at IS NULL`); got != 2 {
		t.Errorf("%d first places of two judges", got)
	}
	if got := j.told(t); got[len(got)-1] != "judge_rescored Grace Jüri judge" {
		t.Errorf("history %q", got)
	}
}

// The place of a submission whose content was removed stays its own: it counts
// as ever, so it does not go to another unsaid. An organizer who takes the
// submission out frees it.
func TestPostgresAnEmptiedSubmissionKeepsItsPlace(t *testing.T) {
	j := newPickers(t, "Ada", "Bob")
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	adas, bobs := j.sent(t, j.people["Ada"], link("https://example.com/a")), j.sent(t, j.people["Bob"], link("https://example.com/b"))
	if err := j.picks(grace, adas, 1); err != nil {
		t.Fatal(err)
	}
	if err := j.remove(agcLeader, adas); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "its place for another", j.picks(grace, bobs, 1), competition.ErrPickTaken)
	if err := j.picks(grace, bobs, 2); err != nil {
		t.Errorf("another place: %v", err)
	}
	if got := j.rows(t, `s.pick = 1 AND s.revoked_at IS NULL`); got != 1 {
		t.Errorf("%d first places, want the emptied one's", got)
	}
	if _, err := j.subs.SetStatus(t.Context(), agcLeader, j.id, j.first, adas.ID, competition.SubmissionStatusInput{Status: competition.SubmissionRejected, Reason: "Karar"}); err != nil {
		t.Fatal(err)
	}
	if err := j.picks(grace, bobs, 1); err != nil {
		t.Errorf("once it is rejected: %v", err)
	}
}

// A judge who gives a score while the Entrant hands in again is told that there
// is another version, and has scored neither.
func TestPostgresAScoreThatRacedAVersion(t *testing.T) {
	j := newJury(t, "Ada")
	grace := j.person(t, "Grace")
	j.assigned(t, grace)
	first := j.sent(t, j.people["Ada"], link("https://example.com/1"))
	var scored error
	waited(t, j.pool, j.id, `SELECT 1 FROM competition_entrants WHERE competition_id = $1 FOR NO KEY UPDATE`,
		`INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, submitted_as, submitted_at)
			SELECT gen_random_uuid(), competition_id, stage_id, entrant_id, 2, '{https://example.com/2}', 'entrant', clock_timestamp()
			FROM competition_submission_versions WHERE competition_id = $1`, func() error {
			_, scored = j.judging.Score(context.Background(), grace, first.ID, j.card(3, 5, ""))
			return nil
		})
	if !errors.Is(scored, competition.ErrSubmissionChanged) || j.rows(t, "true") != 0 {
		t.Errorf("a score of the version before: %v, %d kept", scored, j.rows(t, "true"))
	}
	if got := j.queue(t, grace); !slices.Equal(got, []string{"Ada"}) {
		t.Errorf("queue %v", got)
	}
}
