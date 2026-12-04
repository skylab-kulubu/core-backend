package httpx_test

import (
	"context"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A publication job inscribed refuses stops, and a notice Notify does not
// take for a day is given up: both on the shared outbox counter
// (docs/outbox-metrics.md). Not parallel: the counter is the process's.
func TestNewsGiveUpsAreCountedOnTheOutboxCounter(t *testing.T) {
	stopped := outbox.GivenUp(outbox.NewsPublications, outbox.Refused)
	failed := outbox.GivenUp(outbox.NewsNotices, outbox.Expired)

	e, fake, _ := newsPublishingEnv(t)
	id := e.livePublished(newsAirlab, fullHaber)
	e.publish(0)
	fake.set(func(f *fakeInscribed) { f.forbid = true })
	e.mustAction("leader", id, "unpublish", "")
	if r := e.publish(0); r.Stopped != 1 {
		t.Fatalf("forbidden pass %+v", r)
	}
	if got := outbox.GivenUp(outbox.NewsPublications, outbox.Refused) - stopped; got != 1 {
		t.Fatalf("stopped %d", got)
	}

	n := newNewsEnv(t, news.ModeOn)
	draft, _ := n.mustCreate("leader", newsAirlab, fullHaber)
	n.mustAction("leader", draft, "submit", "")
	failing := &fakeNotifier{fail: true}
	n.clock.Lock()
	n.shift = 16 * time.Minute
	n.clock.Unlock()
	if r, err := n.service(failing).Pass(context.Background()); err != nil || r.NoticesRetried != 1 {
		t.Fatalf("retried %+v %v", r, err)
	}
	n.clock.Lock()
	n.shift = 25 * time.Hour
	n.clock.Unlock()
	if r, err := n.service(failing).Pass(context.Background()); err != nil || r.NoticesFailed != 1 {
		t.Fatalf("given up %+v %v", r, err)
	}
	if got := outbox.GivenUp(outbox.NewsNotices, outbox.Expired) - failed; got != 1 {
		t.Fatalf("failed %d", got)
	}
}
