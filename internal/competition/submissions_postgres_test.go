package competition_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func (h handingIn) mine(t *testing.T, p authz.Principal) competition.MySubmissions {
	t.Helper()
	mine, err := h.subs.Mine(t.Context(), p, h.id, h.first)
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

func (h handingIn) submit(p authz.Principal, in competition.SubmissionInput) (competition.StageSubmission, bool, error) {
	return h.subs.Submit(context.Background(), p, h.id, h.first, in)
}

func link(address string) competition.SubmissionInput {
	return competition.SubmissionInput{Links: []string{address}}
}

func TestPostgresASubmissionIsAVersionOfTheEntrants(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada, grace := h.people["Ada"], h.people["Grace"]
	if mine := h.mine(t, ada); !mine.CanSubmit || mine.SubmitRefusal != "" || mine.VersionsLeft != competition.MaxSubmissionVersions ||
		len(mine.Submissions) != 0 || mine.Settings == nil || mine.EntrantID != h.entrants["Ada"] {
		t.Fatalf("before anything: %+v", mine)
	}
	in := link(" https://github.com/ada/oyun ")
	first, created, err := h.submit(ada, in)
	if err != nil || !created || first.Version != 1 || first.Status != competition.SubmissionPending || first.Late ||
		first.SubmittedAs != competition.SubmittedByEntrant || !slices.Equal(first.Links, []string{"https://github.com/ada/oyun"}) {
		t.Fatalf("first: %+v, %v, %v", first, created, err)
	}
	// The same again is an answer that got lost, not a version.
	again, created, err := h.submit(ada, in)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("sent again: %+v, %v, %v", again, created, err)
	}
	second, created, err := h.submit(ada, link("https://github.com/ada/oyun2"))
	if err != nil || !created || second.Version != 2 {
		t.Fatalf("second: %+v, %v, %v", second, created, err)
	}
	mine := h.mine(t, ada)
	if len(mine.Submissions) != 2 || mine.Submissions[0].ID != second.ID || mine.Submissions[1].ID != first.ID || mine.VersionsLeft != competition.MaxSubmissionVersions-2 {
		t.Fatalf("mine: %+v", mine)
	}

	// Another Entrant has nothing of it.
	if mine := h.mine(t, grace); len(mine.Submissions) != 0 {
		t.Fatalf("Grace sees %+v", mine.Submissions)
	}
}

// Whoever is not in the Stage gets the one answer a Competition that does not
// exist gives.
func TestPostgresOnlyAnEntrantOfTheStageSubmits(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada := h.people["Ada"]
	outsider := authz.Principal{ID: h.registered(t, "Alan", "Turing").OwnerID.String()}
	h.set(t, h.final, openSettings())
	draft := h.create(t)
	refused := func(name string, p authz.Principal, id, stage uuid.UUID) {
		t.Helper()
		if _, err := h.subs.Mine(t.Context(), p, id, stage); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, _, err := h.subs.Submit(t.Context(), p, id, stage, link("https://example.com")); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s submits: %v", name, err)
		}
	}
	refused("who has a Ticket but does not compete", outsider, h.id, h.first)
	refused("an organizer", agcLeader, h.id, h.first)
	refused("who did not advance", ada, h.id, h.final)
	refused("no Stage", ada, h.id, uuid.New())
	refused("another Competition's Stage", ada, h.id, draft.Stages[0].ID)
	refused("no Competition", ada, uuid.New(), h.first)

	if _, err := h.svc.Withdraw(t.Context(), agcLeader, h.id, h.entrants["Ada"], "Vazgeçti"); err != nil {
		t.Fatal(err)
	}
	refused("who withdrew", ada, h.id, h.first)

	if _, err := h.subs.Mine(t.Context(), authz.Principal{ID: ada.ID, ServiceAccount: true}, h.id, h.first); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("a service account: %v", err)
	}
}

