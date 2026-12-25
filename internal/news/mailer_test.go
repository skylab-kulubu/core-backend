package news

import (
	"testing"
	"time"
)

func TestFireCode(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]string{"membership_year_over": "membership_year_over", "": "fire_failed", "new_reason": "fire_failed"} {
		if got := fireCode(&reason); got != want {
			t.Errorf("%q: %s", reason, got)
		}
	}
	if got := fireCode(nil); got != "fire_failed" {
		t.Errorf("none: %s", got)
	}
}

// A send that waits for its time is asked about hourly, right after its time
// when it is known, and every few minutes while it is late.
func TestNextMailCheckOfAScheduledSend(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		// at is its time from now; nil: not said.
		at   *time.Duration
		want time.Duration
	}{
		{"its time not said", nil, time.Hour},
		{"far", new(48 * time.Hour), time.Hour},
		{"within the hour", new(20 * time.Minute), 21 * time.Minute},
		{"now", new(time.Duration(0)), time.Minute},
		{"late", new(-10 * time.Minute), 5 * time.Minute},
	} {
		var at *time.Time
		if c.at != nil {
			when := now.Add(*c.at)
			at = &when
		}
		if got := nextMailCheck(mailCheck{since: now.Add(-30 * 24 * time.Hour)}, now, EmailDelivery{Status: "scheduled"}, at); got == nil || got.Sub(now) != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A paused send is asked about hourly for 90 days, whatever its status; then
// its outcome is unknown.
func TestNextMailCheckOfAPausedSend(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)
	for _, status := range []string{"sending", "failed"} {
		d := EmailDelivery{Status: status, Stopped: "paused"}
		m := mailCheck{since: now, pausedAt: new(now.Add(-89 * 24 * time.Hour))}
		if got := nextMailCheck(m, now, d, nil); got == nil || got.Sub(now) != time.Hour || unknownCode(d, got) != "" {
			t.Errorf("%s: %v", status, got)
		}
		m.pausedAt = new(now.Add(-90 * 24 * time.Hour))
		if got := nextMailCheck(m, now, d, nil); got != nil || unknownCode(d, got) != "result_unknown" {
			t.Errorf("%s, 90 days: %v", status, got)
		}
	}
}

// A failed send with people yet to go to, and one cancelled partway with mails
// under way, are asked about as a sending one is; with nobody left, or no
// counts as from an older SkyNotify, they are over.
func TestNextMailCheckOfAnUnfinishedSend(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		d    EmailDelivery
		age  time.Duration
		// want is 0 for asked no more.
		want time.Duration
		code string
	}{
		{"sending", EmailDelivery{Status: "sending", Waiting: 5}, 2 * time.Hour, 5 * time.Minute, ""},
		{"failed, some wait", EmailDelivery{Status: "failed", Waiting: 5}, 2 * time.Hour, 5 * time.Minute, ""},
		{"failed, some wait, second day", EmailDelivery{Status: "failed", Waiting: 5}, 2 * day, time.Hour, ""},
		{"failed, some wait, a week", EmailDelivery{Status: "failed", Waiting: 5}, 7 * day, 0, "result_unknown"},
		{"failed, nobody waits, first hour", EmailDelivery{Status: "failed"}, 30 * time.Minute, 5 * time.Minute, ""},
		{"failed, nobody waits", EmailDelivery{Status: "failed"}, 2 * time.Hour, 0, ""},
		{"cancelled partway, some under way", EmailDelivery{Status: "sent", Stopped: "cancelled_partway", Waiting: 1}, 2 * time.Hour, 5 * time.Minute, ""},
		{"cancelled partway, none under way", EmailDelivery{Status: "sent", Stopped: "cancelled_partway"}, 2 * time.Hour, 0, ""},
	} {
		got := nextMailCheck(mailCheck{since: now.Add(-c.age)}, now, c.d, nil)
		if (got == nil) != (c.want == 0) || got != nil && got.Sub(now) != c.want || unknownCode(c.d, got) != c.code {
			t.Errorf("%s: %v %q", c.name, got, unknownCode(c.d, got))
		}
	}
}
