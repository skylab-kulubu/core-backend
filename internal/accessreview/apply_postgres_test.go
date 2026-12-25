package accessreview_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

func (f *fixture) isIn(t *testing.T, name, path string) bool {
	t.Helper()
	members, err := f.dir.Memory.Members(t.Context(), f.groups[path].String())
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(members, func(p identity.Person) bool { return p.ID == f.people[name] })
}

// say gives name's answer to labels of the review, as they see them.
func (f *fixture) say(t *testing.T, name string, review uuid.UUID, d accessreview.Decision, labels ...string) {
	t.Helper()
	all := f.items(t, name, review, accessreview.ItemFilter{})
	for _, label := range labels {
		receipt, err := f.svc.Decide(t.Context(), f.as(t, name), review, answer(d, all[label]))
		if err != nil || receipt.Saved != 1 {
			t.Fatalf("%s on %s: %+v %v", name, label, receipt, err)
		}
	}
}

// outcomes are what became of the review's items, by label.
func (f *fixture) outcomes(t *testing.T, review uuid.UUID) map[string]accessreview.Outcome {
	t.Helper()
	out := map[string]accessreview.Outcome{}
	for label, item := range f.items(t, "nur", review, accessreview.ItemFilter{}) {
		if item.Outcome != nil {
			out[label] = *item.Outcome
		}
	}
	return out
}

func (f *fixture) closed(t *testing.T, review uuid.UUID) bool {
	t.Helper()
	return f.scalar(t, `SELECT count(*) FROM access_reviews WHERE id = $1 AND status = 'closed'`, review) == 1
}

// reader makes nur a DK, who reads every item and is in none.
func (f *fixture) reader(t *testing.T) { f.join(t, f.people["nur"], "/UYELER/DK") }

