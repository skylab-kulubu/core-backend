package competition

import (
	"errors"
	"testing"
	"time"
)

// An answer is read once until its time is up, the one read longest ago goes
// when there are too many, and one being read while the cache is cleared is
// not kept.
func TestPublicCache(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cache := newPublicCache(time.Minute, 2)
	cache.now = func() time.Time { return now }
	reads := 0
	want := func(key string, value int) {
		t.Helper()
		got, err := cached(cache, key, func() (int, error) { reads++; return reads, nil })
		if err != nil || got != value {
			t.Fatalf("%s = %d %v, want %d", key, got, err, value)
		}
	}
	want("a", 1)
	want("a", 1)
	want("b", 2)
	want("a", 1)
	want("c", 3) // b goes, a was read later
	want("a", 1)
	want("b", 4) // c goes
	now = now.Add(time.Minute)
	want("a", 5)
	cache.clear()
	want("a", 6)

	taken, _ := cached(cache, "race", func() (int, error) { cache.clear(); return -1, nil })
	if taken != -1 {
		t.Fatal(taken)
	}
	want("race", 7)
	broken := errors.New("no database")
	if _, err := cached(cache, "error", func() (int, error) { return 0, broken }); !errors.Is(err, broken) {
		t.Fatal(err)
	}
	want("error", 8)
	if len(cache.entries) != cache.recent.Len() || cache.recent.Len() > 2 {
		t.Errorf("%d entries, %d in order", len(cache.entries), cache.recent.Len())
	}
}
