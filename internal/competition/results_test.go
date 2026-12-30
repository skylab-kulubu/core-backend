package competition_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestServiceResultPublication(t *testing.T) {
	t.Parallel()
	runResultPublication(t, newFixture(t, memoryStore))
}

func TestPostgresResultPublication(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultPublication(t, f)
}

func TestServiceResultBasedOn(t *testing.T) {
	t.Parallel()
	runResultBasedOn(t, newFixture(t, memoryStore))
}

func TestPostgresResultBasedOn(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultBasedOn(t, f)
}

func TestServiceResultStatuses(t *testing.T) {
	t.Parallel()
	runResultStatuses(t, newFixture(t, memoryStore))
}

func TestPostgresResultStatuses(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultStatuses(t, f)
}

func TestServiceResultNameHiding(t *testing.T) {
	t.Parallel()
	runResultNameHiding(t, newFixture(t, memoryStore))
}

func TestPostgresResultNameHiding(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultNameHiding(t, f)
}

func TestServiceResultNameCorrection(t *testing.T) {
	t.Parallel()
	runResultNameCorrection(t, newFixture(t, memoryStore))
}

func TestPostgresResultNameCorrection(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultNameCorrection(t, f)
}

func TestServiceResultAuthority(t *testing.T) {
	t.Parallel()
	runResultAuthority(t, newFixture(t, memoryStore))
}

func TestPostgresResultAuthority(t *testing.T) {
	f, _ := postgresFixture(t)
	runResultAuthority(t, f)
}

