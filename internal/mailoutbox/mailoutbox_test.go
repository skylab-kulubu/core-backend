package mailoutbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// memStore is a Store in memory: claimed rows wait for their Finish.
type memStore struct {
	mu       sync.Mutex
	rows     []Row
	kinds    [][]Kind
	finished map[uuid.UUID]finish
	// finishErr is what Finish returns, expired what Purge says it expired.
	finishErr error
	expired   int64
}

type finish struct {
	outcome Outcome
	code    string
	retryIn time.Duration
}

func (s *memStore) Claim(_ context.Context, kinds []Kind, limit int, _ time.Duration) ([]Row, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, kinds)
	var out []Row
	for _, r := range s.rows {
		if len(out) == limit {
			break
		}
		r.ClaimToken = uuid.New()
		out = append(out, r)
	}
	s.rows = s.rows[len(out):]
	return out, nil
}

func (s *memStore) Finish(_ context.Context, id, _ uuid.UUID, outcome Outcome, code string, retryIn time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished == nil {
		s.finished = map[uuid.UUID]finish{}
	}
	s.finished[id] = finish{outcome, code, retryIn}
	return s.finishErr
}

func (s *memStore) Purge(context.Context, time.Duration) (int64, int64, error) {
	return s.expired, 0, nil
}

// answer is a Deliverer that answers err and records the keys it was given.
type answer struct {
	err  error
	keys []string
}

func (a *answer) DeliverMail(_ context.Context, _ uuid.UUID, key string) error {
	a.keys = append(a.keys, key)
	return a.err
}

// Each answer of a Deliverer settles the row as the outbox's rule says:
// sent, skipped, refused for good (counted), or due again with backoff, and
// expired (counted) once the retry window or the key limit has passed.
func TestWorkerSettlesEveryAnswer(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		err      error
		attempts int
		first    time.Time
		want     finish
		gaveUp   outbox.Reason
	}{
		{"sent", nil, 1, now, finish{Sent, "", 0}, ""},
		{"nothing owed", ErrNothingToSend, 1, now, finish{Skipped, "", 0}, ""},
		{"turned off", ErrUnconfigured, 1, now, finish{Skipped, "mail_unconfigured", 0}, ""},
		{"key reused", &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "mail_task.idempotency_key_reused"}, 2, now, finish{Sent, "key_reused", 0}, ""},
		{"refused", &mail.SendError{Status: http.StatusBadRequest}, 1, now, finish{Refused, "skynotify_400", 0}, outbox.Refused},
		{"down, first try", &mail.SendError{Status: http.StatusServiceUnavailable}, 1, now, finish{"", "skynotify_503", time.Minute}, ""},
		{"down, fourth try", &mail.SendError{Status: http.StatusServiceUnavailable}, 4, now.Add(-time.Hour), finish{"", "skynotify_503", 8 * time.Minute}, ""},
		{"unreachable", &mail.SendError{}, 3, now, finish{"", "skynotify_unreachable", 4 * time.Minute}, ""},
		{"own failure", errors.New("database"), 1, now, finish{"", "failed", time.Minute}, ""},
		{"past the window", &mail.SendError{Status: http.StatusBadGateway}, 30, now.Add(-24 * time.Hour), finish{Expired, "skynotify_502", 0}, outbox.Expired},
		{"past the key limit", nil, 40, now.Add(-49 * time.Hour), finish{Expired, "expired", 0}, outbox.Expired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := uuid.New()
			// The times are the database's: the claim's now and the first try.
			store := &memStore{rows: []Row{{ID: id, Kind: KindConsentConfirmation, Ref: uuid.New(), Attempts: c.attempts, FirstTriedAt: c.first, ClaimedAt: now}}}
			deliverer := &answer{err: c.err}
			w := NewWorker(store, map[Kind]Deliverer{KindConsentConfirmation: deliverer}, nil)
			before := map[outbox.Reason]int64{outbox.Expired: outbox.GivenUp(outbox.MailOutbox, outbox.Expired), outbox.Refused: outbox.GivenUp(outbox.MailOutbox, outbox.Refused)}
			if n, err := w.Pass(context.Background(), Batch); err != nil || n != 1 {
				t.Fatalf("pass %d %v", n, err)
			}
			got := store.finished[id]
			if got != c.want {
				t.Fatalf("settled %+v, want %+v", got, c.want)
			}
			if c.want.code != "expired" && (len(deliverer.keys) != 1 || deliverer.keys[0] != IdempotencyKey(KindConsentConfirmation, id)) {
				t.Fatalf("keys %v", deliverer.keys)
			}
			for _, reason := range []outbox.Reason{outbox.Expired, outbox.Refused} {
				want := before[reason]
				if reason == c.gaveUp {
					want++
				}
				if got := outbox.GivenUp(outbox.MailOutbox, reason); got != want {
					t.Fatalf("given up %s %d, want %d", reason, got, want)
				}
			}
		})
	}
}

