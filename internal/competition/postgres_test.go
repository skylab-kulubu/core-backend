package competition_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// postgresFixture is the same AGC Event in PostgreSQL, with the organizers
// the tests act as written as users (actor columns reference them).
func postgresFixture(t *testing.T) (fixture, *pgxpool.Pool) {
	t.Helper()
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	users := user.NewPostgresStore(pool)
	for _, id := range []string{agcLeader.ID, agcMember.ID, ykMember.ID} {
		if _, _, err := users.Upsert(ctx, user.User{ID: uuid.MustParse(id), Email: id + "@example.test", FirstName: "Org"}); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixtureWith(t, event.NewPostgresStore(pool), ticket.NewPostgresStore(pool), users,
		func(event.Store, ticket.Store, userStore) competition.Store {
			return competition.NewPostgresStore(pool)
		})
	return f, pool
}

// The service's whole scoring scenario, on PostgreSQL.
func TestPostgresManualScoresAndLeaderboard(t *testing.T) {
	f, _ := postgresFixture(t)
	runManualScores(t, f)
}

func TestPostgresEntrantsAreTicketsOfTheEventOnce(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	// The database's same-Event guard uses the service's generic Ticket
	// refusal even when a Ticket disappears after validation.
	_, err := f.store.AddIndividuals(ctx, c.ID, []uuid.UUID{uuid.New()}, nil)
	wantInvalidReason(t, err, competition.ErrTicketInvalid)
	ada := f.registered(t, "Ada", "Lovelace")
	grace := f.guest(t, "Grace", "Hopper")
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{ada.ID, grace.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[0].DisplayName != "Ada Lovelace" || added[1].DisplayName != "Grace Hopper" ||
		added[1].Members[0].TicketType != ticket.Guest {
		t.Fatalf("added %+v", added)
	}
	// All or none: a taken Ticket in the batch writes nothing.
	linus := f.guest(t, "Linus", "Torvalds")
	if _, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{linus.ID, grace.ID}); !errors.Is(err, competition.ErrTicketTaken) {
		t.Fatalf("taken: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_entrants WHERE competition_id = $1`, c.ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("entrants after the refused batch = %d, %v", n, err)
	}
	// The same Ticket may be an Entrant of another Competition of the Event.
	other := f.create(t)
	if _, err := f.svc.AddEntrants(ctx, agcLeader, other.ID, []uuid.UUID{grace.ID}); err != nil {
		t.Fatalf("other competition: %v", err)
	}
	// Two organizers adding the same Ticket at once: one wins.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{linus.ID})
		}()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !(errors.Is(errs[0], competition.ErrTicketTaken) || errors.Is(errs[1], competition.ErrTicketTaken)) {
		t.Fatalf("concurrent adds: %v, %v", errs[0], errs[1])
	}
	// A deleted account's name is no longer shown.
	if _, err := f.users.RequestDeletion(ctx, *ada.OwnerID, nil); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Entrants(ctx, agcLeader, c.ID)
	if err != nil || list[0].DisplayName != user.DeletedDisplayName || list[1].DisplayName != "Grace Hopper" {
		t.Fatalf("entrants %+v %v", list, err)
	}
}

func TestPostgresCompetitionLifecycle(t *testing.T) {
	f, _ := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	if _, err := f.svc.Open(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Open(ctx, agcLeader, c.ID); !errors.Is(err, competition.ErrStatus) {
		t.Fatalf("open twice: %v", err)
	}
	got, err := f.svc.Cancel(ctx, agcLeader, c.ID, "Ertelendi")
	if err != nil || got.Status != competition.StatusCancelled || got.CancelReason != "Ertelendi" || got.OwnerTeam != "AGC" {
		t.Fatalf("cancel %+v %v", got, err)
	}
	if err := f.svc.Archive(ctx, agcLeader, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, agcLeader, c.ID); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("archived get: %v", err)
	}
	restored, err := f.svc.Restore(ctx, agcLeader, c.ID)
	if err != nil || restored.ArchivedAt != nil || len(restored.Stages) != 1 {
		t.Fatalf("restore %+v %v", restored, err)
	}
}

// Account erasure detaches an organizer from every competition record it
// acted on, as from every other audit actor (docs/account-lifecycle.md),
// through the real path: deletion request, then anonymization. The scores
// stay.
func TestPostgresAnonymizationDetachesCompetitionActors(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	users := user.NewPostgresStore(pool)
	organizerID := uuid.New()
	if _, _, err := users.Upsert(ctx, user.User{ID: organizerID, Email: "organizer@example.test", FirstName: "Org"}); err != nil {
		t.Fatal(err)
	}
	organizer := agcLeader
	organizer.ID = organizerID.String()

	c, err := f.svc.Create(ctx, organizer, f.event.ID, competition.CreateInput{Name: "AGC Hafta 4"})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := f.svc.Create(ctx, organizer, f.event.ID, competition.CreateInput{Name: "Yanlış açıldı"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Archive(ctx, organizer, archived.ID); err != nil {
		t.Fatal(err)
	}
	added, err := f.svc.AddEntrants(ctx, organizer, c.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID})
	if err != nil {
		t.Fatal(err)
	}
	entrant := added[0].ID
	first, err := f.svc.SetScore(ctx, organizer, c.ID, competition.ScoreInput{EntrantID: entrant, Points: pts(30)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, organizer, c.ID, competition.ScoreInput{EntrantID: entrant, ReplacesID: &first.ID, Points: pts(60), Reason: "Bonus"}); err != nil {
		t.Fatal(err)
	}
	corrected := latest(t, f, c.ID, entrant)
	if _, err := f.svc.SetScores(ctx, organizer, c.ID, competition.ScoresInput{
		Items:      []competition.ScoreItem{{EntrantID: entrant, Points: pts(70), ReplacesID: &corrected.ID}},
		Reason:     "Yeniden okundu",
		RequestKey: "toplu",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO competition_adjustments (id, competition_id, stage_id, entrant_id, kind, value, reason, recorded_by, revoked_at, revoked_by, revoke_reason)
		VALUES ($1, $2, $3, $4, 'bonus', 1000, 'Bonus', $5, now(), $5, 'Yanlış')`, uuid.New(), c.ID, c.Stages[0].ID, entrant, organizerID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Withdraw(ctx, organizer, c.ID, entrant, "Gelemedi"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Reinstate(ctx, organizer, c.ID, entrant, "Geldi"); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	c, err = f.svc.AddStage(ctx, organizer, c.ID, competition.AddStageInput{Name: "Final"})
	if err != nil {
		t.Fatal(err)
	}
	passed, err := f.svc.Advance(ctx, organizer, c.ID, c.Stages[0].ID, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(1), Reason: "İlk 1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RevokeAdvancement(ctx, organizer, c.ID, passed.ID, "Yanlış sayı"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ArchiveStage(ctx, organizer, c.ID, c.Stages[1].ID, "Final olmayacak"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PublishResult(ctx, organizer, c.ID, competition.PublishInput{BasedOn: f.preview(t, c.ID).BasedOn}); err != nil {
		t.Fatal(err)
	}
	const references = `SELECT
		(SELECT count(*) FROM competitions WHERE created_by = $1 OR archived_by = $1)
		+ (SELECT count(*) FROM competition_audit_events WHERE actor_id = $1)
		+ (SELECT count(*) FROM competition_entrants WHERE created_by = $1)
		+ (SELECT count(*) FROM competition_entrants WHERE status_changed_by = $1)
		+ (SELECT count(*) FROM competition_submissions WHERE recorded_by = $1 OR revoked_by = $1)
		+ (SELECT count(*) FROM competition_adjustments WHERE recorded_by = $1 OR revoked_by = $1)
		+ (SELECT count(*) FROM competition_advancements WHERE recorded_by = $1 AND revoked_by = $1)
		+ (SELECT count(*) FROM competition_results WHERE published_by = $1)`
	var before int
	if err := pool.QueryRow(ctx, references, organizerID).Scan(&before); err != nil || before != 21 {
		t.Fatalf("rows naming the organizer before = %d, %v", before, err)
	}

	if _, err := users.RequestDeletion(ctx, organizerID, nil); err != nil {
		t.Fatal(err)
	}
	if err := users.AnonymizeAccount(ctx, organizerID, time.Now().UTC(), nil); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	var after int
	if err := pool.QueryRow(ctx, references, organizerID).Scan(&after); err != nil || after != 0 {
		t.Fatalf("rows naming the organizer after anonymization = %d, %v", after, err)
	}
	entries, err := f.svc.Entries(ctx, ykMember, c.ID)
	if err != nil || len(entries) != 3 {
		t.Fatalf("entries %+v %v", entries, err)
	}
	for _, e := range entries {
		if e.RecordedBy != nil || e.RevokedBy != nil {
			t.Errorf("entry still names an actor: %+v", e)
		}
	}
	history, err := f.svc.History(ctx, ykMember, c.ID)
	if err != nil || len(history) != 11 || history[0].ActorID != nil || history[0].ActorName != user.DeletedDisplayName ||
		history[0].Basis != "leader" {
		t.Fatalf("history %+v %v", history, err)
	}
	advancements, err := f.svc.Advancements(ctx, ykMember, c.ID)
	if err != nil || len(advancements) != 1 || advancements[0].RecordedBy != nil || advancements[0].RevokedBy != nil ||
		advancements[0].Reason != "İlk 1" || advancements[0].Basis != "leader" || !slices.Equal(advancements[0].EntrantIDs, []uuid.UUID{entrant}) {
		t.Fatalf("advancements %+v %v", advancements, err)
	}
	board, err := f.svc.Leaderboard(ctx, ykMember, c.ID)
	if err != nil || len(board.Rows) != 1 || board.Rows[0].Score == nil || *board.Rows[0].Score != pts(70) {
		t.Fatalf("board %+v %v", board, err)
	}
}

// An erased account leaves the advancements it wrote or took back, one side of
// a row alone too, and one it advanced in: that row names the Entrant, who is
// "Silinmiş kullanıcı" from then on.
func TestPostgresAnonymizationKeepsTheAdvancements(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	users := user.NewPostgresStore(pool)
	organizer := agcLeader
	organizer.ID = f.registered(t, "Org", "Kişi").OwnerID.String()
	s := f.several(t, "Ada", "Bora")
	s.score(t, s.first, "Ada 30, Bora 20")
	advance := func(by authz.Principal) competition.Advancement {
		t.Helper()
		made, err := s.svc.Advance(ctx, by, s.id, s.first, competition.AdvanceInput{Rule: competition.AdvanceTopN, N: new(2), Reason: "İlk 2"})
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	revoke := func(by authz.Principal, id uuid.UUID) {
		t.Helper()
		if _, err := s.svc.RevokeAdvancement(ctx, by, s.id, id, "Yanlış sayı"); err != nil {
			t.Fatal(err)
		}
	}
	wrote := advance(organizer)
	revoke(agcLeader, wrote.ID)
	took := advance(agcLeader)
	revoke(organizer, took.ID)
	stands := advance(organizer)
	s.score(t, s.final, "Ada 9, Bora 5")

	for _, id := range []uuid.UUID{uuid.MustParse(organizer.ID), uuid.MustParse(s.people["Ada"].ID)} {
		if _, err := users.RequestDeletion(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := users.AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
			t.Fatalf("anonymize: %v", err)
		}
	}
	list, err := s.svc.Advancements(ctx, agcLeader, s.id)
	if err != nil || len(list) != 3 {
		t.Fatalf("advancements %+v, %v", list, err)
	}
	other := uuid.MustParse(agcLeader.ID)
	for i, want := range []struct {
		id      uuid.UUID
		by, off *uuid.UUID
	}{{stands.ID, nil, nil}, {took.ID, &other, nil}, {wrote.ID, nil, &other}} {
		got := list[i]
		if got.ID != want.id || !sameID(got.RecordedBy, want.by) || !sameID(got.RevokedBy, want.off) || got.Basis != "leader" || s.named(got.EntrantIDs) != "Ada Bora" {
			t.Errorf("advancement %d: %+v", i, got)
		}
	}
	var names []string
	for _, row := range s.board(t, s.final).Rows {
		names = append(names, row.DisplayName)
	}
	if want := []string{user.DeletedDisplayName, "Bora Işık"}; !slices.Equal(names, want) {
		t.Errorf("the final has %q", names)
	}
}

func sameID(a, b *uuid.UUID) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// Two organizers writing the same cell: exactly one write lands, the others
// learn the score changed under them; none asks for a reason and overwrites
// a score its writer never saw.
func TestPostgresConcurrentScoreWritesOneWins(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	added, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID})
	if err != nil {
		t.Fatal(err)
	}
	entrant := added[0].ID
	race := func(in competition.ScoreInput) (ok, changed int, written competition.Entry) {
		t.Helper()
		const writers = 12
		var wg sync.WaitGroup
		var mu sync.Mutex
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := in
				w.Points = pts(float64(30 + i))
				e, err := f.svc.SetScore(ctx, agcLeader, c.ID, w)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					ok++
					written = e
				case errors.Is(err, competition.ErrScoreChanged):
					changed++
				default:
					t.Errorf("writer %d: %v", i, err)
				}
			}()
		}
		wg.Wait()
		return ok, changed, written
	}
	live := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_submissions WHERE entrant_id = $1 AND revoked_at IS NULL`, entrant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ok, changed, first := race(competition.ScoreInput{EntrantID: entrant})
	if ok != 1 || changed != 11 || live() != 1 {
		t.Fatalf("first writes: ok=%d changed=%d live=%d", ok, changed, live())
	}
	ok, changed, _ = race(competition.ScoreInput{EntrantID: entrant, ReplacesID: &first.ID, Reason: "Düzeltme"})
	if ok != 1 || changed != 11 || live() != 1 {
		t.Fatalf("corrections: ok=%d changed=%d live=%d", ok, changed, live())
	}
}

// The service reads the Series first; one archived or gone by the time the
// store writes takes no Competition in.
func TestPostgresASeriesThatIsGoneTakesNoCompetition(t *testing.T) {
	f, _ := postgresFixture(t)
	ctx := t.Context()
	c, archived := f.create(t), f.series(t).ID
	if err := f.svc.ArchiveSeries(ctx, agcLeader, archived); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]uuid.UUID{"archived": archived, "gone": uuid.New()} {
		if _, err := f.store.SetSeries(ctx, c.ID, nil, &id, audit.Actor{}); !errors.Is(err, competition.ErrSeriesNotFound) {
			t.Errorf("into a series that is %s: %v", name, err)
		}
	}
	if got, err := f.store.Get(ctx, c.ID); err != nil || got.SeriesID != nil {
		t.Errorf("the Competition afterwards: %+v, %v", got, err)
	}
}