// run moves a draft Competition to running.
func (f fixture) run(t *testing.T, c competition.Competition) {
	t.Helper()
	if _, err := f.svc.Open(t.Context(), agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(t.Context(), agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) preview(t *testing.T, id uuid.UUID) competition.ResultPreview {
	t.Helper()
	preview, err := f.svc.PreviewResult(t.Context(), agcLeader, id)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

// publish publishes what a preview shows now.
func (f fixture) publish(t *testing.T, id uuid.UUID, reason string) competition.Result {
	t.Helper()
	result, err := f.svc.PublishResult(t.Context(), agcLeader, id, competition.PublishInput{BasedOn: f.preview(t, id).BasedOn, Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f fixture) result(t *testing.T, id uuid.UUID, version int) competition.Result {
	t.Helper()
	result, err := f.svc.Result(t.Context(), agcLeader, id, version)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f fixture) get(t *testing.T, id uuid.UUID) competition.Competition {
	t.Helper()
	c, err := f.svc.Get(t.Context(), agcLeader, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// warned are the Entrants a preview warns about under code.
func warned(preview competition.ResultPreview, code string) []uuid.UUID {
	for _, w := range preview.Warnings {
		if w.Code == code {
			return w.EntrantIDs
		}
	}
	return nil
}

// Preview, publish, correct, publish again: each version stays what it was.
func runResultPublication(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 80)
	unscored, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Puansız", "Kişi").ID})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	if got := f.get(t, c.ID); !got.PublicResults || got.LatestResult != nil || got.UnpublishedChanges || !got.Can.Publish {
		t.Fatalf("before a result: %+v", got)
	}

	preview := f.preview(t, c.ID)
	if preview.Version != 1 || preview.NothingToPublish || len(preview.BasedOn) != 64 || len(preview.Rows) != 3 ||
		preview.StageID != c.Stages[0].ID || preview.Strategy != "manual" {
		t.Fatalf("preview %+v", preview)
	}
	if got := warned(preview, competition.WarningUnscoredEntrants); !slices.Equal(got, []uuid.UUID{unscored[0].ID}) {
		t.Errorf("unscored %v", got)
	}
	shared := warned(preview, competition.WarningSharedRanks)
	if len(shared) != 2 || !slices.Contains(shared, e[0]) || !slices.Contains(shared, e[1]) {
		t.Errorf("shared %v", shared)
	}
	if again := f.preview(t, c.ID); again.BasedOn != preview.BasedOn {
		t.Error("two previews of the same standings differ")
	}

	first, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn})
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || first.Entrants != 3 || first.Reason != "" || first.Basis != "leader" || first.PublishedAt.IsZero() ||
		len(first.Rows) != 3 || first.Rows[0].EntrantID != e[2] || first.Rows[0].Rank != 1 || first.Rows[0].Score != pts(80) ||
		first.Rows[0].DisplayName != "Yarışmacı C" || first.Rows[0].NameState != competition.NameShown ||
		first.Rows[1].Rank != 2 || first.Rows[2].Rank != 2 || first.Rows[2].Position != 3 {
		t.Fatalf("first version %+v", first)
	}
	// From running the publication closes the Competition.
	published := f.get(t, c.ID)
	if published.Status != competition.StatusClosed || published.LatestResult == nil || published.LatestResult.Version != 1 ||
		published.UnpublishedChanges {
		t.Fatalf("after the first version: %+v", published)
	}
	if got := lines(t, f, c.ID)[:2]; !slices.Equal(got, []string{"published leader", "status leader running>closed"}) {
		t.Errorf("history %q", got)
	}

	// Nothing changed: nothing is published, with a reason or not.
	if preview = f.preview(t, c.ID); !preview.NothingToPublish || preview.Version != 2 {
		t.Errorf("preview after a publication: %+v", preview)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn, Reason: "Tekrar"}); !errors.Is(err, competition.ErrNothingToPublish) {
		t.Errorf("the same result again: %v", err)
	}

	// A penalty changes the standings: the correction needs its reason.
	penalty := pts(30)
	if _, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: e[2], Kind: competition.AdjustmentPenalty, Points: &penalty, Reason: "Geç teslim"}); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, c.ID); !got.UnpublishedChanges {
		t.Error("the penalty is not an unpublished change")
	}
	if list, err := f.svc.ListByEvent(ctx, agcLeader, f.event.ID, lifecycle.CurrentOnly); err != nil || len(list) != 1 || !list[0].UnpublishedChanges || list[0].LatestResult == nil {
		t.Errorf("list %+v %v", list, err)
	}
	preview = f.preview(t, c.ID)
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn, Reason: " "}); !errors.Is(err, competition.ErrReasonRequired) {
		t.Errorf("a correction without a reason: %v", err)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn, Reason: strings.Repeat("a", competition.MaxReasonRunes+1)}); !errors.Is(err, competition.ErrReasonTooLong) {
		t.Errorf("a long reason: %v", err)
	}
	second, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn, Reason: " Ceza işlendi "})
	if err != nil {
		t.Fatal(err)
	}
	last := second.Rows[2]
	if second.Version != 2 || second.Reason != "Ceza işlendi" || last.EntrantID != e[2] || last.Rank != 3 || last.Score != pts(50) ||
		last.RawScore != pts(80) || last.Adjustments == nil || *last.Adjustments != pts(-30) {
		t.Fatalf("second version %+v", second)
	}
	if got := f.result(t, c.ID, 1); got.Rows[0].EntrantID != e[2] || got.Rows[0].Score != pts(80) {
		t.Errorf("the first version changed: %+v", got)
	}
	versions, err := f.svc.Results(ctx, agcLeader, c.ID)
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 || versions[0].Entrants != 3 {
		t.Errorf("versions %+v %v", versions, err)
	}
	if got := f.get(t, c.ID); got.UnpublishedChanges || got.LatestResult.Version != 2 {
		t.Errorf("after the correction: %+v", got)
	}
	if _, err := f.svc.Result(ctx, agcLeader, c.ID, 3); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("a version that is not there: %v", err)
	}
	history, err := f.svc.History(ctx, ykMember, c.ID)
	if err != nil || history[0].Kind != audit.Published || history[0].Data.Version != 2 || history[0].Data.Reason != "Ceza işlendi" {
		t.Errorf("history %+v %v", history, err)
	}
}

