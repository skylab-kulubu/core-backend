package competition_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Two organizers publish the same preview at once: one version is written,
// the other learns that the result is not the one it saw.
func TestPostgresConcurrentPublicationsOneWins(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c, _ := f.scoredEntrants(t, 60, 50)
	f.run(t, c)
	basedOn := f.preview(t, c.ID).BasedOn
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = f.svc.PublishResult(ctx, agcLeader, c.ID, competition.PublishInput{BasedOn: basedOn, Reason: "Aynı anda"})
		})
	}
	wg.Wait()
	published := 0
	for _, err := range errs {
		if err == nil {
			published++
		} else if !errors.Is(err, competition.ErrResultChanged) {
			t.Errorf("the other publication: %v", err)
		}
	}
	var versions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_results WHERE competition_id = $1`, c.ID).Scan(&versions); err != nil ||
		versions != 1 || published != 1 {
		t.Fatalf("versions %d, published %d, %v", versions, published, err)
	}
}

// An erased account loses its name in every version, through the real path
// (deletion request, then anonymization); the place and score stay, and the
// result is not an unpublished change for it. The next version does not
// bring the name back.
func TestPostgresAnonymizationErasesThePublishedName(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	ada, linus := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds")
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
	correct := func(points float64) {
		t.Helper()
		current := latest(t, f, c.ID, added[1].ID)
		if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[1].ID, ReplacesID: &current.ID, Points: pts(points), Reason: "Yanlış"}); err != nil {
			t.Fatal(err)
		}
	}
	correct(65)
	f.publish(t, c.ID, "Puan düzeltildi")

	users := user.NewPostgresStore(pool)
	if _, err := users.RequestDeletion(ctx, *ada.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, *ada.OwnerID, time.Now().UTC(), nil); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	erased := func(version int) {
		t.Helper()
		rows := f.result(t, c.ID, version).Rows
		if rows[0].EntrantID != added[0].ID || rows[0].NameState != competition.NameErased || rows[0].DisplayName != user.DeletedDisplayName ||
			rows[0].Rank != 1 || rows[0].Score != pts(80) || rows[1].DisplayName != "Linus Torvalds" {
			t.Errorf("version %d: %+v", version, rows)
		}
	}
	erased(1)
	erased(2)
	var named int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_result_rows WHERE display_name LIKE '%Ada%'`).Scan(&named); err != nil || named != 0 {
		t.Errorf("rows with the name %d, %v", named, err)
	}
	if f.get(t, c.ID).UnpublishedChanges {
		t.Error("an erased name is an unpublished change")
	}
	correct(70)
	f.publish(t, c.ID, "Puan düzeltildi")
	erased(3)
}

// The person's own list shows their place in the last version, and not once
// the Competition is cancelled.
func TestServiceMyResult(t *testing.T) {
	t.Parallel()
	runMyResult(t, newFixture(t, memoryStore))
}

func TestPostgresMyResult(t *testing.T) {
	f, _ := postgresFixture(t)
	runMyResult(t, f)
}

func runMyResult(t *testing.T, f fixture) {
	t.Helper()
	ctx := t.Context()
	ada, linus := f.registered(t, "Ada", "Lovelace"), f.registered(t, "Linus", "Torvalds")
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{ada.ID, linus.ID})
	if err != nil {
		t.Fatal(err)
	}
	score, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, Points: pts(50.5)})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	mine := func(owner *uuid.UUID) *competition.MyResult {
		t.Helper()
		list, err := f.svc.Mine(ctx, authz.Principal{ID: owner.String()})
		if err != nil || len(list) != 1 {
			t.Fatalf("mine %+v %v", list, err)
		}
		return list[0].Result
	}
	if got := mine(ada.OwnerID); got != nil {
		t.Errorf("before a publication: %+v", got)
	}
	f.publish(t, c.ID, "")
	if got := mine(ada.OwnerID); got == nil || got.Rank != 1 || got.Score != "50.5" || got.Entrants != 1 || got.Version != 1 || got.PublishedAt.IsZero() {
		t.Errorf("published: %+v", got)
	}
	if got := mine(linus.OwnerID); got != nil {
		t.Errorf("not in the result: %+v", got)
	}
	// A correction shows once it is published.
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: added[0].ID, ReplacesID: &score.ID, Points: pts(40), Reason: "Yanlış"}); err != nil {
		t.Fatal(err)
	}
	if got := mine(ada.OwnerID); got == nil || got.Score != "50.5" {
		t.Errorf("an unpublished correction: %+v", got)
	}
	f.publish(t, c.ID, "Puan düzeltildi")
	if got := mine(ada.OwnerID); got == nil || got.Score != "40" || got.Version != 2 {
		t.Errorf("the correction: %+v", got)
	}
	if _, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Geçersiz"); err != nil {
		t.Fatal(err)
	}
	if got := mine(ada.OwnerID); got != nil {
		t.Errorf("cancelled: %+v", got)
	}
}
