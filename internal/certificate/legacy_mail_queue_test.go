package certificate_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

// failingQueue is a certificate mail queue that cannot be written while
// down is set.
type failingQueue struct {
	*certificate.MemoryStore
	down *atomic.Bool
}

func (q failingQueue) EnqueueMail(ctx context.Context, m certificate.Mail) (bool, error) {
	if q.down.Load() {
		return false, errors.New("queue down")
	}
	return q.MemoryStore.EnqueueMail(ctx, m)
}

// The immediate issuance queues the certificate's mail with the certificate
// (one transaction in PostgreSQL): nothing is sent inline, and a queue that
// cannot be written fails the issuance instead of mailing once and hoping
// (sector alignment audit 2026-12, M10).
func TestLegacyIssuanceQueuesTheMailWithTheCertificate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	events, tickets, users, ticketSvc, _, render, _, _, tk, sessions, leader := artlabSetup(t, 0.75)
	store := certificate.NewMemoryStore()
	mailer := &queueMailer{}
	certs := certificate.NewServiceWithOptions(store, tickets, events, users, authz.NewAuthorizer(authz.DefaultPolicy()), render, mailer, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", LegacyImmediate: true,
	})
	checkInN(t, ticketSvc, leader, tk.ID, sessions, 6)
	issued, err := certs.RecomputeTicket(ctx, tk.ID)
	if err != nil || issued == nil {
		t.Fatalf("issue: %v %+v", err, issued)
	}
	if keys, _ := mailer.sent(); len(keys) != 0 || mailer.direct != 0 {
		t.Fatalf("issuing sent inline: %v direct=%d", keys, mailer.direct)
	}
	if n, err := certs.ProcessMails(ctx, certificate.MailBatch); err != nil || n != 1 {
		t.Fatalf("queued mails %d %v, want 1", n, err)
	}
	if keys, _ := mailer.sent(); len(keys) != 1 {
		t.Fatalf("sent %v, want the one queued mail", keys)
	}
}

func TestLegacyIssuanceFailsWhenTheMailCannotBeQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	events, tickets, users, ticketSvc, _, render, _, _, tk, sessions, leader := artlabSetup(t, 0.75)
	store := certificate.NewMemoryStore()
	mailer := &queueMailer{}
	down := &atomic.Bool{}
	down.Store(true)
	certs := certificate.NewServiceWithOptions(store, tickets, events, users, authz.NewAuthorizer(authz.DefaultPolicy()), render, mailer, certificate.Options{
		PublicAPIOrigin: "https://api.example.test", VerifyOrigin: "https://skyl.app/c", LegacyImmediate: true,
		Mails: failingQueue{store, down},
	})
	checkInN(t, ticketSvc, leader, tk.ID, sessions, 6)
	if issued, err := certs.RecomputeTicket(ctx, tk.ID); err == nil {
		t.Fatalf("issued %+v while its mail could not be queued", issued)
	}
	if keys, _ := mailer.sent(); len(keys) != 0 || mailer.direct != 0 {
		t.Fatalf("the mail went inline: %v direct=%d", keys, mailer.direct)
	}
	// The queue is back: the next try queues the mail of the certificate
	// the failed one wrote, once.
	down.Store(false)
	for range 2 {
		if _, err := certs.RecomputeTicket(ctx, tk.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := certs.ProcessMails(ctx, certificate.MailBatch); err != nil || n != 1 {
		t.Fatalf("queued mails %d %v, want 1", n, err)
	}
}
