package certificate_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// One certificate sent again: a request repeated with its Idempotency-Key
// after the first mail went out sends nothing, and three an hour, six a day
// go, with a key or without.
func TestResendMailRepeatedAndLimited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := mailSetup(t)
	serial := f.certs[0].Serial
	resend := func(key string, want certificate.MailResend) {
		t.Helper()
		if got, err := f.svc.ResendMail(ctx, f.leader, serial, key); err != nil || got != want {
			t.Fatalf("resend %q: %v %+v, want %+v", key, err, got, want)
		}
	}
	refused := func(key string, want error) {
		t.Helper()
		if got, err := f.svc.ResendMail(ctx, f.leader, serial, key); !errors.Is(err, want) {
			t.Fatalf("resend %q: %v %+v, want %v", key, err, got, want)
		}
	}
	queued, waiting := certificate.MailResend{Queued: 1}, certificate.MailResend{AlreadyQueued: 1}

	// The issued mail still waits: nothing is queued, nor later by the same
	// request.
	resend("k-0", waiting)
	f.process(t)
	resend("k-0", certificate.MailResend{AlreadyQueued: 1, Replayed: true})

	resend(" k-1 ", queued)
	f.process(t)
	before, _ := f.mailer.sent()
	resend("k-1", certificate.MailResend{Queued: 1, Replayed: true})
	if n := f.process(t); n != 0 {
		t.Fatalf("a repeated request sent %d mails", n)
	}
	resend("", queued)
	f.process(t)
	resend("k-2", queued)
	// Over the hour's limit: one that finds the mail waiting is told so, a
	// repeated one answered, another refused.
	resend("", waiting)
	f.process(t)
	if after, _ := f.mailer.sent(); len(after) != len(before)+2 {
		t.Fatalf("%d mails, had %d", len(after), len(before))
	}
	resend("k-2", certificate.MailResend{Queued: 1, Replayed: true})
	refused("", certificate.ErrResendLimited)
	refused("k-3", certificate.ErrResendLimited)
	if n := f.process(t); n != 0 {
		t.Fatalf("a refused request sent %d mails", n)
	}
	// A key belongs to one certificate, and so do the limits.
	if got, err := f.svc.ResendMail(ctx, f.leader, f.certs[1].Serial, "k-1"); err != nil || got != queued {
		t.Fatalf("another certificate: %v %+v", err, got)
	}

	// An hour on: the key refused before goes, up to the day's limit.
	f.store.AgeResends(61 * time.Minute)
	for _, key := range []string{"k-3", "", ""} {
		resend(key, queued)
		f.process(t)
	}
	f.store.AgeResends(61 * time.Minute)
	refused("", certificate.ErrResendDailyLimited)
	f.store.AgeResends(24 * time.Hour)
	resend("", queued)

	if _, err := f.svc.ResendMail(ctx, f.leader, serial, strings.Repeat("k", 129)); problemCode(err) != "request_key_too_long" {
		t.Fatalf("a long key: %v", err)
	}
}

// resendWaits are a certificate's resends by age, oldest first, the limit they
// fill and how long until one may go: until the oldest that fills the window
// leaves it, and with both full the longer wait.
func resendWaits(t *testing.T, refuse func(t *testing.T, ages []time.Duration) error) {
	t.Helper()
	for _, tc := range []struct {
		name string
		ages []time.Duration
		err  error
		wait time.Duration
	}{
		{"hour full", []time.Duration{50 * time.Minute, 30 * time.Minute, 10 * time.Minute}, certificate.ErrResendLimited, 10 * time.Minute},
		{"day full", []time.Duration{22 * time.Hour, 20 * time.Hour, 10 * time.Hour, 5 * time.Hour, 3 * time.Hour, 2 * time.Hour}, certificate.ErrResendDailyLimited, 2 * time.Hour},
		{"both, the day later", []time.Duration{20 * time.Hour, 10 * time.Hour, 5 * time.Hour, 30 * time.Minute, 20 * time.Minute, 10 * time.Minute}, certificate.ErrResendDailyLimited, 4 * time.Hour},
		{"both, the hour later", []time.Duration{23*time.Hour + 50*time.Minute, 10 * time.Hour, 5 * time.Hour, 30 * time.Minute, 20 * time.Minute, 10 * time.Minute}, certificate.ErrResendDailyLimited, 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused *ticket.ResendRefusedError
			err := refuse(t, tc.ages)
			if !errors.Is(err, tc.err) || !errors.As(err, &refused) || refused.RetryAfter > tc.wait || refused.RetryAfter < tc.wait-time.Minute {
				t.Fatalf("%v %+v, want %v in %s", err, refused, tc.err, tc.wait)
			}
		})
	}
}

func TestResendMailRefusedSaysHowLong(t *testing.T) {
	t.Parallel()
	f := mailSetup(t)
	f.process(t)
	resendWaits(t, func(_ *testing.T, ages []time.Duration) error {
		f.store.SetResends(f.certs[0].ID, ages)
		_, err := f.svc.ResendMail(context.Background(), f.leader, f.certs[0].Serial, "")
		return err
	})
}

