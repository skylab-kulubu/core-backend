package outbox

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Every declared outbox and reason shows at 0 before anything is given up,
// so increase() works from the first scrape.
func TestGivenUpIsDeclaredAtZero(t *testing.T) {
	c := newCounters()
	text := c.prometheus()
	if !strings.Contains(text, "# TYPE skylab_outbox_given_up_total counter\n") {
		t.Fatalf("no TYPE line:\n%s", text)
	}
	for _, o := range Outboxes {
		// Core's events and their marks are never given up
		// (docs/core-events.md); every other outbox has a reason.
		if len(o.Reasons) == 0 && o.Name != CoreEventOutbox && o.Name != MemberStateChecks {
			t.Fatalf("%s gives up for no reason", o.Name)
		}
		for _, r := range o.Reasons {
			line := `skylab_outbox_given_up_total{outbox="` + o.Name + `",reason="` + string(r) + `"} 0` + "\n"
			if !strings.Contains(text, line) {
				t.Fatalf("missing %q in\n%s", line, text)
			}
		}
	}
}

func TestGaveUpCounts(t *testing.T) {
	c := newCounters()
	c.add(TicketNotifications, Expired, 2)
	c.add(TicketNotifications, Expired, 1)
	c.add(TicketNotifications, Refused, 0)
	c.add(MediaCDNPurges, Refused, 3)
	text := c.prometheus()
	for _, line := range []string{
		`skylab_outbox_given_up_total{outbox="ticket_notifications",reason="expired"} 3`,
		`skylab_outbox_given_up_total{outbox="ticket_notifications",reason="refused"} 0`,
		`skylab_outbox_given_up_total{outbox="media_cdn_purges",reason="refused"} 3`,
	} {
		if !strings.Contains(text, line+"\n") {
			t.Fatalf("missing %q in\n%s", line, text)
		}
	}
	if got := c.get(TicketNotifications, Expired); got != 3 {
		t.Fatalf("get %d", got)
	}
}

// A pair nobody declared is still counted (a count is never lost), after
// the declared ones.
func TestGaveUpUndeclaredPairIsKept(t *testing.T) {
	c := newCounters()
	c.add("some_new_outbox", Refused, 1)
	text := c.prometheus()
	if !strings.Contains(text, `skylab_outbox_given_up_total{outbox="some_new_outbox",reason="refused"} 1`+"\n") {
		t.Fatalf("undeclared pair lost:\n%s", text)
	}
	if strings.Count(text, "# TYPE skylab_outbox_given_up_total") != 1 {
		t.Fatalf("one family, one TYPE line:\n%s", text)
	}
}

func TestOutboxNamesAreTableNames(t *testing.T) {
	seen := map[string]bool{}
	table := regexp.MustCompile(`^[a-z][a-z_]+$`)
	for _, o := range Outboxes {
		if !table.MatchString(o.Name) || seen[o.Name] {
			t.Fatalf("outbox %q", o.Name)
		}
		seen[o.Name] = true
		for _, r := range o.Reasons {
			if r != Expired && r != Refused {
				t.Fatalf("%s: reason %q outside the fixed set", o.Name, r)
			}
		}
		if _, ok := sources[o.Name]; !ok {
			t.Fatalf("%s has no gauge query", o.Name)
		}
	}
	if len(sources) != len(Outboxes) {
		t.Fatalf("%d gauge queries for %d outboxes", len(sources), len(Outboxes))
	}
}

func fixedNow() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) }

func TestGaugesBeforeTheFirstReadShowNoBacklog(t *testing.T) {
	g := newGauges(func(context.Context, time.Time) ([]Reading, error) { return nil, nil }, newCounters())
	g.now = fixedNow
	text := g.Prometheus()
	if strings.Contains(text, "skylab_outbox_pending{") || strings.Contains(text, "skylab_outbox_oldest_pending_seconds{") {
		t.Fatalf("backlog before any read:\n%s", text)
	}
	for _, line := range []string{
		"skylab_outbox_last_read_timestamp_seconds 0\n",
		"skylab_outbox_read_errors_total 0\n",
		"# TYPE skylab_outbox_given_up_total counter\n",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q in\n%s", line, text)
		}
	}
}

