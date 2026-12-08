package consent_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/consent"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// flakyMailer answers err (nil: takes the mail) and records the keys.
type flakyMailer struct {
	mu   sync.Mutex
	err  error
	keys []string
}

func (m *flakyMailer) ConsentConfirmationMail(_ context.Context, key, _, _ string, _ map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys = append(m.keys, key)
	return m.err
}

func (m *flakyMailer) say(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *flakyMailer) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.keys...)
}

// outboxRow is the one consent confirmation row of the mail outbox.
func outboxRow(t *testing.T, f *fixture) (attempts int, outcome, code string) {
	t.Helper()
	var o, c *string
	if err := f.pool.QueryRow(context.Background(), `
		SELECT attempts, outcome, error_code FROM mail_outbox WHERE kind = 'consent_confirmation'`).Scan(&attempts, &o, &c); err != nil {
		t.Fatal(err)
	}
	if o != nil {
		outcome = *o
	}
	if c != nil {
		code = *c
	}
	return attempts, outcome, code
}

// A pending grant's confirmation mail is written into the mail outbox with
// the grant (sector alignment audit 2026-12, M10): while SkyNotify is down
// it waits and is tried again under the same Idempotency-Key, and it goes
// once SkyNotify is back. Nothing is lost to SkyNotify being down.
func TestConfirmationMailWaitsInTheOutboxWhileSkyNotifyIsDown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	mailer := &flakyMailer{err: &mail.SendError{Status: http.StatusServiceUnavailable}}
	svc := consent.NewService(f.pool, consent.TestConfig(testKey, "https://api.example.test/"), mailer)
	svc.SetClock(func() time.Time { return f.now })

	result, err := svc.Grant(ctx, consent.Grant{Purpose: consent.PurposeEventInvitations, Email: "down@example.com", Source: consent.SourceGuestApply})
	if err != nil || result.Status != consent.StatusPending {
		t.Fatalf("grant %+v %v", result, err)
	}
	// No kick set: the grant only wrote the row.
	if len(mailer.sent()) != 0 {
		t.Fatal("the grant mailed inline")
	}
	if attempts, outcome, _ := outboxRow(t, f); attempts != 0 || outcome != "" {
		t.Fatalf("row after the grant: %d %q", attempts, outcome)
	}

	if _, err := svc.DeliverPendingMails(ctx); err != nil {
		t.Fatal(err)
	}
	if attempts, outcome, code := outboxRow(t, f); attempts != 1 || outcome != "" || code != "skynotify_503" {
		t.Fatalf("row after SkyNotify down: %d %q %q", attempts, outcome, code)
	}
	// Not due again before its backoff.
	if n, err := svc.DeliverPendingMails(ctx); err != nil || n != 0 {
		t.Fatalf("tried again before its backoff: %d %v", n, err)
	}

	mailer.say(nil)
	f.exec(t, `UPDATE mail_outbox SET next_attempt_at = now() WHERE kind = 'consent_confirmation'`)
	if n, err := svc.DeliverPendingMails(ctx); err != nil || n != 1 {
		t.Fatalf("second try %d %v", n, err)
	}
	if attempts, outcome, _ := outboxRow(t, f); attempts != 2 || outcome != "sent" {
		t.Fatalf("row after SkyNotify came back: %d %q", attempts, outcome)
	}
	keys := mailer.sent()
	if len(keys) != 2 || keys[0] != keys[1] {
		t.Fatalf("keys %v: every try carries the row's one key", keys)
	}
}

// A grant confirmed (or ended, or erased) before its mail went gets none:
// the row is settled as skipped.
func TestConfirmationMailOfAGrantNoLongerPendingIsSkipped(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	mailer := &flakyMailer{}
	svc := consent.NewService(f.pool, consent.TestConfig(testKey, "https://api.example.test/"), mailer)
	svc.SetClock(func() time.Time { return f.now })
	result, err := svc.Grant(ctx, consent.Grant{Purpose: consent.PurposeEventInvitations, Email: "gone@example.com", Source: consent.SourceGuestApply})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE contact_consents SET ended_at = now(), ended_reason = 'withdrawn', ended_via = 'link', email = NULL WHERE id = $1`, result.ID)
	if _, err := svc.DeliverPendingMails(ctx); err != nil {
		t.Fatal(err)
	}
	if _, outcome, _ := outboxRow(t, f); outcome != "skipped" || len(mailer.sent()) != 0 {
		t.Fatalf("outcome %q, sent %v", outcome, mailer.sent())
	}
}

// Without a mailer the grant writes no row and waits, as it always has.
func TestNoConfirmationRowWithoutAMailer(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	svc := consent.NewService(f.pool, consent.TestConfig(testKey, "https://api.example.test/"), nil)
	if result, err := svc.Grant(ctx, consent.Grant{Purpose: consent.PurposeEventInvitations, Email: "none@example.com", Source: consent.SourceGuestApply}); err != nil || result.Status != consent.StatusPending {
		t.Fatalf("grant %+v %v", result, err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows %d %v", n, err)
	}
}