func TestPostgresAStageTakesSubmissionsInItsWindowOnly(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	refused := func(want competition.SubmitRefusal) {
		t.Helper()
		if _, _, err := h.submit(ada, link("https://example.com/"+string(want))); !errors.Is(err, want) {
			t.Fatalf("submit: %v, want %v", err, want)
		}
		if mine := h.mine(t, ada); mine.CanSubmit || mine.SubmitRefusal != want {
			t.Fatalf("mine: %v %q, want %q", mine.CanSubmit, mine.SubmitRefusal, want)
		}
	}
	opens := time.Now().Add(time.Minute)
	soon := openSettings()
	soon.OpensAt = &opens
	h.set(t, h.first, soon)
	refused(competition.RefusedNotOpen)

	h.set(t, h.first, openSettings())
	kept, _, err := h.submit(ada, link("https://example.com/oyun"))
	if err != nil {
		t.Fatal(err)
	}
	late := openSettings()
	late.ClosesAt = time.Now().Add(-time.Second)
	h.set(t, h.first, late)
	refused(competition.RefusedClosed)
	// Whose answer got lost at the last second still learns it was taken.
	if again, created, err := h.submit(ada, link("https://example.com/oyun")); err != nil || created || again.ID != kept.ID {
		t.Fatalf("sent again after the close: %+v, %v, %v", again, created, err)
	}

	h.set(t, h.first, openSettings())
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET status = 'disqualified', status_reason = 'Kural dışı' WHERE id = $1`, kept.ID); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedDisqualified)
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET status = 'pending', version = $2 WHERE id = $1`, kept.ID, competition.MaxSubmissionVersions); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedLimit)
	if _, err := h.svc.Close(t.Context(), agcLeader, h.id); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedStatus)
}

func TestPostgresAStageOfFilesTakesNoLink(t *testing.T) {
	h := newHandingIn(t, "Ada")
	files := openSettings()
	files.AcceptsLinks = false
	h.set(t, h.first, files)
	if _, _, err := h.submit(h.people["Ada"], link("https://example.com")); !errors.Is(err, competition.ErrLinksNotTaken) {
		t.Fatal(err)
	}
}

func TestPostgresAStageWithoutSettingsTakesNothing(t *testing.T) {
	h := newHandingIn(t, "Ada")
	if _, err := h.pool.Exec(t.Context(), `DELETE FROM competition_submission_settings`); err != nil {
		t.Fatal(err)
	}
	mine := h.mine(t, h.people["Ada"])
	if mine.Settings != nil || mine.CanSubmit || mine.SubmitRefusal != competition.RefusedNotTaken {
		t.Fatalf("mine: %+v", mine)
	}
	if _, _, err := h.submit(h.people["Ada"], link("https://example.com")); !errors.Is(err, competition.RefusedNotTaken) {
		t.Fatalf("submit: %v", err)
	}
}

// A team hands in as one: whoever is in it now submits and sees every version,
// and who left it does not.
func TestPostgresATeamHandsInAsOne(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	subs := competition.NewSubmissions(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.NewPostgresSubmissions(pool),
		competition.SubmissionMedia{Types: []string{"application/pdf"}})
	c, err := f.svc.Create(ctx, agcLeader, f.event.ID, competition.CreateInput{Name: "Jam", EntrantMode: competition.ModeTeam})
	if err != nil {
		t.Fatal(err)
	}
	tickets := []ticket.Ticket{f.registered(t, "Ada", "Lovelace"), f.registered(t, "Grace", "Hopper")}
	ada, grace := authz.Principal{ID: tickets[0].OwnerID.String()}, authz.Principal{ID: tickets[1].OwnerID.String()}
	team, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "Oyuncular", []uuid.UUID{tickets[0].ID, tickets[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	stage := c.Stages[0].ID
	if _, err := subs.SetSettings(ctx, agcLeader, c.ID, stage, openSettings()); err != nil {
		t.Fatal(err)
	}
	// Both at once: two versions, in some order.
	errs := make(chan error, 2)
	for _, p := range []authz.Principal{ada, grace} {
		go func() {
			_, _, err := subs.Submit(context.Background(), p, c.ID, stage, link("https://example.com/"+p.ID))
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	mine, err := subs.Mine(ctx, grace, c.ID, stage)
	if err != nil || len(mine.Submissions) != 2 || mine.Submissions[0].Version != 2 || mine.EntrantID != team.ID {
		t.Fatalf("the team's: %+v, %v", mine, err)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, team.ID, competition.TeamInput{RemoveTicketIDs: []uuid.UUID{tickets[0].ID}, Reason: "Ayrıldı"}); err != nil {
		t.Fatal(err)
	}
	if _, err := subs.Mine(ctx, ada, c.ID, stage); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("who left the team: %v", err)
	}
}

// The close is read once the submission holds its place: one that waited for
// an organizer to close it is refused, whatever the clock said when it came.
func TestPostgresASubmissionThatWaitedForTheCloseIsRefused(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, sql := range []string{`SELECT 1 FROM competitions WHERE id = $1 FOR NO KEY UPDATE`,
		`UPDATE competition_submission_settings SET closes_at = clock_timestamp() WHERE competition_id = $1`} {
		if _, err := tx.Exec(ctx, sql, h.id); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := h.submit(h.people["Ada"], link("https://example.com"))
		done <- err
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the submission did not wait: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FROM competitions%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, competition.RefusedClosed) {
		t.Fatalf("after the wait: %v", err)
	}
}
