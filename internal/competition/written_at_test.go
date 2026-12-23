package competition_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
)

// Rows a write of a score waits for.
const (
	holdCompetition = `SELECT 1 FROM competitions WHERE id = $1 FOR NO KEY UPDATE`
	holdScores      = `SELECT 1 FROM competition_submissions WHERE competition_id = $1 FOR UPDATE`
)

// waited runs write while another transaction holds the rows of hold: the
// write began before change and got its turn after it. It returns a moment
// between the two.
func waited(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, hold, change string, write func() error) time.Time {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // committed below
	if _, err := tx.Exec(ctx, hold, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	for deadline, waiting := time.Now().Add(20*time.Second), false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a USING (pid)
			WHERE NOT l.granted AND a.datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting && time.Now().After(deadline) {
			t.Fatal("the write did not wait")
		}
	}
	if change != "" {
		if _, err := tx.Exec(ctx, change, id); err != nil {
			t.Fatal(err)
		}
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return at
}

// Every write to the ledger is of the moment it got the Competition's row,
// not of when it began: what it adds and what it takes back have one moment,
// later than whatever it waited for.
func TestPostgresLedgerMomentIsAfterTheWait(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID, f.guest(t, "Grace", "Hopper").ID, f.guest(t, "Alan", "Turing").ID))
	if err != nil {
		t.Fatal(err)
	}
	pr := f.problems(t, 1)
	moments := func(id uuid.UUID) map[string]time.Time {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT 'entry ' || s.id || m.what, m.at FROM competition_submissions s, LATERAL (VALUES (' recorded', s.recorded_at), (' revoked', s.revoked_at),
				(' occurred', CASE WHEN s.source = 'manual' AND s.item_id IS NULL THEN s.occurred_at END)) m (what, at) WHERE s.competition_id = $1
			UNION ALL SELECT 'adjustment ' || a.id || m.what, m.at FROM competition_adjustments a, LATERAL (VALUES (' recorded', a.recorded_at),
				(' revoked', a.revoked_at), (' occurred', a.occurred_at)) m (what, at) WHERE a.competition_id = $1
			UNION ALL SELECT 'import ' || i.id || m.what, m.at FROM competition_imports i, LATERAL (VALUES (' recorded', i.recorded_at),
				(' revoked', i.revoked_at)) m (what, at) WHERE i.competition_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Time{}
		var what string
		var at *time.Time
		if _, err := pgx.ForEachRow(rows, []any{&what, &at}, func() error {
			if at != nil {
				out[what] = *at
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	var entry competition.Entry
	var adjusted competition.Adjustment
	var made competition.Import
	file := competition.ImportInput{Format: competition.ImportCSV, File: []byte("ad;puan\nAlan Turing;30")}
	file.BasedOn = f.previewImport(t, c.ID, file).BasedOn
	for _, w := range []struct {
		name  string
		id    uuid.UUID
		n     int
		write func() (err error)
	}{
		{"a score", c.ID, 2, func() (err error) {
			entry, err = f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(10)})
			return err
		}},
		{"a correction", c.ID, 3, func() (err error) {
			entry, err = f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, ReplacesID: &entry.ID, Points: pts(11), Reason: "Düzeltme"})
			return err
		}},
		{"several scores", c.ID, 5, func() error {
			got, err := f.svc.SetScores(ctx, agcLeader, c.ID, competition.ScoresInput{Reason: "Düzeltme", Items: []competition.ScoreItem{
				{EntrantID: entrants[0].ID, ReplacesID: &entry.ID, Points: pts(12)}, {EntrantID: entrants[1].ID, Points: pts(20)}}})
			if err == nil {
				entry = got[0]
			}
			return err
		}},
		{"a revocation", c.ID, 1, func() error {
			_, err := f.svc.Revoke(ctx, agcLeader, c.ID, entry.ID, "Yanlış")
			return err
		}},
		{"a restored score", c.ID, 2, func() error {
			_, err := f.svc.RestoreEntry(ctx, agcLeader, c.ID, entry.ID, nil, "Doğruymuş")
			return err
		}},
		{"an adjustment", c.ID, 2, func() (err error) {
			adjusted, err = f.svc.Adjust(ctx, agcLeader, c.ID, competition.AdjustmentInput{EntrantID: entrants[0].ID, Kind: competition.AdjustmentBonus, Points: new(pts(5)), Reason: "Bonus"})
			return err
		}},
		{"a revoked adjustment", c.ID, 1, func() error {
			_, err := f.svc.RevokeAdjustment(ctx, agcLeader, c.ID, adjusted.ID, "Yanlış")
			return err
		}},
		{"an import", c.ID, 2, func() (err error) {
			made, err = f.svc.ImportResults(ctx, agcLeader, c.ID, file)
			return err
		}},
		{"an import taken back", c.ID, 2, func() error {
			_, err := f.svc.RevertImport(ctx, agcLeader, c.ID, made.ID, "Yanlış dosya")
			return err
		}},
		{"a verdict", pr.id, 1, func() error {
			_, err := f.svc.AddVerdict(ctx, agcLeader, pr.id, pr.stage, competition.VerdictInput{EntrantID: pr.entrants[0], ItemID: pr.a.ID, Verdict: scoring.Accepted, OccurredAt: minute(5)})
			return err
		}},
	} {
		before := moments(w.id)
		turn := waited(t, pool, w.id, holdCompetition, "", w.write)
		var one time.Time
		n := 0
		for what, at := range moments(w.id) {
			if _, old := before[what]; old {
				continue
			}
			n++
			if at.Before(turn) {
				t.Errorf("%s: %s %s before its turn", w.name, what, turn.Sub(at))
			}
			if one.IsZero() {
				one = at
			}
			if !at.Equal(one) {
				t.Errorf("%s: %s at %s, another at %s", w.name, what, at, one)
			}
		}
		if n != w.n {
			t.Errorf("%s: %d moments, want %d", w.name, n, w.n)
		}
	}
}