// The same on PostgreSQL, and requests at once: one key queues one mail, and
// the limit holds.
func TestPostgresResendMail(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{Name: "ARTLAB", Location: "YTÜ", OwnerTeam: "ARTLAB"})
	if err != nil {
		t.Fatal(err)
	}
	ticketID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ada', 'Lovelace', 'ada@example.com')`, ticketID, ev.ID); err != nil {
		t.Fatal(err)
	}
	store := certificate.NewPostgresStore(pool)
	const serial = "ABCDEF0123456789ABCDEF0123456789"
	cert, err := store.Create(ctx, certificate.Certificate{EventID: ev.ID, TicketID: ticketID, Serial: serial, RecipientName: "Ada Lovelace", RecipientEmail: "ada@example.com", EventName: "ARTLAB", OwnerTeam: "ARTLAB", VerifyURL: "https://skyl.app/c/" + serial}, []byte("%PDF"))
	if err != nil {
		t.Fatal(err)
	}
	resend := func(key string) (certificate.MailResend, error) {
		hash, err := ticket.RequestHash(key)
		if err != nil {
			return certificate.MailResend{}, err
		}
		return store.ResendMail(ctx, certificate.Mail{ID: uuid.New(), CertificateID: cert.ID, EventID: ev.ID, Reason: certificate.MailReasonResend}, hash, ticket.DefaultResendLimits)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const settle = `UPDATE certificate_mails SET status = 'sent', sent_at = now() WHERE status = 'queued'`

	const n = 8
	var wg sync.WaitGroup
	got, errs := make([]certificate.MailResend, n), make([]error, n)
	for i := range n {
		wg.Go(func() { got[i], errs[i] = resend("k-1") })
	}
	wg.Wait()
	first := 0
	for i := range n {
		if errs[i] != nil || got[i].Queued != 1 {
			t.Fatalf("%v %+v", errs[i], got[i])
		}
		if !got[i].Replayed {
			first++
		}
	}
	if mails := count(`SELECT count(*) FROM certificate_mails`); first != 1 || mails != 1 {
		t.Fatalf("%d first answers, %d mails", first, mails)
	}
	exec(settle)
	if again, err := resend("k-1"); err != nil || again != (certificate.MailResend{Queued: 1, Replayed: true}) {
		t.Fatalf("repeated after its mail went: %v %+v", err, again)
	}
	if second, err := resend(""); err != nil || second.Queued != 1 {
		t.Fatalf("second: %v %+v", err, second)
	}
	// One waits: told so, once and again, and not counted.
	for i, want := range []certificate.MailResend{{AlreadyQueued: 1}, {AlreadyQueued: 1, Replayed: true}} {
		if got, err := resend("k-2"); err != nil || got != want {
			t.Fatalf("waiting %d: %v %+v", i, err, got)
		}
	}
	exec(settle)
	if third, err := resend("k-3"); err != nil || third.Queued != 1 {
		t.Fatalf("third: %v %+v", err, third)
	}
	if got, err := resend(""); err != nil || got != (certificate.MailResend{AlreadyQueued: 1}) {
		t.Fatalf("waiting over the limit: %v %+v", err, got)
	}
	exec(settle)
	if _, err := resend("k-4"); !errors.Is(err, certificate.ErrResendLimited) {
		t.Fatalf("fourth in an hour: %v", err)
	}
	if mails := count(`SELECT count(*) FROM certificate_mails`); mails != 3 {
		t.Fatalf("%d mails", mails)
	}
	exec(`UPDATE certificate_mail_resends SET created_at = created_at - interval '61 minutes'`)
	for range 3 {
		if got, err := resend(""); err != nil || got.Queued != 1 {
			t.Fatalf("an hour on: %v %+v", err, got)
		}
		exec(settle)
	}
	exec(`UPDATE certificate_mail_resends SET created_at = created_at - interval '61 minutes'`)
	if _, err := resend(""); !errors.Is(err, certificate.ErrResendDailyLimited) {
		t.Fatalf("seventh in a day: %v", err)
	}
	resendWaits(t, func(t *testing.T, ages []time.Duration) error {
		exec(`DELETE FROM certificate_mail_resends`)
		// One that found a mail waiting does not count.
		exec(`INSERT INTO certificate_mail_resends (certificate_id, queued) SELECT id, false FROM certificates`)
		for _, age := range ages {
			if _, err := pool.Exec(ctx, `INSERT INTO certificate_mail_resends (certificate_id, queued, created_at) VALUES ($1, true, now() - make_interval(secs => $2))`, cert.ID, age.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
		_, err := resend("")
		return err
	})
	gone := certificate.Mail{ID: uuid.New(), CertificateID: uuid.New(), EventID: ev.ID, Reason: certificate.MailReasonResend}
	if _, err := store.ResendMail(ctx, gone, "", ticket.DefaultResendLimits); !errors.Is(err, certificate.ErrNotFound) {
		t.Fatalf("no such certificate: %v", err)
	}
}
