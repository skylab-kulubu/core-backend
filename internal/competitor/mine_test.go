package competitor_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// mineFixture is a person's own list in either store.
type mineFixture struct {
	events event.Store
	store  competitor.Store
	svc    competitor.Service
	me     uuid.UUID
}

func memoryMine(t *testing.T) mineFixture {
	t.Helper()
	events := event.NewMemoryStore()
	f := mineFixture{events: events, store: competitor.NewMemoryStore(events), me: uuid.New()}
	f.svc = competitor.NewService(f.store, events, authz.NewAuthorizer(authz.DefaultPolicy()))
	return f
}

func postgresMine(t *testing.T) (mineFixture, *pgxpool.Pool) {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	f := mineFixture{events: event.NewPostgresStore(pool), store: competitor.NewPostgresStore(pool), me: uuid.New()}
	if _, _, err := user.NewPostgresStore(pool).Upsert(t.Context(), user.User{ID: f.me, Email: "me@example.test", FirstName: "Ada"}); err != nil {
		t.Fatal(err)
	}
	f.svc = competitor.NewService(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	return f, pool
}

func (f mineFixture) event(t *testing.T, name string) event.Event {
	t.Helper()
	start := time.Date(2026, 10, 1, 15, 0, 0, 0, time.UTC)
	ev, err := f.events.Create(t.Context(), event.Event{Name: name, Location: "YTÜ", OwnerTeam: "AGC", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// old is an entry of the old record.
func (f mineFixture) old(t *testing.T, ev event.Event, score *float64, winner bool) competitor.Competitor {
	t.Helper()
	// An entry of its own moment, so that the order is one.
	time.Sleep(2 * time.Millisecond)
	c, err := f.store.Create(t.Context(), competitor.Competitor{UserID: f.me, EventID: ev.ID, Score: score, IsWinner: winner})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// row is what the mobile app reads of one entry, byte for byte: these keys,
// of these types, in this order. score is a JSON number, "" for none, when the
// key is not there. withdrawnAt and withdrawnBy never are: an entry that was
// taken back is not in the list.
func (f mineFixture) row(t *testing.T, id uuid.UUID, ev event.Event, score string, winner bool, created, updated time.Time) string {
	t.Helper()
	got, err := f.events.Get(t.Context(), ev.ID)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := json.Marshal(got.Resource())
	if err != nil {
		t.Fatal(err)
	}
	if score != "" {
		score = `"score":` + score + `,`
	}
	return fmt.Sprintf(`{"id":%q,"userId":%q,"eventId":%q,"event":%s,%s"isWinner":%t,"createdAt":%q,"updatedAt":%q}`,
		id, f.me, ev.ID, resource, score, winner, created.Format(time.RFC3339Nano), updated.Format(time.RFC3339Nano))
}

// wantMine compares the person's whole answer.
func (f mineFixture) wantMine(t *testing.T, what string, want ...string) {
	t.Helper()
	list, err := f.svc.Mine(t.Context(), authz.Principal{ID: f.me.String()})
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	got, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if want := "[" + strings.Join(want, ",") + "]"; string(got) != want {
		t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
	}
}

func TestServiceMineKeepsItsShape(t *testing.T) {
	t.Parallel()
	runMineShape(t, memoryMine(t))
}

func TestPostgresMineKeepsItsShape(t *testing.T) {
	f, _ := postgresMine(t)
	runMineShape(t, f)
}

// GET /v1/competitors/me is read by published versions of the mobile app: its
// keys, types and order (the first entry first) do not change.
func runMineShape(t *testing.T, f mineFixture) {
	t.Helper()
	ctx := t.Context()
	f.wantMine(t, "nothing entered")
	one, two, three := f.event(t, "Kazanılan"), f.event(t, "Puanlı"), f.event(t, "Puansız")
	won := f.old(t, one, new(50.5), true)
	scored := f.old(t, two, new(40.0), false)
	entered := f.old(t, three, nil, false)
	rows := []string{
		f.row(t, won.ID, one, "50.5", true, won.CreatedAt, won.UpdatedAt),
		f.row(t, scored.ID, two, "40", false, scored.CreatedAt, scored.UpdatedAt),
		f.row(t, entered.ID, three, "", false, entered.CreatedAt, entered.UpdatedAt),
	}
	f.wantMine(t, "three entries", rows...)

	if err := f.store.Withdraw(ctx, scored.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.events.Archive(ctx, three.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.wantMine(t, "one taken back, one of an archived event", rows[0])
}
