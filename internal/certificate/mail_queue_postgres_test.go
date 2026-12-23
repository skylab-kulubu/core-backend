package certificate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// The certificate mail queue on PostgreSQL (docs/certificate-mail.md): one
// issued mail and one queued mail per certificate; a claim reads the
// certificate and counts the try; only the claim's holder settles it; the
// latest mail is the certificate's state; the row goes with its
// certificate.
func TestPostgresCertificateMailQueue(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-48 * time.Hour)
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{Name: "ARTLAB", Location: "YTÜ", OwnerTeam: "ARTLAB", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	ticketID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ada', 'Lovelace', 'ada@example.com')`, ticketID, ev.ID); err != nil {
		t.Fatal(err)
	}
	store := certificate.NewPostgresStore(pool)
	cert, err := store.Create(ctx, certificate.Certificate{EventID: ev.ID, TicketID: ticketID, Serial: "ABCDEF0123456789ABCDEF0123456789", RecipientName: "Ada Lovelace", RecipientEmail: "ada@example.com", EventName: "ARTLAB", OwnerTeam: "ARTLAB", VerifyURL: "https://skyl.app/c/ABCDEF0123456789ABCDEF0123456789"}, []byte("%PDF"))
	if err != nil {
		t.Fatal(err)
	}
	enqueue := func(reason string) bool {
		t.Helper()
		written, err := store.EnqueueMail(ctx, certificate.Mail{ID: uuid.New(), CertificateID: cert.ID, EventID: ev.ID, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return written
	}
	if !enqueue(certificate.MailReasonIssued) {
		t.Fatal("the issued mail was not written")
	}
	if enqueue(certificate.MailReasonIssued) || enqueue(certificate.MailReasonResend) {
		t.Fatal("a second mail was queued beside a queued one")
	}

	claimed, err := store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim %v %+v", err, claimed)
	}
	m := claimed[0]
	if m.Attempts != 1 || m.Reason != certificate.MailReasonIssued || m.ClaimToken == uuid.Nil || m.FirstTriedAt.IsZero() ||
		m.Certificate.RecipientEmail != "ada@example.com" || m.Certificate.Serial != cert.Serial || m.Certificate.RevokedAt != nil {
		t.Fatalf("claimed %+v", m)
	}
	if again, err := store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{}); err != nil || len(again) != 0 {
		t.Fatalf("a claimed mail was claimed again: %v %+v", err, again)
	}
	if err := store.FinishMail(ctx, m.ID, uuid.New(), certificate.MailSent, "", time.Now()); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("a stranger settled the mail: %v", err)
	}
	// SkyNotify down: back in the queue at retryAt, then the lease is free.
	if err := store.FinishMail(ctx, m.ID, m.ClaimToken, certificate.MailQueued, "skynotify_503", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	states, err := store.MailStates(ctx, ev.ID)
	if err != nil || states[cert.Serial].Status != certificate.MailQueued || states[cert.Serial].ErrorCode != "skynotify_503" {
		t.Fatalf("states %v %+v", err, states)
	}
	claimed, err = store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{})
	if err != nil || len(claimed) != 1 || claimed[0].Attempts != 2 || !claimed[0].FirstTriedAt.Equal(m.FirstTriedAt) {
		t.Fatalf("second claim %v %+v (first try %v)", err, claimed, m.FirstTriedAt)
	}
	if err := store.RenewMailLease(ctx, claimed[0].ID, claimed[0].ClaimToken, time.Minute); err != nil {
		t.Fatalf("holder renews: %v", err)
	}
	if err := store.RenewMailLease(ctx, claimed[0].ID, uuid.New(), time.Minute); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("a stranger renewed: %v", err)
	}
	if err := store.FinishMail(ctx, claimed[0].ID, claimed[0].ClaimToken, certificate.MailSent, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishMail(ctx, claimed[0].ID, claimed[0].ClaimToken, certificate.MailFailed, "late", time.Now()); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("a settled mail was settled again: %v", err)
	}
	states, _ = store.MailStates(ctx, ev.ID)
	if got := states[cert.Serial]; got.Status != certificate.MailSent || got.SentAt == nil || got.ErrorCode != "" || got.Attempts != 2 {
		t.Fatalf("sent %+v", got)
	}

	// A resend is a new row and the latest state; the issued one stays one.
	if !enqueue(certificate.MailReasonResend) || enqueue(certificate.MailReasonIssued) {
		t.Fatal("resend after the sent mail")
	}
	states, _ = store.MailStates(ctx, ev.ID)
	if got := states[cert.Serial]; got.Status != certificate.MailQueued || got.Attempts != 0 {
		t.Fatalf("latest after resend %+v", got)
	}
	// A lease that ran out frees the mail for the next claim.
	claimed, _ = store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{})
	if len(claimed) != 1 {
		t.Fatalf("resend claim %+v", claimed)
	}
	if _, err := pool.Exec(ctx, `UPDATE certificate_mails SET claimed_until = now() - interval '1 second' WHERE id = $1`, claimed[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RenewMailLease(ctx, claimed[0].ID, claimed[0].ClaimToken, time.Minute); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("a lease that ran out was renewed: %v", err)
	}
	reclaimed, _ := store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{})
	if len(reclaimed) != 1 || reclaimed[0].ID != claimed[0].ID || reclaimed[0].ClaimToken == claimed[0].ClaimToken {
		t.Fatalf("reclaim %+v", reclaimed)
	}
	if err := store.FinishMail(ctx, claimed[0].ID, claimed[0].ClaimToken, certificate.MailSent, "", time.Now()); !errors.Is(err, certificate.ErrLeaseLost) {
		t.Fatalf("the earlier holder settled the mail: %v", err)
	}

	// Bulk resend: one statement, the waiting one skipped; "all" once per
	// cooldown, "failed" takes the failed alone.
	if err := store.FinishMail(ctx, reclaimed[0].ID, reclaimed[0].ClaimToken, certificate.MailFailed, "skynotify_400", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendFailed, nil, time.Minute)
	if err != nil || got.Queued != 1 || got.AlreadyQueued != 0 {
		t.Fatalf("resend failed %v %+v", err, got)
	}
	if got, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendFailed, nil, time.Minute); err != nil || got.Queued != 0 || got.AlreadyQueued != 0 {
		t.Fatalf("resend failed again %v %+v", err, got)
	}
	if got, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendAll, nil, time.Minute); err != nil || got.Queued != 0 || got.AlreadyQueued != 1 {
		t.Fatalf("resend all %v %+v", err, got)
	}
	if _, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendAll, nil, time.Minute); !errors.Is(err, certificate.ErrResendTooSoon) {
		t.Fatalf("resend all twice: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE certificate_mail_resend_all SET last_at = now() - interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendAll, nil, time.Minute); err != nil {
		t.Fatalf("resend all after the cooldown: %v", err)
	}
	var scope string
	if err := pool.QueryRow(ctx, `SELECT resend_scope FROM certificate_mails WHERE status = 'queued'`).Scan(&scope); err != nil || scope != "failed" {
		t.Fatalf("scope %q %v", scope, err)
	}

	// The rows go with their certificate.
	if _, err := pool.Exec(ctx, `DELETE FROM certificates WHERE id = $1`, cert.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM certificate_mails`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left %d %v", left, err)
	}
}

// How a mail goes on PostgreSQL (docs/certificate-mail.md, "To the inbox"):
// the first claim decides it from the switch, the certificate's owner and
// its Ticket, and later claims keep it, but for a Notification SkyNotify
// refused for want of its type.
func TestPostgresCertificateMailWay(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-48 * time.Hour)
	ev, err := event.NewPostgresStore(pool).Create(ctx, event.Event{Name: "ARTLAB", Location: "YTÜ", OwnerTeam: "ARTLAB", StartDate: &start})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	member, linked := uuid.New(), uuid.New()
	for i, id := range []uuid.UUID{member, linked} {
		if _, _, err := user.NewPostgresStore(pool).Upsert(ctx, user.User{ID: id, Email: []string{"ada@example.com", "grace@example.com"}[i], FirstName: "Ada", LastName: "Test"}); err != nil {
			t.Fatal(err)
		}
	}
	tickets := map[string]uuid.UUID{"member": uuid.New(), "guest": uuid.New(), "linked guest": uuid.New()}
	exec(`INSERT INTO tickets (id, event_id, ticket_type, owner_id) VALUES ($1, $2, 'REGISTERED', $3)`, tickets["member"], ev.ID, member)
	exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ayşe', 'Yılmaz', 'ayse@example.com')`, tickets["guest"], ev.ID)
	exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email, owner_id, owner_link_source, owner_linked_at)
		VALUES ($1, $2, 'GUEST', 'Grace', 'Hopper', 'grace@example.com', $3, 'sync', now())`, tickets["linked guest"], ev.ID, linked)
	owners := map[string]*uuid.UUID{"member": &member, "linked guest": &linked}
	store := certificate.NewPostgresStore(pool)
	certs := map[string]certificate.Certificate{}
	for name, ticketID := range tickets {
		c, err := store.CreateWithMail(ctx, certificate.Certificate{EventID: ev.ID, TicketID: ticketID, OwnerID: owners[name], Serial: "SERIAL " + name, RecipientName: "Ada Test", RecipientEmail: "ada@example.com", EventName: "ARTLAB", OwnerTeam: "ARTLAB", VerifyURL: "https://skyl.app/c/1"}, []byte("%PDF"),
			certificate.Mail{ID: uuid.New(), Reason: certificate.MailReasonIssued})
		if err != nil {
			t.Fatal(err)
		}
		certs[name] = c
	}
	// claim takes every due mail; finish settles them.
	claim := func(notify bool, n int) map[string]certificate.Mail {
		t.Helper()
		claimed, err := store.ClaimMails(ctx, 10, time.Minute, certificate.MailWays{Notify: notify})
		if err != nil || len(claimed) != n {
			t.Fatalf("claimed %d, want %d: %v", len(claimed), n, err)
		}
		out := map[string]certificate.Mail{}
		for _, m := range claimed {
			out[m.Certificate.Serial[len("SERIAL "):]] = m
		}
		return out
	}
	finish := func(mails map[string]certificate.Mail, status, code string) {
		t.Helper()
		for _, m := range mails {
			if err := store.FinishMail(ctx, m.ID, m.ClaimToken, status, code, time.Now().Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
		}
	}

	got := claim(true, 3)
	if m := got["member"]; !m.ViaNotification || m.Certificate.OwnerID == nil || *m.Certificate.OwnerID != member {
		t.Fatalf("a member's: %+v", m)
	}
	if got["guest"].ViaNotification || got["linked guest"].ViaNotification {
		t.Fatalf("a guest's Ticket: %+v %+v", got["guest"], got["linked guest"])
	}
	finish(map[string]certificate.Mail{"guest": got["guest"], "linked guest": got["linked guest"]}, certificate.MailSent, "")
	alone := map[string]certificate.Mail{"member": got["member"]}

	// No answer: it keeps its way. No type: the switch decides again. A claim
	// that died after such a refusal may have sent it: it keeps its way.
	finish(alone, certificate.MailQueued, "skynotify_unreachable")
	alone = claim(false, 1)
	if !alone["member"].ViaNotification {
		t.Fatal("a mail that may have been taken changed its way")
	}
	finish(alone, certificate.MailQueued, "skynotify_422")
	exec(`UPDATE certificate_mails SET claimed_until = now() - interval '1 second', claim_token = $2 WHERE id = $1`, alone["member"].ID, uuid.New())
	if alone = claim(false, 1); !alone["member"].ViaNotification {
		t.Fatal("a mail whose worker died changed its way")
	}
	finish(alone, certificate.MailQueued, "skynotify_422")
	if alone = claim(false, 1); alone["member"].ViaNotification {
		t.Fatal("off, a mail SkyNotify has no type for still waits for it")
	}
	// By address now, and tried: on again does not move it.
	finish(alone, certificate.MailQueued, "skynotify_422")
	if alone = claim(true, 1); alone["member"].ViaNotification {
		t.Fatal("a mail tried by address changed its way")
	}
	finish(alone, certificate.MailSent, "")

	// Not in the inbox yet: a resend to all writes there, the next does not,
	// one for the person does.
	for i, want := range []bool{true, false} {
		exec(`DELETE FROM certificate_mail_resend_all`)
		if _, err := store.ResendEventMails(ctx, ev.ID, certificate.ResendAll, nil, time.Minute); err != nil {
			t.Fatal(err)
		}
		all := claim(true, 3)
		if all["member"].ViaNotification != want || all["guest"].ViaNotification || all["linked guest"].ViaNotification {
			t.Fatalf("resend to all %d: %+v", i, all)
		}
		finish(all, certificate.MailSent, "")
	}
	if _, err := store.EnqueueMail(ctx, certificate.Mail{ID: uuid.New(), CertificateID: certs["member"].ID, EventID: ev.ID, Reason: certificate.MailReasonResend}); err != nil {
		t.Fatal(err)
	}
	if one := claim(true, 1); !one["member"].ViaNotification {
		t.Fatalf("resend to one: %+v", one)
	}
}
