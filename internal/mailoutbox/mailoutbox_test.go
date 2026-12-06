package mailoutbox

import (
	"context"
	"errors"
	"net/http"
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
}

type finish struct {
	outcome Outcome
	code    string
	retryAt time.Time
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

func (s *memStore) Finish(_ context.Context, id, _ uuid.UUID, outcome Outcome, code string, retryAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished == nil {
		s.finished = map[uuid.UUID]finish{}
	}
	s.finished[id] = finish{outcome, code, retryAt}
	return nil
}

func (s *memStore) Purge(context.Context, time.Time) (int64, error) { return 0, nil }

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
		{"sent", nil, 1, now, finish{Sent, "", now}, ""},
		{"nothing owed", ErrNothingToSend, 1, now, finish{Skipped, "", now}, ""},
		{"turned off", ErrUnconfigured, 1, now, finish{Skipped, "mail_unconfigured", now}, ""},
		{"key reused", &mail.SendError{Status: http.StatusConflict, Code: "mail_task.idempotency_key_reused"}, 2, now, finish{Sent, "key_reused", now}, ""},
		{"refused", &mail.SendError{Status: http.StatusBadRequest}, 1, now, finish{Refused, "skynotify_400", now}, outbox.Refused},
		{"down, first try", &mail.SendError{Status: http.StatusServiceUnavailable}, 1, now, finish{"", "skynotify_503", now.Add(time.Minute)}, ""},
		{"down, fourth try", &mail.SendError{Status: http.StatusServiceUnavailable}, 4, now.Add(-time.Hour), finish{"", "skynotify_503", now.Add(8 * time.Minute)}, ""},
		{"unreachable", &mail.SendError{}, 3, now, finish{"", "skynotify_unreachable", now.Add(4 * time.Minute)}, ""},
		{"own failure", errors.New("database"), 1, now, finish{"", "failed", now.Add(time.Minute)}, ""},
		{"past the window", &mail.SendError{Status: http.StatusBadGateway}, 30, now.Add(-24 * time.Hour), finish{Expired, "skynotify_502", now}, outbox.Expired},
		{"past the key limit", nil, 40, now.Add(-49 * time.Hour), finish{Expired, "expired", now}, outbox.Expired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := uuid.New()
			store := &memStore{rows: []Row{{ID: id, Kind: KindConsentConfirmation, Ref: uuid.New(), Attempts: c.attempts, FirstTriedAt: c.first}}}
			deliverer := &answer{err: c.err}
			w := NewWorker(store, map[Kind]Deliverer{KindConsentConfirmation: deliverer}, nil)
			w.SetClock(func() time.Time { return now })
			before := map[outbox.Reason]int64{outbox.Expired: outbox.GivenUp(outbox.MailOutbox, outbox.Expired), outbox.Refused: outbox.GivenUp(outbox.MailOutbox, outbox.Refused)}
			if n, err := w.Pass(context.Background(), Batch); err != nil || n != 1 {
				t.Fatalf("pass %d %v", n, err)
			}
			got := store.finished[id]
			if got.outcome != c.want.outcome || got.code != c.want.code || !got.retryAt.Equal(c.want.retryAt) {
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
