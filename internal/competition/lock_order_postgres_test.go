package competition_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	holdTicket = `SELECT 1 FROM tickets WHERE id = $1 FOR UPDATE`
	holdEvent  = `SELECT 1 FROM events WHERE id = $1 FOR UPDATE`
	holdSeries = `SELECT 1 FROM competition_series WHERE id = $1 FOR UPDATE`
	holdScore  = `SELECT 1 FROM competition_submissions WHERE id = $1 FOR UPDATE`
	holdUser   = `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`
)

// byID are the two in the order of their ids.
func byID(a, b uuid.UUID) (uuid.UUID, uuid.UUID) {
	if bytes.Compare(a[:], b[:]) > 0 {
		return b, a
	}
	return a, b
}

// inTurn holds the row of hold until first and then second wait for a lock,
// lets them go and answers how they ended.
func inTurn(t *testing.T, pool *pgxpool.Pool, hold string, id uuid.UUID, first, second func() error) (error, error) {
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
	done := [2]chan error{make(chan error, 1), make(chan error, 1)}
	for i, write := range []func() error{first, second} {
		go func() { done[i] <- write() }()
		for deadline, waiting := time.Now().Add(20*time.Second), 0; waiting <= i; time.Sleep(5 * time.Millisecond) {
			if err := pool.QueryRow(ctx, `SELECT count(DISTINCT l.pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid)
				WHERE NOT l.granted AND a.datname = current_database()`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d of the writes wait, not %d", waiting, i+1)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-done[0], <-done[1]
}

// An account's erasure takes its rows in the order everybody else does
// (lockCompetition), so it and a write of an organizer's never wait for each
// other: the one that came first finishes, and the other after it.
func TestPostgresAnErasureTakesItsTurn(t *testing.T) {
	type write struct {
		hold string
		id   uuid.UUID
		do   func() error
		want error
		// first: the write came before the erasure.
		first bool
	}
	leader := uuid.MustParse(agcLeader.ID)
	theirs := player{first: "Org", last: "Lider", email: agcLeader.ID + "@example.test"}
	guestOf := func(t *testing.T, f fixture) uuid.UUID {
		tk, err := f.tickets.Create(t.Context(), ticket.Ticket{EventID: f.event.ID, TicketType: ticket.Guest,
			GuestFirstName: theirs.first, GuestLastName: theirs.last, GuestEmail: theirs.email})
		if err != nil {
			t.Fatal(err)
		}
		return tk.ID
	}
	// onTheirEvent is a write of an Event they published and cancelled.
	onTheirEvent := func(do func(ctx context.Context, events event.Store, id uuid.UUID) error) func(*testing.T, fixture, *pgxpool.Pool) (uuid.UUID, write) {
		return func(t *testing.T, f fixture, pool *pgxpool.Pool) (uuid.UUID, write) {
			if _, err := pool.Exec(t.Context(), `UPDATE events SET status = 'cancelled', cancelled_at = now(), published_by = $2, cancelled_by = $2
				WHERE id = $1`, f.event.ID, leader); err != nil {
				t.Fatal(err)
			}
			return leader, write{hold: holdEvent, id: f.event.ID, first: true, do: func() error { return do(t.Context(), f.events, f.event.ID) }}
		}
	}
	// Each prepares its rows and answers whose account goes and the write.
	for name, prepare := range map[string]func(t *testing.T, f fixture, pool *pgxpool.Pool) (uuid.UUID, write){
		"a publication with them in it": func(t *testing.T, f fixture, _ *pgxpool.Pool) (uuid.UUID, write) {
			c, ada := f.create(t), f.registered(t, "Ada", "Lovelace")
			entrants, err := f.svc.AddEntrants(t.Context(), ykMember, c.ID, []uuid.UUID{ada.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.SetScore(t.Context(), ykMember, c.ID, competition.ScoreInput{EntrantID: entrants[0].ID, Points: pts(5)}); err != nil {
				t.Fatal(err)
			}
			f.run(t, c)
			in := competition.PublishInput{BasedOn: f.preview(t, c.ID).BasedOn}
			return *ada.OwnerID, write{hold: holdCompetition, id: c.ID, do: func() error {
				_, err := f.svc.PublishResult(t.Context(), ykMember, c.ID, in)
				return err
			}}
		},
		"restoring a Competition of an Event they published": func(t *testing.T, f fixture, pool *pgxpool.Pool) (uuid.UUID, write) {
			c, ada := f.create(t), f.registered(t, "Ada", "Lovelace")
			if _, err := f.svc.AddEntrants(t.Context(), ykMember, c.ID, []uuid.UUID{ada.ID}); err != nil {
				t.Fatal(err)
			}
			if err := f.svc.Archive(t.Context(), ykMember, c.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `UPDATE events SET published_by = $2 WHERE id = $1`, f.event.ID, ada.OwnerID); err != nil {
				t.Fatal(err)
			}
			return *ada.OwnerID, write{hold: holdCompetition, id: c.ID, do: func() error {
				_, err := f.svc.Restore(t.Context(), ykMember, c.ID)
				return err
			}}
		},
		"entering their Ticket in a Competition they made": func(t *testing.T, f fixture, _ *pgxpool.Pool) (uuid.UUID, write) {
			c, tk := f.create(t), guestOf(t, f)
			return leader, write{hold: holdTicket, id: tk, want: competition.ErrTicketInvalid, do: func() error {
				_, err := f.svc.AddEntrants(t.Context(), ykMember, c.ID, []uuid.UUID{tk})
				return err
			}}
		},
		"taking their Ticket into a team they made": func(t *testing.T, f fixture, _ *pgxpool.Pool) (uuid.UUID, write) {
			c, err := f.svc.Create(t.Context(), ykMember, f.event.ID, competition.CreateInput{Name: "Takımlar", EntrantMode: competition.ModeTeam})
			if err != nil {
				t.Fatal(err)
			}
			team, err := f.svc.AddTeam(t.Context(), agcLeader, c.ID, "Kediler", []uuid.UUID{f.guest(t, "Linus", "Torvalds").ID})
			if err != nil {
				t.Fatal(err)
			}
			tk := guestOf(t, f)
			return leader, write{hold: holdTicket, id: tk, want: competition.ErrTicketInvalid, do: func() error {
				_, err := f.svc.ChangeTeam(t.Context(), ykMember, c.ID, team.ID, competition.TeamInput{AddTicketIDs: []uuid.UUID{tk}})
				return err
			}}
		},
		"hiding their name in a Series they made": func(t *testing.T, f fixture, _ *pgxpool.Pool) (uuid.UUID, write) {
			f = f.withTeams()
			sr := f.series(t)
			_, entrants := f.week(t, sr.ID, event.Event{}, weekScore{theirs, 5})
			return leader, write{hold: holdTicket, id: entrants[0].Members[0].TicketID, want: competition.ErrPersonUnknown, do: func() error {
				return f.svc.HideSeriesName(t.Context(), ykMember, sr.ID, entrants[0].ID, nil)
			}}
		},
		"moving a Competition between two Series they made": func(t *testing.T, f fixture, _ *pgxpool.Pool) (uuid.UUID, write) {
			f = f.withTeams()
			from, to := byID(f.series(t).ID, f.series(t).ID)
			c, err := f.svc.Create(t.Context(), ykMember, f.event.ID, competition.CreateInput{Name: "AGC Hafta 3"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.SetSeries(t.Context(), ykMember, c.ID, &from); err != nil {
				t.Fatal(err)
			}
			return leader, write{hold: holdSeries, id: from, do: func() error {
				_, err := f.svc.SetSeries(t.Context(), ykMember, c.ID, &to)
				return err
			}}
		},
		"correcting the scores they gave": func(t *testing.T, f fixture, pool *pgxpool.Pool) (uuid.UUID, write) {
			ctx := t.Context()
			c, err := f.svc.Create(ctx, ykMember, f.event.ID, competition.CreateInput{Name: "AGC Hafta 3"})
			if err != nil {
				t.Fatal(err)
			}
			entrants, err := f.svc.AddEntrants(ctx, ykMember, c.ID, []uuid.UUID{f.guest(t, "Ada", "Lovelace").ID, f.guest(t, "Grace", "Hopper").ID})
			if err != nil {
				t.Fatal(err)
			}
			in := competition.ScoresInput{Reason: "Yeniden okundu"}
			for _, e := range entrants {
				score, err := f.svc.SetScore(ctx, agcLeader, c.ID, competition.ScoreInput{EntrantID: e.ID, Points: pts(5)})
				if err != nil {
					t.Fatal(err)
				}
				in.Items = append(in.Items, competition.ScoreItem{EntrantID: e.ID, Points: pts(6), ReplacesID: &score.ID})
			}
			// The correction reads the scores by their index, as in a table of
			// many, and the erasure the table as it lies: there the lower id is
			// last.
			lower, _ := byID(*in.Items[0].ReplacesID, *in.Items[1].ReplacesID)
			if _, err := pool.Exec(ctx, `UPDATE competition_submissions SET recorded_by = recorded_by WHERE id = $1`, lower); err != nil {
				t.Fatal(err)
			}
			byIndex := pool.Config()
			byIndex.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
			byIndex.ConnConfig.RuntimeParams["enable_bitmapscan"] = "off"
			indexed, err := pgxpool.NewWithConfig(ctx, byIndex)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(indexed.Close)
			f.store = competition.NewPostgresStore(indexed)
			f = f.decidedBy(authz.NewAuthorizer(authz.DefaultPolicy()))
			return leader, write{hold: holdScore, id: lower, first: true, do: func() error {
				_, err := f.svc.SetScores(t.Context(), ykMember, c.ID, in)
				return err
			}}
		},
		"saving an Event they published": onTheirEvent(func(ctx context.Context, events event.Store, id uuid.UUID) error {
			e, err := events.Get(ctx, id)
			if err == nil {
				_, err = events.Update(ctx, e)
			}
			return err
		}),
		"copying an Event they published": onTheirEvent(func(ctx context.Context, events event.Store, id uuid.UUID) error {
			_, _, err := events.Copy(ctx, event.CopyPlan{Source: id, Event: event.Event{ID: uuid.New(), Name: "AGC Hafta 4", Location: "YTÜ", OwnerTeam: "AGC"}})
			return err
		}),
		"undoing their cancellation of an Event": onTheirEvent(func(ctx context.Context, events event.Store, id uuid.UUID) error {
			by := uuid.MustParse(ykMember.ID)
			undone, err := events.Uncancel(ctx, id, &by, false)
			if err == nil && !undone {
				return errors.New("still cancelled")
			}
			return err
		}),
		// The erasure has locked the table and waits before its Events.
		"claiming an Event they published for its map": func(t *testing.T, f fixture, pool *pgxpool.Pool) (uuid.UUID, write) {
			if _, err := pool.Exec(t.Context(), `UPDATE events SET published_by = $2, location_lat = 41.0265, location_lng = 28.8895
				WHERE id = $1`, f.event.ID, leader); err != nil {
				t.Fatal(err)
			}
			return leader, write{hold: holdUser, id: leader, do: func() error {
				claim, found, err := media.NewPostgresStore(pool).ClaimNextMap(t.Context(), time.Now().UTC(), uuid.Nil, time.Minute)
				if err == nil && (!found || claim.EventID != f.event.ID) {
					return fmt.Errorf("claimed %+v, %v", claim, found)
				}
				return err
			}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, pool := postgresFixture(t)
			ctx := t.Context()
			of, w := prepare(t, f, pool)
			if _, err := f.users.RequestDeletion(ctx, of, nil); err != nil {
				t.Fatal(err)
			}
			both := []func() error{func() error {
				return user.NewPostgresStore(pool).AnonymizeAccount(ctx, of, time.Now().UTC(), nil)
			}, w.do}
			if w.first {
				slices.Reverse(both)
			}
			erased, wrote := inTurn(t, pool, w.hold, w.id, both[0], both[1])
			if w.first {
				erased, wrote = wrote, erased
			}
			if erased != nil {
				t.Errorf("the erasure: %v", erased)
			}
			if !errors.Is(wrote, w.want) {
				t.Errorf("the write: %v, want %v", wrote, w.want)
			}
			var named int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM competition_result_rows WHERE name_state = 'shown'`).Scan(&named); err != nil || named != 0 {
				t.Errorf("results with their name: %d, %v", named, err)
			}
		})
	}
}