// A row this worker did not settle is not counted as given up: a replaced
// row's mail is owed by the new one, a lost row's by whoever claimed it.
func TestWorkerCountsOnlyWhatItSettles(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	refused := &answer{err: &mail.SendError{Status: http.StatusBadRequest}}
	tooLate := &answer{err: &mail.SendError{}}
	for _, tc := range []struct {
		settled   error
		deliverer *answer
		reason    outbox.Reason
		counted   int64
	}{
		{nil, refused, outbox.Refused, 1}, {nil, tooLate, outbox.Expired, 1},
		{ErrSuperseded, refused, outbox.Refused, 0}, {ErrSuperseded, tooLate, outbox.Expired, 0},
		{ErrLeaseLost, refused, outbox.Refused, 0}, {errors.New("database"), refused, outbox.Refused, 0},
	} {
		store := &memStore{finishErr: tc.settled, rows: []Row{{ID: uuid.New(), Kind: KindProblemAnswered, Ref: uuid.New(), Attempts: 30,
			FirstTriedAt: now.Add(-24 * time.Hour), ClaimedAt: now, answerDeadline: time.Now().Add(time.Hour), answerLeaseDeadline: time.Now().Add(time.Hour)}}}
		before := outbox.GivenUp(outbox.MailOutbox, tc.reason)
		if n, err := NewWorker(store, map[Kind]Deliverer{KindProblemAnswered: tc.deliverer}, nil).Pass(t.Context(), Batch); err != nil || n != 1 || len(store.finished) != 1 {
			t.Fatalf("pass: %d %v", n, err)
		}
		if got := outbox.GivenUp(outbox.MailOutbox, tc.reason) - before; got != tc.counted {
			t.Errorf("Finish answered %v: %s counted %d times, want %d", tc.settled, tc.reason, got, tc.counted)
		}
	}
}

// No worker tries the rows the clean-up expires: it counts them and writes one
// line, and none when there is nothing to say.
func TestWorkerCountsWhatTheCleanUpExpires(t *testing.T) {
	for _, expired := range []int64{0, 3} {
		var lines []string
		w := NewWorker(&memStore{expired: expired}, nil, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
		before := outbox.GivenUp(outbox.MailOutbox, outbox.Expired)
		w.purge(t.Context())
		w.purge(t.Context())
		if got := outbox.GivenUp(outbox.MailOutbox, outbox.Expired) - before; got != expired {
			t.Errorf("%d expired, %d counted", expired, got)
		}
		var want []string
		if expired > 0 {
			want = []string{"WARN mail outbox problem_answered: 3 expired before they went, settled by the clean-up"}
		}
		if !slices.Equal(lines, want) {
			t.Errorf("%d expired: lines %q", expired, lines)
		}
	}
}

// A worker claims only the kinds it has a Deliverer for: a row of another
// kind waits for the process that can send it.
func TestWorkerClaimsOnlyItsKinds(t *testing.T) {
	store := &memStore{}
	w := NewWorker(store, map[Kind]Deliverer{KindCertificateAutoFinalized: &answer{}}, nil)
	if _, err := w.Pass(context.Background(), Batch); err != nil {
		t.Fatal(err)
	}
	if len(store.kinds) != 1 || len(store.kinds[0]) != 1 || store.kinds[0][0] != KindCertificateAutoFinalized {
		t.Fatalf("claimed kinds %v", store.kinds)
	}
	none := NewWorker(store, nil, nil)
	if n, err := none.Pass(context.Background(), Batch); n != 0 || err != nil || len(store.kinds) != 1 {
		t.Fatalf("a worker with no Deliverer claimed: %d %v", n, err)
	}
}

// The key names the kind and the row, the same on every try.
func TestIdempotencyKey(t *testing.T) {
	id := uuid.MustParse("0b6f2a3e-1111-4222-8333-944444444444")
	key := IdempotencyKey(KindConsentConfirmation, id)
	if key != "core-mail-outbox:consent_confirmation:0b6f2a3e-1111-4222-8333-944444444444" || len(key) > 255 || strings.ContainsAny(key, " \t") {
		t.Fatalf("key %q", key)
	}
}

func TestBackoff(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 7: time.Hour, 30: time.Hour} {
		if got := backoff(attempts); got != want {
			t.Errorf("backoff(%d) = %s, want %s", attempts, got, want)
		}
	}
}

// cancelling is a Deliverer that stops the worker during its first send.
type cancelling struct {
	cancel context.CancelFunc
	calls  int
}

func (c *cancelling) DeliverMail(context.Context, uuid.UUID, string) error {
	c.calls++
	c.cancel()
	return nil
}

