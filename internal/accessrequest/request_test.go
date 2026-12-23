package accessrequest

import (
	"strings"
	"testing"
	"time"
)

func TestEnabledFromEnv(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{"": false, "off": false, " on ": true} {
		if got, err := EnabledFromEnv(func(string) string { return value }); err != nil || got != want {
			t.Errorf("%q: %t, %v", value, got, err)
		}
	}
	if _, err := EnabledFromEnv(func(string) string { return "evet" }); err == nil || !strings.Contains(err.Error(), ModeEnv) || strings.Contains(err.Error(), "evet") {
		t.Errorf("a wrong switch: %v", err)
	}
	if _, err := NewService(Config{Enabled: true, Store: NewPostgresStore(nil)}); err == nil {
		t.Error("on without what it reads")
	}
}

// The last day is counted in Istanbul: a request made after midnight there,
// still the day before in UTC, gets the later day.
func TestLastMoment(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]string{
		"2026-12-23T20:59:59Z": "2027-01-06T23:59:59+03:00",
		"2026-12-23T21:00:00Z": "2027-01-07T23:59:59+03:00",
	} {
		made, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := lastMoment(made).Format(time.RFC3339); got != want {
			t.Errorf("%s: %s, want %s", at, got, want)
		}
	}
}