// A score that waited for the closing came after it: the table stays as it
// was last seen, the row it replaced in it.
func TestPostgresScoreThatWaitedForTheClosing(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(10)}); err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	f.show(t, c, competition.StageInput{Visibility: new(competition.VisibilityLive)})
	wantSeen(t, "running", f.seen(t, c.Slug), "live: 1 Ada Lovelace 10")
	waited(t, pool, c.ID, holdCompetition, `UPDATE competitions SET status = 'closed', closed_at = clock_timestamp() WHERE id = $1`, func() error {
		_, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(99), Reason: "Düzeltme"})
		return err
	})
	wantSeen(t, "closed", f.seen(t, c.Slug), "ended: 1 Ada Lovelace 10")
	if board, err := f.svc.Leaderboard(ctx, agcLeader, c.ID); err != nil || *board.Rows[0].Score != pts(99) || !board.AheadOfPublic {
		t.Errorf("the organizers' table %+v %v", board, err)
	}
}

// Two who write a score hold the Competition's row together, and the second
// waits for the live score: what it writes is later than whatever it waited
// for, so no moment has two scores live.
func TestPostgresScoreThatWaitedForTheLiveOne(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	c := f.create(t)
	entrants, err := f.svc.AddEntrants(ctx, agcLeader, c.ID, ids(f.guest(t, "Ada", "Lovelace").ID))
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(10)})
	if err != nil {
		t.Fatal(err)
	}
	var second competition.Entry
	turn := waited(t, pool, c.ID, holdScores, "", func() (err error) {
		second, err = f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(20), Reason: "Düzeltme"})
		return err
	})
	if second.RecordedAt.Before(turn) {
		t.Errorf("recorded %s before its turn", turn.Sub(second.RecordedAt))
	}
	rows, err := f.svc.Entries(ctx, agcLeader, c.ID)
	if err != nil || len(rows) != 2 || rows[0].ID != first.ID || rows[0].RevokedAt == nil || !rows[0].RevokedAt.Equal(second.RecordedAt) {
		t.Errorf("rows %+v %v", rows, err)
	}
}
