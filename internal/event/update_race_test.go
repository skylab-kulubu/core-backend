package event_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// meanwhile is Forms answering a form's check: other is what another editor
// does while it is asked.
type meanwhile struct {
	asked int
	other func()
}

func (m *meanwhile) SeesForm(context.Context, authz.Principal, uuid.UUID) error {
	m.asked++
	m.other()
	return nil
}

// Two editors save one Event at once: the first links a form, and while
// Forms is asked the other raises the capacity. Both changes stay; the row
// is not locked meanwhile (the other's save would wait for it for ever). When
// every try meets another's save, the edit is refused and writes nothing.
func updateRaces(t *testing.T, store event.Store) {
	ctx := context.Background()
	forms := &meanwhile{}
	svc := event.NewServiceWithOptions(store, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{FormAccess: forms})
	created, err := store.Create(ctx, event.Event{Name: "Gecekodu", Location: "YTÜ", OwnerTeam: "WEBLAB", Capacity: 100})
	if err != nil {
		t.Fatal(err)
	}
	patch := func(body string) (event.Event, error) {
		return svc.Patch(ctx, copyLeader, created.ID, patchOf(t, body))
	}
	raise := func(capacity int) {
		if _, err := patch(`{"capacity":` + strconv.Itoa(capacity) + `}`); err != nil {
			t.Fatal(err)
		}
	}
	form := formURL(uuid.New())

	forms.other = func() {
		if forms.asked == 1 {
			raise(150)
		}
	}
	saved, err := patch(`{"formUrl":"` + form + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Capacity != 150 || saved.FormURL != form || forms.asked != 2 {
		t.Fatalf("capacity %d form %q, asked %d times; want both changes on the second try", saved.Capacity, saved.FormURL, forms.asked)
	}

	// A body with every field (a PUT) is the later save: its fields stand.
	forms.asked = 0
	forms.other = func() {
		if forms.asked == 1 {
			raise(175)
		}
	}
	saved, err = patch(`{"name":"Gecekodu","location":"YTÜ","ownerTeam":"WEBLAB","capacity":120,"formUrl":"` + formURL(uuid.New()) + `"}`)
	if err != nil || saved.Capacity != 120 {
		t.Fatalf("whole body: %v capacity %d, want 120", err, saved.Capacity)
	}

	forms.asked = 0
	forms.other = func() { raise(200 + forms.asked) }
	if _, err := patch(`{"name":"Başka ad","formUrl":"` + formURL(uuid.New()) + `"}`); !errors.Is(err, event.ErrChanged) || !errors.Is(err, event.ErrConflict) {
		t.Fatalf("another save on every try: %v, want ErrChanged", err)
	}
	got, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Gecekodu" || got.Capacity != 200+forms.asked || forms.asked != 3 {
		t.Fatalf("refused edit: name %q capacity %d after %d tries", got.Name, got.Capacity, forms.asked)
	}
}

func TestUpdateKeepsAnotherEditorsChange(t *testing.T) {
	t.Parallel()
	updateRaces(t, event.NewMemoryStore())
}

func TestPostgresUpdateKeepsAnotherEditorsChange(t *testing.T) {
	updateRaces(t, event.NewPostgresStore(testpostgres.StartMigrated(t)))
}

// A whole Event that leaves a field out keeps the stored value of the try
// that writes, not of the first one.
func TestWholeUpdateKeepsWhatIsStoredNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := event.NewMemoryStore()
	forms := &meanwhile{}
	svc := event.NewServiceWithOptions(store, authz.NewAuthorizer(authz.DefaultPolicy()), event.ServiceOptions{FormAccess: forms})
	created, err := store.Create(ctx, event.Event{Name: "Gecekodu", Location: "YTÜ", OwnerTeam: "WEBLAB", LocationAddress: "Davutpaşa"})
	if err != nil {
		t.Fatal(err)
	}
	forms.other = func() {
		if forms.asked == 1 {
			if _, err := svc.Patch(ctx, copyLeader, created.ID, patchOf(t, `{"locationAddress":"Beşiktaş"}`)); err != nil {
				t.Fatal(err)
			}
		}
	}
	saved, err := svc.Update(ctx, copyLeader, created.ID, event.Event{Name: "Gecekodu", Location: "YTÜ", OwnerTeam: "WEBLAB", FormURL: formURL(uuid.New())})
	if err != nil || saved.LocationAddress != "Beşiktaş" {
		t.Fatalf("%v address %q, want the one stored meanwhile", err, saved.LocationAddress)
	}
}

// An Event may not end before it starts, on create and on an edit of its
// dates; one stored that way can still be edited otherwise.
func TestEventDatesInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := event.NewMemoryStore()
	svc := event.NewService(store, authz.NewAuthorizer(authz.DefaultPolicy()))
	start := time.Date(2027, 5, 15, 15, 0, 0, 0, time.UTC)
	before := start.Add(-time.Minute)
	refused := func(label string, err error) {
		t.Helper()
		var invalid *event.InvalidError
		if !errors.As(err, &invalid) || invalid.Code != "event_dates_invalid" {
			t.Errorf("%s: %v, want event_dates_invalid", label, err)
		}
	}
	in := event.Event{Name: "Gecekodu", Location: "YTÜ", OwnerTeam: "WEBLAB", StartDate: &start, EndDate: &before}
	_, err := svc.Create(ctx, copyLeader, in)
	refused("create", err)

	in.EndDate = &start
	created, err := svc.Create(ctx, copyLeader, in)
	if err != nil {
		t.Fatalf("ends as it starts: %v", err)
	}
	for _, body := range []string{`{"endDate":"2027-05-15T14:59:00Z"}`, `{"startDate":"2027-05-15T15:01:00Z"}`} {
		_, err := svc.Patch(ctx, copyLeader, created.ID, patchOf(t, body))
		refused(body, err)
	}
	if _, err := svc.Patch(ctx, copyLeader, created.ID, patchOf(t, `{"startDate":"2027-05-22T15:00:00Z","endDate":"2027-05-22T17:00:00Z"}`)); err != nil {
		t.Fatalf("postponed: %v", err)
	}
	if _, err := svc.Patch(ctx, copyLeader, created.ID, patchOf(t, `{"endDate":null}`)); err != nil {
		t.Fatalf("no end: %v", err)
	}

	in.ID, in.EndDate = uuid.New(), &before
	old, err := store.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Patch(ctx, copyLeader, old.ID, patchOf(t, `{"name":"Yeni ad","startDate":"2027-05-15T15:00:00Z","endDate":"2027-05-15T14:59:00Z"}`)); err != nil {
		t.Fatalf("dates sent back unchanged: %v", err)
	}
}
