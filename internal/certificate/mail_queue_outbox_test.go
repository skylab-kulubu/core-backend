package certificate_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// A mail SkyNotify refuses, one past MailKeyLimit and one past
// MailRetryWindow are given up on the shared outbox counter
// (docs/outbox-metrics.md); a revoked certificate's mail is not. Not
// parallel: the counter is the process's.
func TestCertificateMailCountsGiveUpsOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.CertificateMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.CertificateMails, outbox.Refused)
	grew := func() (int64, int64) {
		return outbox.GivenUp(outbox.CertificateMails, outbox.Expired) - expired,
			outbox.GivenUp(outbox.CertificateMails, outbox.Refused) - refused
	}

	f := mailSetup(t)
	if err := f.svc.Revoke(t.Context(), f.leader, f.certs[0].Serial); err != nil {
		t.Fatal(err)
	}
	f.mailer.say(&mail.SendError{Status: http.StatusBadRequest})
	f.process(t)
	if e, r := grew(); e != 0 || r != 1 {
		t.Fatalf("refused: expired %d refused %d", e, r)
	}

	key := mailSetup(t)
	key.mailer.say(&mail.SendError{Status: http.StatusServiceUnavailable})
	key.process(t)
	key.mailer.say(nil)
	key.store.AgeMails(certificate.MailKeyLimit + time.Minute)
	key.store.MakeMailsDue()
	key.process(t)
	if e, r := grew(); e != 2 || r != 1 {
		t.Fatalf("key limit: expired %d refused %d", e, r)
	}

	window := mailSetup(t)
	window.mailer.say(&mail.SendError{})
	window.process(t)
	window.store.AgeMails(certificate.MailRetryWindow)
	window.store.MakeMailsDue()
	window.process(t)
	for serial, state := range window.states(t) {
		if state.Status != certificate.MailFailed || state.ErrorCode != "skynotify_unreachable" {
			t.Fatalf("%s %+v", serial, state)
		}
	}
	if e, r := grew(); e != 4 || r != 1 {
		t.Fatalf("retry window: expired %d refused %d", e, r)
	}
}