// What a result comes from changes its digest, a tiebreak and an Entrant's
// status as much as a score; publishing an old digest writes nothing.
func runResultBasedOn(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60, 60, 50)
	f.run(t, c)
	stale := f.preview(t, c.ID).BasedOn
	var tiebreak competition.Adjustment
	bonus := pts(5)
	for _, step := range []struct {
		name   string
		change func() error
	}{
		{"a score", func() error {
			current := latest(t, f, c.ID, e[2])
			_, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e[2], ReplacesID: &current.ID, Points: pts(40), Reason: "Yanlış"})
			return err
		}},
		{"a bonus", func() error {
			_, err := f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: e[2], Kind: competition.AdjustmentBonus, Points: &bonus, Reason: "Ek"})
			return err
		}},
		{"a tiebreak", func() (err error) {
			tiebreak, err = f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: e[1], Kind: competition.AdjustmentTiebreak, Reason: "Ani ölüm"})
			return err
		}},
		{"its revocation", func() error {
			_, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, tiebreak.ID, "Yanlış")
			return err
		}},
		{"a disqualification", func() error {
			_, err := f.svc.Disqualify(ctx, agcLeader, c.ID, e[0], "Kural ihlali")
			return err
		}},
		{"a new Entrant", func() error {
			_, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Geç", "Gelen").ID})
			return err
		}},
	} {
		if err := step.change(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: stale}); !errors.Is(err, competition.ErrResultChanged) {
			t.Errorf("after %s the old digest: %v", step.name, err)
		}
		now := f.preview(t, c.ID).BasedOn
		if now == stale {
			t.Errorf("%s left the digest as it was", step.name)
		}
		stale = now
	}
	if got := f.get(t, c.ID); got.LatestResult != nil || got.Status != competition.StatusRunning {
		t.Errorf("a refused publication wrote: %+v", got)
	}
	// A disqualified Entrant is not in the result.
	result := f.publish(t, c.ID, "")
	if len(result.Rows) != 2 || slices.ContainsFunc(result.Rows, func(r competition.ResultRow) bool { return r.EntrantID == e[0] }) {
		t.Errorf("rows %+v", result.Rows)
	}
	// The same digest does not publish twice.
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: stale, Reason: "Tekrar"}); !errors.Is(err, competition.ErrResultChanged) {
		t.Errorf("a digest used twice: %v", err)
	}
}

func runResultStatuses(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, e := f.scoredEntrants(t, 60)
	refused := func(name string, want error) {
		t.Helper()
		if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: "x", Reason: "Neden"}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	refused("draft", competition.ErrStatus)
	if _, err := f.svc.Open(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	refused("open", competition.ErrStatus)
	if _, err := f.svc.Start(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	refused("running, another digest", competition.ErrResultChanged)
	if _, err := f.svc.Close(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.publish(t, c.ID, ""); got.Version != 1 {
		t.Errorf("closed: %+v", got)
	}
	// A result whose only Entrant is gone is corrected to an empty one.
	if _, err := f.svc.Withdraw(ctx, agcLeader, c.ID, e[0], "Yanlış kişi"); err != nil {
		t.Fatal(err)
	}
	if got := f.publish(t, c.ID, "Yanlış kişi"); got.Version != 2 || len(got.Rows) != 0 || got.Rows == nil {
		t.Errorf("an empty correction: %+v", got)
	}
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	refused("archived", competition.ErrStatus)
	if _, err := f.svc.Results(ctx, agcLeader, c.ID); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("an archived Competition's versions: %v", err)
	}
	if _, err := f.svc.Restore(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Salon yok"); err != nil {
		t.Fatal(err)
	}
	refused("cancelled", competition.ErrStatus)
	if got := f.get(t, c.ID); got.LatestResult == nil || got.UnpublishedChanges {
		t.Errorf("cancelled: %+v", got)
	}

	// A first version needs a score.
	c = f.create(t)
	f.run(t, c)
	preview := f.preview(t, c.ID)
	if !preview.NothingToPublish || len(preview.Rows) != 0 {
		t.Errorf("preview without a score: %+v", preview)
	}
	if _, err := f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: preview.BasedOn}); !errors.Is(err, competition.ErrNothingToPublish) {
		t.Errorf("a first version without a score: %v", err)
	}
	off := false
	if got, err := f.svc.Update(ctx, agcLeader, c.ID, competition.UpdateInput{PublicResults: &off}); err != nil || got.PublicResults || got.Name != c.Name {
		t.Errorf("public results off: %+v %v", got, err)
	}
	history, err := f.svc.History(ctx, ykMember, c.ID)
	if err != nil || !slices.Equal(history[0].Data.Fields, []string{"publicResults"}) {
		t.Errorf("history %+v %v", history, err)
	}
}

