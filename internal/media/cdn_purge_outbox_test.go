package media_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// An address Cloudflare refuses and one dropped past CDNPurgeGiveUpAfter are
// given up on the shared outbox counter (docs/outbox-metrics.md). Not
// parallel: the counter is the process's.
func TestCDNPurgerCountsGiveUpsOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.MediaCDNPurges, outbox.Expired)
	refused := outbox.GivenUp(outbox.MediaCDNPurges, outbox.Refused)
	fake, client := newFakeCloudflare(t)
	purger, _, at := newPurger(t, client)
	ctx := context.Background()
	for _, key := range []string{"images/a.jpg", "images/bad.jpg"} {
		if err := purger.QueueKey(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.rejects = "bad"
	fake.mu.Unlock()
	if report, err := purger.Pass(ctx); err != nil || report.Rejected != 1 || report.Purged != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	fake.mu.Lock()
	fake.rejects = ""
	fake.mu.Unlock()

	if err := purger.QueueKey(ctx, "images/old.jpg"); err != nil {
		t.Fatal(err)
	}
	fake.set(http.StatusInternalServerError, false)
	if _, err := purger.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	at.advance(media.CDNPurgeGiveUpAfter + time.Second)
	fake.set(0, false)
	if report, err := purger.Pass(ctx); err != nil || report.Dropped != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
	if got := outbox.GivenUp(outbox.MediaCDNPurges, outbox.Expired) - expired; got != 1 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.MediaCDNPurges, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