// A worker that is stopping settles the send it made and tries no further
// row of its claim: those wait for their lease, under the same key.
func TestWorkerStoppingTriesNoFurtherRow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now()
	first, second := uuid.New(), uuid.New()
	store := &memStore{rows: []Row{
		{ID: first, Kind: KindConsentConfirmation, Ref: uuid.New(), Attempts: 1, FirstTriedAt: now, ClaimedAt: now},
		{ID: second, Kind: KindConsentConfirmation, Ref: uuid.New(), Attempts: 1, FirstTriedAt: now, ClaimedAt: now},
	}}
	d := &cancelling{cancel: cancel}
	w := NewWorker(store, map[Kind]Deliverer{KindConsentConfirmation: d}, nil)
	if n, err := w.Pass(ctx, Batch); err != nil || n != 2 {
		t.Fatalf("pass %d %v", n, err)
	}
	if d.calls != 1 {
		t.Fatalf("%d sends, want 1", d.calls)
	}
	if got, ok := store.finished[first]; !ok || got.outcome != Sent {
		t.Fatalf("the send made was not settled: %+v", got)
	}
	if _, ok := store.finished[second]; ok {
		t.Fatal("the row not tried was settled")
	}
}

// A private answer can age out between the claim and its turn in the batch.
func TestWorkerProblemAnswerDeadline(t *testing.T) {
	now := time.Now()
	row := Row{ID: uuid.New(), Kind: KindProblemAnswered, Ref: uuid.New(), Attempts: 1, FirstTriedAt: now, ClaimedAt: now}
	for _, ttl := range []time.Duration{-time.Second, 0, time.Minute} {
		row.answerDeadline = now.Add(ttl)
		row.answerLeaseDeadline = now.Add(time.Minute)
		store := &memStore{rows: []Row{row}}
		d := &answer{}
		worker := NewWorker(store, map[Kind]Deliverer{KindProblemAnswered: d}, nil)
		if n, err := worker.Pass(t.Context(), Batch); err != nil || n != 1 {
			t.Fatalf("pass: %d %v", n, err)
		}
		if ttl <= 0 {
			if len(d.keys) != 0 || store.finished[row.ID].outcome != Expired {
				t.Fatal("expired answer sent")
			}
		} else if len(d.keys) != 1 || d.keys[0] != IdempotencyKey(KindProblemAnswered, row.ID) || store.finished[row.ID].outcome != Sent {
			t.Fatal("live answer lost")
		}
	}
}

// A lease can lapse while an earlier row is being delivered. A new pass
// must be able to deliver the same row under its original key.
func TestWorkerProblemAnswerLostLease(t *testing.T) {
	now := time.Now()
	row := Row{ID: uuid.New(), Kind: KindProblemAnswered, Ref: uuid.New(), Attempts: 1, FirstTriedAt: now, ClaimedAt: now,
		answerDeadline: now.Add(time.Hour), answerLeaseDeadline: now.Add(-time.Second)}
	d := &answer{}
	store := &memStore{}
	worker := NewWorker(store, map[Kind]Deliverer{KindProblemAnswered: d}, nil)
	pass := func() {
		t.Helper()
		store.rows = []Row{row}
		if n, err := worker.Pass(t.Context(), Batch); err != nil || n != 1 {
			t.Fatalf("pass: %d %v", n, err)
		}
	}
	pass()
	if len(d.keys) != 0 || len(store.finished) != 0 {
		t.Fatal("lost lease sent or settled")
	}
	row.answerLeaseDeadline = now.Add(time.Minute)
	d.err = ErrLeaseLost
	pass()
	if len(d.keys) != 1 || len(store.finished) != 0 {
		t.Fatal("deliverer's lost lease was settled")
	}
	d.err = nil
	pass()
	if len(d.keys) != 2 || d.keys[0] != d.keys[1] || store.finished[row.ID].outcome != Sent {
		t.Fatal("new claim failed to deliver with the original key")
	}
}

type busyStore struct {
	memStore
	purged chan int
}

func (s *busyStore) Purge(context.Context, time.Duration) (int64, int64, error) {
	s.purged <- len(s.rows)
	return 0, 0, nil
}

// A busy queue can serve full batches for hours. The purge must get a turn
// before the backlog drains.
func TestWorkerPurgesBetweenFullBatches(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	store := &busyStore{purged: make(chan int, 2)}
	for range 2 * Batch {
		store.rows = append(store.rows, Row{ID: uuid.New(), Kind: KindConsentConfirmation, Ref: uuid.New(), Attempts: 1})
	}
	w := NewWorker(store, map[Kind]Deliverer{KindConsentConfirmation: &answer{}}, nil)
	done := w.Run(ctx, time.Hour)
	defer func() { cancel(); <-done }()
	w.Kick()
	select {
	case left := <-store.purged:
		if left != Batch {
			t.Fatalf("first purge left %d waiting, want %d", left, Batch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("purge did not run")
	}
}