func runResultNameHiding(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	f = f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	c, e := f.scoredEntrants(t, 60, 50)
	f.run(t, c)
	f.publish(t, c.ID, "")
	current := latest(t, f, c.ID, e[1])
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e[1], ReplacesID: &current.ID, Points: pts(70), Reason: "Yanlış"}); err != nil {
		t.Fatal(err)
	}
	f.publish(t, c.ID, "Puan düzeltildi")

	// A member manages the Competition with the setting on, and still does
	// not hide a name.
	if err := f.svc.HideName(ctx, agcMember, c.ID, e[1], "İtiraz"); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member hides: %v", err)
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, e[1], " "); !errors.Is(err, competition.ErrReasonRequired) {
		t.Errorf("without a reason: %v", err)
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, uuid.New(), "İtiraz"); !errors.Is(err, competition.ErrNotFound) {
		t.Errorf("no such Entrant: %v", err)
	}
	for range 2 { // the second time changes nothing
		if err := f.svc.HideName(ctx, agcLeader, c.ID, e[1], "İtiraz"); err != nil {
			t.Fatal(err)
		}
	}
	hidden := func(version, position int, score float64) {
		t.Helper()
		row := f.result(t, c.ID, version).Rows[position-1]
		if row.EntrantID != e[1] || row.NameState != competition.NameHidden || row.DisplayName != competition.HiddenDisplayName || row.Score != pts(score) {
			t.Errorf("version %d: %+v", version, row)
		}
	}
	hidden(1, 2, 50)
	hidden(2, 1, 70)
	if row := f.result(t, c.ID, 2).Rows[1]; row.DisplayName != "Yarışmacı A" {
		t.Errorf("another's name: %+v", row)
	}
	history, err := f.svc.History(ctx, ykMember, c.ID)
	if err != nil || history[0].Kind != audit.NameHidden || history[0].Data.EntrantID == nil || *history[0].Data.EntrantID != e[1] ||
		history[0].Data.Reason != "İtiraz" || history[1].Kind != audit.Published {
		t.Errorf("history %+v %v", history, err)
	}
	// Hiding is no new result, and the next version does not bring it back.
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("a hidden name is an unpublished change")
	}
	current = latest(t, f, c.ID, e[0])
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e[0], ReplacesID: &current.ID, Points: pts(65), Reason: "Yanlış"}); err != nil {
		t.Fatal(err)
	}
	if row := f.preview(t, c.ID).Rows[0]; row.NameState != competition.NameHidden || row.DisplayName != competition.HiddenDisplayName {
		t.Errorf("preview %+v", row)
	}
	f.publish(t, c.ID, "Puan düzeltildi")
	hidden(3, 1, 70)

	// An objection before the first version: no version ever shows the name.
	c, e = f.scoredEntrants(t, 60, 50)
	if err := f.svc.HideName(ctx, agcLeader, c.ID, e[1], "İtiraz"); err != nil {
		t.Fatalf("before a publication: %v", err)
	}
	entrants, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entrant := range entrants {
		if entrant.NameHidden != (entrant.ID == e[1]) || entrant.DisplayName == competition.HiddenDisplayName {
			t.Errorf("entrant %+v", entrant)
		}
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	hidden(1, 2, 50)

	// Archiving the Event hides its Competitions, not an objection's way in.
	if err := f.events.Archive(ctx, f.event.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.HideName(ctx, agcMember, c.ID, e[0], "İtiraz"); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a member, archived Event: %v", err)
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, e[0], "İtiraz"); err != nil {
		t.Errorf("archived Event: %v", err)
	}
	result, err := f.store.Result(ctx, c.ID, 1)
	if err != nil || result.Rows[0].NameState != competition.NameHidden {
		t.Errorf("archived Event: %+v %v", result, err)
	}
}