func TestGaugesShowEveryOutboxAfterARead(t *testing.T) {
	now := fixedNow()
	oldest := now.Add(-90 * time.Minute)
	read := func(_ context.Context, at time.Time) ([]Reading, error) {
		if !at.Equal(now) {
			t.Fatalf("read at %s", at)
		}
		// One outbox has rows; the rest answer nothing pending.
		return []Reading{{Outbox: TicketNotifications, Pending: 4, OldestDue: &oldest}}, nil
	}
	g := newGauges(read, newCounters())
	g.now = func() time.Time { return now }
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := g.Prometheus()
	for _, line := range []string{
		"# TYPE skylab_outbox_pending gauge\n",
		`skylab_outbox_pending{outbox="ticket_notifications"} 4` + "\n",
		"# TYPE skylab_outbox_oldest_pending_seconds gauge\n",
		`skylab_outbox_oldest_pending_seconds{outbox="ticket_notifications"} 5400` + "\n",
		`skylab_outbox_pending{outbox="media_cdn_purges"} 0` + "\n",
		`skylab_outbox_oldest_pending_seconds{outbox="media_cdn_purges"} 0` + "\n",
		"skylab_outbox_last_read_timestamp_seconds 1796385600\n",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q in\n%s", line, text)
		}
	}
	for _, o := range Outboxes {
		if !strings.Contains(text, `skylab_outbox_pending{outbox="`+o.Name+`"} `) ||
			!strings.Contains(text, `skylab_outbox_oldest_pending_seconds{outbox="`+o.Name+`"} `) {
			t.Fatalf("%s missing in\n%s", o.Name, text)
		}
	}
	if n := strings.Count(text, "# TYPE "); n != 5 {
		t.Fatalf("%d families, want 5:\n%s", n, text)
	}
}

// A due time after the read's (a clock a little ahead on another core) is
// no age.
func TestGaugesNeverShowANegativeAge(t *testing.T) {
	now := fixedNow()
	ahead := now.Add(time.Second)
	g := newGauges(func(context.Context, time.Time) ([]Reading, error) {
		return []Reading{{Outbox: TicketNotifications, Pending: 1, OldestDue: &ahead}}, nil
	}, newCounters())
	g.now = func() time.Time { return now }
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if text := g.Prometheus(); !strings.Contains(text, `skylab_outbox_oldest_pending_seconds{outbox="ticket_notifications"} 0`+"\n") {
		t.Fatalf("negative age:\n%s", text)
	}
}

// A failed read keeps the last values, counts the failure and leaves the
// read time where it was; the rest of /v1/metrics is not touched.
func TestGaugesKeepTheLastValuesWhenAReadFails(t *testing.T) {
	now := fixedNow()
	oldest := now.Add(-time.Hour)
	fail := false
	g := newGauges(func(context.Context, time.Time) ([]Reading, error) {
		if fail {
			return nil, errors.New("database is down")
		}
		return []Reading{{Outbox: AttendanceMails, Pending: 2, OldestDue: &oldest}}, nil
	}, newCounters())
	g.now = func() time.Time { return now }
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fail = true
	now = now.Add(time.Minute)
	if err := g.Refresh(context.Background()); err == nil {
		t.Fatal("no error")
	}
	text := g.Prometheus()
	for _, line := range []string{
		`skylab_outbox_pending{outbox="attendance_mails"} 2` + "\n",
		`skylab_outbox_oldest_pending_seconds{outbox="attendance_mails"} 3600` + "\n",
		"skylab_outbox_read_errors_total 1\n",
		"skylab_outbox_last_read_timestamp_seconds 1796385600\n",
	} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q in\n%s", line, text)
		}
	}
}

// The read has a deadline of its own.
func TestRefreshBoundsTheRead(t *testing.T) {
	var deadline time.Time
	g := newGauges(func(ctx context.Context, _ time.Time) ([]Reading, error) {
		deadline, _ = ctx.Deadline()
		return nil, nil
	}, newCounters())
	start := time.Now()
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deadline.IsZero() || deadline.Sub(start) > readTimeout+time.Second {
		t.Fatalf("deadline %s", deadline)
	}
}

// Labels carry table names and reason words only.
func TestMetricsCarryOnlyTableNamesAndReasons(t *testing.T) {
	now := fixedNow()
	g := newGauges(func(context.Context, time.Time) ([]Reading, error) {
		return []Reading{{Outbox: FeedbackMails, Pending: 1, OldestDue: &now}}, nil
	}, newCounters())
	g.now = func() time.Time { return now }
	if err := g.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	label := regexp.MustCompile(`([a-z_]+)="([^"]*)"`)
	for _, m := range label.FindAllStringSubmatch(g.Prometheus(), -1) {
		switch m[1] {
		case "outbox":
			if _, ok := sources[m[2]]; !ok {
				t.Fatalf("outbox label %q", m[2])
			}
		case "reason":
			if m[2] != string(Expired) && m[2] != string(Refused) {
				t.Fatalf("reason label %q", m[2])
			}
		default:
			t.Fatalf("label %q", m[1])
		}
	}
}

func TestMaintainRefreshesUntilCancelled(t *testing.T) {
	reads := make(chan struct{}, 10)
	g := newGauges(func(context.Context, time.Time) ([]Reading, error) {
		reads <- struct{}{}
		return nil, errors.New("down")
	}, newCounters())
	ctx, cancel := context.WithCancel(context.Background())
	var errs []error
	errSeen := make(chan struct{}, 10)
	done := Maintain(ctx, g, time.Millisecond, func(err error) {
		errs = append(errs, err)
		errSeen <- struct{}{}
	})
	<-reads
	<-errSeen
	<-reads
	cancel()
	<-done
	if len(errs) == 0 {
		t.Fatal("no error reported")
	}
}