// When a review closes, each remove answer is carried out in the name of
// whoever gave it, with a row in the Team audit record and the membership
// mail; the rest stays as it was.
func TestClosingCarriesOutTheAnswers(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	f.reader(t)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert")
	f.say(t, "leyla", r.ID, accessreview.Keep, weblab+" can")
	f.say(t, "sena", r.ID, accessreview.Remove, ai+" mert")
	f.say(t, "deniz", r.ID, accessreview.Remove, gamelab+" gul")
	f.say(t, "yekta", r.ID, accessreview.Remove, haber+" can", "skyforms:access can")
	f.say(t, "ali", r.ID, accessreview.Remove, "/ADMIN ada")
	f.setNow(f.clock().Add(time.Hour))
	// sena leads AI no more, and gul left on their own.
	f.leave(t, f.people["sena"], ai+"/LIDERLER")
	f.leave(t, f.people["gul"], gamelab)

	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	if !f.closed(t, r.ID) {
		t.Fatalf("%+v", f.running(t))
	}
	for label, want := range map[string]bool{
		weblab + " mert": false, ai + " mert": true, weblab + " can": true, weblab + " leyla": true, haber + " can": false,
		"/ADMIN ada": false, "/ADMIN ali": true, weblab + "/LIDERLER leyla": true,
	} {
		path, name, _ := strings.Cut(label, " ")
		if f.isIn(t, name, path) != want {
			t.Errorf("%s: in it %v", label, !want)
		}
	}
	if roles, err := f.dir.UserExtraRoles(t.Context(), f.people["can"]); err != nil || len(roles) != 0 {
		t.Errorf("can holds %v, %v", roles, err)
	}
	if roles, err := f.dir.GroupClientRoles(t.Context(), f.groups[weblab].String()); err != nil || len(roles) != 1 {
		t.Errorf("WEBLAB holds %v, %v", roles, err)
	}
	want := map[string]accessreview.Outcome{
		weblab + " mert": accessreview.OutcomeRemoved, ai + " mert": accessreview.OutcomeLostRight, haber + " can": accessreview.OutcomeRemoved,
		"skyforms:access can": accessreview.OutcomeRemoved, "/ADMIN ada": accessreview.OutcomeRemoved,
	}
	got := f.outcomes(t, r.ID)
	for label, outcome := range want {
		if got[label] != outcome {
			t.Errorf("%s: %q, not %q", label, got[label], outcome)
		}
	}
	if len(got) != len(want) {
		t.Errorf("outcomes %v", got)
	}

	rows, err := f.pool.Query(t.Context(), `SELECT action, target_user_id, actor_id, actor_basis, client, via, outcome FROM team_audit_records ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	recorded := map[string]string{}
	for rows.Next() {
		var action, basis, client, via, outcome string
		var target, actor uuid.UUID
		if err := rows.Scan(&action, &target, &actor, &basis, &client, &via, &outcome); err != nil {
			t.Fatal(err)
		}
		if client != teamaudit.SystemAccessReview || via != string(teamaudit.ViaAccessReview) || outcome != "ok" {
			t.Errorf("row %s %s %s %s", action, client, via, outcome)
		}
		recorded[action+" "+f.name(target)+" by "+f.name(actor)+" as "+basis] = outcome
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{"member.remove mert by leyla as leader", "member.remove can by yekta as privileged",
		"app.unassign can by yekta as privileged", "member.remove ada by ali as privileged"} {
		if recorded[row] == "" {
			t.Errorf("no row %q in %v", row, recorded)
		}
	}
	if len(recorded) != 4 || len(f.post.changes) != 3 {
		t.Errorf("rows %v, told %+v", recorded, f.post.changes)
	}

	var counts accessreview.Counts
	views, err := f.svc.List(t.Context(), f.as(t, "nur"))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range views[0].Targets {
		if target.GroupPath == weblab {
			counts = target.Counts
		}
	}
	if counts != (accessreview.Counts{Keep: 1, Undecided: 1, Removed: 1}) || views[0].Counts != (accessreview.Counts{Keep: 1, Undecided: 2, Gone: 1, Removed: 4, Skipped: 1}) {
		t.Errorf("counts %+v, in all %+v", counts, views[0].Counts)
	}
}

func (f *fixture) name(id uuid.UUID) string {
	for name, person := range f.people {
		if person == id {
			return name
		}
	}
	return "?"
}

// ADMIN never ends up empty: not by its members answering remove for each
// other, nor by YK answering it for the only one.
func TestAdminKeepsSomeone(t *testing.T) {
	t.Run("each other", func(t *testing.T) {
		f := newFixture(t, accessreview.ModeApply)
		f.reader(t)
		r := f.opened(t)
		f.say(t, "ada", r.ID, accessreview.Remove, "/ADMIN ali")
		f.say(t, "ali", r.ID, accessreview.Remove, "/ADMIN ada")
		f.setNow(lastMoment.Add(time.Hour))
		f.run(t)
		if f.isIn(t, "ada", "/ADMIN") == f.isIn(t, "ali", "/ADMIN") || !f.closed(t, r.ID) {
			t.Fatal("ADMIN is empty, or whole")
		}
	})
	t.Run("the only one", func(t *testing.T) {
		f := newFixture(t, accessreview.ModeApply)
		f.reader(t)
		r := f.opened(t)
		f.leave(t, f.people["ali"], "/ADMIN")
		f.say(t, "yekta", r.ID, accessreview.Remove, "/ADMIN ada")
		_, err := f.svc.Apply(t.Context(), f.as(t, "yekta"), r.ID)
		if err != nil || !f.isIn(t, "ada", "/ADMIN") {
			t.Fatalf("early: %v", err)
		}
		f.setNow(lastMoment.Add(time.Hour))
		f.run(t)
		if got := f.outcomes(t, r.ID)["/ADMIN ada"]; got != accessreview.OutcomeLastAdmin || !f.isIn(t, "ada", "/ADMIN") || !f.closed(t, r.ID) {
			t.Fatalf("outcome %q", got)
		}
	})
	t.Run("another who cannot sign in", func(t *testing.T) {
		f := newFixture(t, accessreview.ModeApply)
		f.reader(t)
		r := f.opened(t)
		f.say(t, "ali", r.ID, accessreview.Remove, "/ADMIN ada")
		if err := f.dir.DisableUser(t.Context(), f.people["ali"]); err != nil {
			t.Fatal(err)
		}
		f.setNow(lastMoment.Add(time.Hour))
		f.run(t)
		if !f.isIn(t, "ada", "/ADMIN") {
			t.Fatal("ADMIN has nobody who can sign in")
		}
	})
}

// A Team's only Leader who is a member of it too leaves the members alone:
// Leader groups are no items.
func TestTheOnlyLeaderStaysLeader(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.say(t, "yekta", r.ID, accessreview.Remove, weblab+" leyla")
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	if f.isIn(t, "leyla", weblab) || !f.isIn(t, "leyla", weblab+"/LIDERLER") {
		t.Fatal("not out of the members, or out of the Leaders")
	}
}

// An answer speaks of what was there when it was given: someone added again
// after it, or made a manager since the review opened, stays.
func TestAnswersOvertakenByAChange(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	f.reader(t)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert", weblab+" can")
	f.setNow(f.clock().Add(time.Hour))
	yekta := f.as(t, "yekta")
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["yekta"], Basis: teamaudit.BasisPrivileged, Client: "panel"})
	if err := f.members.RemoveMember(ctx, yekta, f.groups[weblab].String(), f.people["mert"]); err != nil {
		t.Fatal(err)
	}
	f.setNow(f.clock().Add(time.Minute))
	if err := errors.Join(
		f.members.AddMember(ctx, yekta, f.groups[weblab].String(), f.people["mert"]),
		f.members.AddMember(ctx, yekta, f.groups["/UYELER/YK"].String(), f.people["can"]),
	); err != nil {
		t.Fatal(err)
	}
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	got := f.outcomes(t, r.ID)
	if got[weblab+" mert"] != accessreview.OutcomeAddedAgain || got[weblab+" can"] != accessreview.OutcomeNowManagement ||
		!f.isIn(t, "mert", weblab) || !f.isIn(t, "can", weblab) {
		t.Fatalf("outcomes %v", got)
	}
}

// A run cut short leaves the rest to the next; a removal Keycloak fails is
// tried once more a day later, and the review waits for it.
func TestClosingGoesOnWhereItStopped(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	f.reader(t)
	r := f.opened(t)
	f.say(t, "yekta", r.ID, accessreview.Remove, weblab+" mert", weblab+" can", weblab+" leyla", gamelab+" gul")
	f.setNow(lastMoment.Add(time.Hour))

	stopped, stop := context.WithCancel(t.Context())
	tries := map[string]int{}
	fail := func(person uuid.UUID) error {
		name := f.name(person)
		tries[name]++
		if len(tries) == 1 {
			stop()
		}
		if name == "gul" {
			return errors.New("keycloak is down")
		}
		return nil
	}
	f.dir.fail(func() { f.dir.removing = fail })
	if err := f.svc.Run(stopped); err == nil {
		t.Fatal("the run was not cut short")
	}
	if len(tries) != 1 || f.closed(t, r.ID) {
		t.Fatalf("tries %v", tries)
	}
	f.run(t)
	f.run(t)
	if f.closed(t, r.ID) || tries["gul"] != 1 || f.outcomes(t, r.ID)[gamelab+" gul"] != accessreview.OutcomeFailed {
		t.Fatalf("it does not wait for the failed one: %v", tries)
	}
	for _, name := range []string{"mert", "can", "leyla"} {
		if f.isIn(t, name, weblab) || tries[name] != 1 {
			t.Errorf("%s: in it %v, tries %v", name, f.isIn(t, name, weblab), tries)
		}
	}
	f.setNow(f.clock().Add(24 * time.Hour))
	f.run(t)
	if !f.closed(t, r.ID) || tries["gul"] != 2 || !f.isIn(t, "gul", gamelab) {
		t.Fatalf("after the second failure: %v", tries)
	}
	if n := f.scalar(t, `SELECT (target->>'failed')::int FROM access_reviews, jsonb_array_elements(summary->'targets') AS target
		WHERE target->>'groupPath' = $1`, gamelab); n != 1 {
		t.Fatalf("the summary counts %d failed", n)
	}
	f.setNow(f.clock().Add(48 * time.Hour))
	f.run(t)
	if tries["gul"] != 2 {
		t.Fatal("tried after it closed")
	}
}

// Answers are not acted on long after the review closed.
func TestOldAnswersAreNotCarriedOut(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert")
	f.setNow(lastMoment.Add(accessreview.ApplyWithin + time.Hour))
	f.run(t)
	if !f.closed(t, r.ID) || !f.isIn(t, "mert", weblab) {
		t.Fatal("it did not close, or took someone out")
	}
}

// A reviewer carries out their own answers before the close, and nobody
// else's.
func TestEarlyApply(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert", ai+" mert")
	f.say(t, "leyla", r.ID, accessreview.Keep, weblab+" can")
	f.say(t, "yekta", r.ID, accessreview.Remove, haber+" can", ai+" mert")
	leyla := f.as(t, "leyla")
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["leyla"], Basis: teamaudit.BasisPrivileged, Client: "panel"})
	apply := func(want accessreview.ApplyReceipt) {
		t.Helper()
		got, err := f.svc.Apply(ctx, leyla, r.ID)
		if err != nil || got.Removed != want.Removed || got.Gone != want.Gone || got.Remaining != want.Remaining || !slices.Equal(got.NotApplied, want.NotApplied) {
			t.Fatalf("%+v %v, not %+v", got, err, want)
		}
	}
	apply(accessreview.ApplyReceipt{Removed: 1})
	if f.isIn(t, "mert", weblab) || !f.isIn(t, "mert", ai) || !f.isIn(t, "can", haber) || !f.isIn(t, "can", weblab) {
		t.Fatal("more or less than their own answers")
	}
	if n := f.scalar(t, `SELECT count(*) FROM team_audit_records WHERE client = 'panel' AND via = 'access_review' AND actor_basis = 'leader' AND actor_id = $1`,
		f.people["leyla"]); n != 1 {
		t.Fatalf("%d rows", n)
	}
	apply(accessreview.ApplyReceipt{})
	item := f.items(t, "yekta", r.ID, accessreview.ItemFilter{})[weblab+" mert"]
	if !item.Gone || item.Outcome == nil || *item.Outcome != accessreview.OutcomeRemoved || item.CanDecide {
		t.Fatalf("%+v", item)
	}
	// What fails is told and left for the close.
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" can")
	f.dir.fail(func() { f.dir.removing = func(uuid.UUID) error { return errors.New("keycloak is down") } })
	id := f.items(t, "leyla", r.ID, accessreview.ItemFilter{})[weblab+" can"].ID
	apply(accessreview.ApplyReceipt{NotApplied: []accessreview.NotApplied{{ItemID: id, Outcome: accessreview.OutcomeFailed}}})
	f.dir.fail(func() { f.dir.removing = nil })

	release, locked, err := f.config.Store.Lock(t.Context())
	if err != nil || !locked {
		t.Fatal(locked, err)
	}
	_, err = f.svc.Apply(ctx, leyla, r.ID)
	release()
	refusal(t, err, 409, accessreview.CodeBusy)
	_, err = f.replica(t, accessreview.ModeDryRun).Apply(ctx, leyla, r.ID)
	refusal(t, err, 409, accessreview.CodeTrial)

	f.setNow(lastMoment.Add(time.Hour))
	_, err = f.svc.Apply(ctx, leyla, r.ID)
	refusal(t, err, 409, accessreview.CodeClosed)
	f.run(t)
	if f.isIn(t, "can", weblab) || f.isIn(t, "can", haber) || f.isIn(t, "mert", ai) || !f.closed(t, r.ID) {
		t.Fatal("the close left answers")
	}
}

// An early apply never overrides an answer given since it read its own: one
// written before the person is taken out stands, one written while they are
// waits and finds the item gone.
func TestAnAnswerGivenMeanwhileStands(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert")
	leyla, yekta := f.as(t, "leyla"), f.as(t, "yekta")
	all := f.items(t, "yekta", r.ID, accessreview.ItemFilter{})
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["leyla"], Basis: teamaudit.BasisPrivileged, Client: "panel"})

	answering, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answering.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := answering.Exec(t.Context(), `UPDATE access_review_items SET decision = 'keep', decided_by = $2 WHERE id = $1`,
		all[weblab+" mert"].ID, f.people["yekta"]); err != nil {
		t.Fatal(err)
	}
	var receipt accessreview.ApplyReceipt
	applied := make(chan error, 1)
	go func() {
		var err error
		receipt, err = f.svc.Apply(ctx, leyla, r.ID)
		applied <- err
	}()
	f.waitsFor(t, "SELECT FROM access_review_items%", applied)
	if err := answering.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil || receipt.Removed != 0 || len(receipt.NotApplied) != 0 || !f.isIn(t, "mert", weblab) {
		t.Fatalf("%+v %v", receipt, err)
	}

	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" can")
	var late accessreview.Receipt
	answered := make(chan error, 1)
	f.dir.fail(func() {
		f.dir.removing = func(uuid.UUID) error {
			go func() {
				var err error
				late, err = f.svc.Decide(context.WithoutCancel(ctx), yekta, r.ID, answer(accessreview.Keep, all[weblab+" can"]))
				answered <- err
			}()
			f.waitsFor(t, "SELECT id FROM access_review_items%", answered)
			return nil
		}
	})
	if receipt, err = f.svc.Apply(ctx, leyla, r.ID); err != nil || receipt.Removed != 1 || f.isIn(t, "can", weblab) {
		t.Fatalf("%+v %v", receipt, err)
	}
	if err := <-answered; err != nil || late.Saved != 0 || !slices.Equal(late.Gone, []uuid.UUID{all[weblab+" can"].ID}) {
		t.Fatalf("%+v %v", late, err)
	}
	if n := f.scalar(t, `SELECT count(*) FROM access_review_items WHERE id = $1 AND decision = 'remove' AND apply_outcome = 'removed'`, all[weblab+" can"].ID); n != 1 {
		t.Fatal("the late answer was written")
	}
}

// Keycloak may take someone out and its answer be lost: they count as taken
// out when the last removal in the Team audit record is the review's, not
// when someone else took them out.
func TestLostAnswersCountAsRemoved(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	f.reader(t)
	r := f.opened(t)
	lost := errors.New("timeout")
	f.dir.fail(func() { f.dir.removing = func(uuid.UUID) error { return lost } })

	// Before the close, found by whoever reads the item next.
	f.say(t, "sena", r.ID, accessreview.Remove, ai+" mert")
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["sena"], Basis: teamaudit.BasisPrivileged, Client: "panel"})
	if receipt, err := f.svc.Apply(ctx, f.as(t, "sena"), r.ID); err != nil || len(receipt.NotApplied) != 1 {
		t.Fatalf("%+v %v", receipt, err)
	}
	if err := f.dir.Memory.RemoveMember(t.Context(), f.groups[ai].String(), f.people["mert"]); err != nil {
		t.Fatal(err)
	}
	if item := f.items(t, "nur", r.ID, accessreview.ItemFilter{})[ai+" mert"]; !item.Gone || item.Outcome == nil || *item.Outcome != accessreview.OutcomeRemoved {
		t.Fatalf("%+v", item)
	}

	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert", weblab+" can")
	f.say(t, "deniz", r.ID, accessreview.Remove, gamelab+" gul")
	f.dir.fail(func() {
		f.dir.removing = func(person uuid.UUID) error {
			if person == f.people["mert"] {
				return errors.Join(f.dir.Memory.RemoveMember(context.Background(), f.groups[weblab].String(), person), lost)
			}
			return lost
		}
	})
	f.setNow(lastMoment.Add(time.Hour))
	f.run(t)
	got := f.outcomes(t, r.ID)
	if got[weblab+" mert"] != accessreview.OutcomeRemoved || got[weblab+" can"] != accessreview.OutcomeFailed || got[gamelab+" gul"] != accessreview.OutcomeFailed {
		t.Fatalf("outcomes %v", got)
	}
	// can's removal reached Keycloak late; gul was taken out from the panel.
	f.dir.fail(func() { f.dir.removing = nil })
	f.leave(t, f.people["can"], weblab)
	f.setNow(f.clock().Add(time.Hour))
	ctx = teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["yekta"], Basis: teamaudit.BasisPrivileged, Client: "panel"})
	if err := f.members.RemoveMember(ctx, f.as(t, "yekta"), f.groups[gamelab].String(), f.people["gul"]); err != nil {
		t.Fatal(err)
	}
	f.setNow(f.clock().Add(24 * time.Hour))
	f.run(t)
	if !f.closed(t, r.ID) {
		t.Fatal("it did not close")
	}
	views, err := f.svc.List(t.Context(), f.as(t, "nur"))
	if err != nil {
		t.Fatal(err)
	}
	if c := views[0].Counts; c.Removed != 3 || c.Gone != 1 || c.Failed != 0 {
		t.Fatalf("counts %+v", c)
	}
	if n := f.scalar(t, `SELECT sum((target->>'removed')::int) FROM access_reviews, jsonb_array_elements(summary->'targets') AS target`); n != 3 {
		t.Fatalf("the summary counts %d", n)
	}
}

// A removal is not tried again before its time, whatever a list read earlier
// says, and only twice.
func TestTriesKeepTheirDistance(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	r := f.opened(t)
	f.say(t, "leyla", r.ID, accessreview.Remove, weblab+" mert")
	item := f.items(t, "yekta", r.ID, accessreview.ItemFilter{})[weblab+" mert"].ID
	for i, c := range []struct {
		after time.Duration
		want  bool
	}{{0, true}, {time.Minute, false}, {24 * time.Hour, true}, {48 * time.Hour, false}} {
		now := lastMoment.Add(c.after)
		if tried, err := f.config.Store.Try(t.Context(), item, now.Add(-23*time.Hour), now); err != nil || tried != c.want {
			t.Fatalf("try %d: %v %v", i, tried, err)
		}
	}
}

// A request takes the answers nobody tried yet first: fifty that are refused
// do not keep the rest from their turn, and are tried again once every
// answer had one.
func TestRefusedAnswersGoLast(t *testing.T) {
	f := newFixture(t, accessreview.ModeApply)
	for i := range accessreview.MaxApply + 2 {
		f.addPerson(t, fmt.Sprintf("p%d", i), gamelab)
	}
	r := f.opened(t)
	yekta := f.as(t, "yekta")
	group := f.groups[gamelab]
	page, err := f.svc.Items(t.Context(), yekta, r.ID, accessreview.ItemFilter{GroupID: &group, Limit: 200})
	if err != nil || len(page.Items) != accessreview.MaxApply+3 {
		t.Fatalf("%d items, %v", len(page.Items), err)
	}
	if _, err := f.svc.Decide(t.Context(), yekta, r.ID, answer(accessreview.Remove, page.Items...)); err != nil {
		t.Fatal(err)
	}
	tried := map[uuid.UUID]bool{}
	f.dir.fail(func() {
		f.dir.removing = func(person uuid.UUID) error {
			if tried[person] = true; len(tried) <= accessreview.MaxApply {
				return errors.New("keycloak is down")
			}
			return nil
		}
	})
	ctx := teamaudit.WithActor(t.Context(), teamaudit.Actor{ID: f.people["yekta"], Basis: teamaudit.BasisPrivileged, Client: "panel"})
	for i, want := range []accessreview.ApplyReceipt{
		{NotApplied: make([]accessreview.NotApplied, accessreview.MaxApply), Remaining: 3},
		{Removed: 3},
		{Removed: accessreview.MaxApply},
		{},
	} {
		f.setNow(f.clock().Add(time.Second))
		got, err := f.svc.Apply(ctx, yekta, r.ID)
		if err != nil || got.Removed != want.Removed || len(got.NotApplied) != len(want.NotApplied) || got.Remaining != want.Remaining {
			t.Fatalf("request %d: removed %d, not applied %d, remaining %d, %v", i+1, got.Removed, len(got.NotApplied), got.Remaining, err)
		}
	}
}