// A corrected name alone is a new version; a name gone on either side is
// none.
func runResultNameCorrection(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus := f.registered(t, "Ada", "Lovelase"), f.registered(t, "Linus", "Torvald")
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{ada.ID, linus.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i, points := range []float64{80, 60} {
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[i].ID, Points: pts(points)}); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, c)
	f.publish(t, c.ID, "")
	rename := func(owner *uuid.UUID, first, last string) {
		t.Helper()
		if _, err := f.users.UpdateProfile(ctx, *owner, func(u *user.User) error {
			u.FirstName, u.LastName = first, last
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.HideName(ctx, agcLeader, c.ID, added[1].ID, "İtiraz"); err != nil {
		t.Fatal(err)
	}
	rename(linus.OwnerID, "Linus", "Torvalds")
	if preview := f.preview(t, c.ID); !preview.NothingToPublish || f.get(t, c.ID).UnpublishedChanges {
		t.Errorf("a hidden name's correction: %+v", preview)
	}
	rename(ada.OwnerID, "Ada", "Lovelace")
	if preview := f.preview(t, c.ID); preview.NothingToPublish || !f.get(t, c.ID).UnpublishedChanges {
		t.Errorf("a corrected name: %+v", preview)
	}
	second := f.publish(t, c.ID, "Ad düzeltildi")
	if second.Version != 2 || second.Rows[0].DisplayName != "Ada Lovelace" || f.result(t, c.ID, 1).Rows[0].DisplayName != "Ada Lovelase" {
		t.Errorf("second version %+v", second)
	}
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("the published name is still a change")
	}
}

// Who publishes: Privileged, the Team's Leader and, with the Team's setting
// on, its members. Nobody else; an Event without Owner team is Privileged's.
func runResultAuthority(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	c, _ := f.scoredEntrants(t, 60)
	f.run(t, c)
	outsider := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	dk := authz.Principal{ID: uuid.NewString(), Groups: []string{"/DK"}}
	on := f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy(), authz.WithTeamSettings(allMembers{})))
	for _, tt := range []struct {
		name string
		f    fixture
		p    authz.Principal
		want bool
	}{
		{"YK", f, ykMember, true},
		{"the Leader", f, agcLeader, true},
		{"a member, setting on", on, agcMember, true},
		{"a member, setting off", f, agcMember, false},
		{"another Team's Leader", on, outsider, false},
		{"DK", f, dk, false},
	} {
		// An allowed caller is refused for the digest alone.
		want := competition.ErrForbidden
		if tt.want {
			want = competition.ErrResultChanged
		}
		if _, err := tt.f.svc.PublishResult(ctx, tt.p, c.ID, competition.PublishInput{BasedOn: "x"}); !errors.Is(err, want) {
			t.Errorf("%s publishes: %v, want %v", tt.name, err, want)
		}
		if got, err := tt.f.svc.Get(ctx, tt.p, c.ID); err == nil && got.Can.Publish != tt.want {
			t.Errorf("%s: can.publish %v", tt.name, got.Can.Publish)
		}
	}
	if _, err := f.svc.PreviewResult(ctx, dk, c.ID); err != nil {
		t.Errorf("DK previews: %v", err)
	}
	if _, err := f.svc.PreviewResult(ctx, outsider, c.ID); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("another Team previews: %v", err)
	}

	club, err := f.events.Create(ctx, event.Event{Name: "Kulüp yarışması", Location: "YTÜ"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.svc.Create(ctx, ykMember, club.ID, competition.CreateInput{Name: "Kulüp"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := on.svc.PublishResult(ctx, agcLeader, own.ID, competition.PublishInput{BasedOn: "x"}); !errors.Is(err, competition.ErrForbidden) {
		t.Errorf("a Leader, an Event without Owner team: %v", err)
	}
	if _, err := f.svc.PublishResult(ctx, ykMember, own.ID, competition.PublishInput{BasedOn: "x"}); !errors.Is(err, competition.ErrStatus) {
		t.Errorf("YK, an Event without Owner team: %v", err)
	}
}
