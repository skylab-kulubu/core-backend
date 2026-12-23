package problemreport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

type answerFixture struct {
	n                 answerNotice
	ref               uuid.UUID
	loadErr, finalErr error
	checked           bool
}

func (f *answerFixture) pendingAnswer(_ context.Context, ref uuid.UUID) (answerNotice, error) {
	if ref != f.ref {
		return answerNotice{}, mailoutbox.ErrNothingToSend
	}
	return f.n, f.loadErr
}

func (f *answerFixture) checkAnswer(_ context.Context, ref uuid.UUID, n answerNotice) error {
	if ref != f.ref || n != f.n {
		return mailoutbox.ErrLeaseLost
	}
	f.checked = true
	return f.finalErr
}

type answerTrip func(*http.Request) (*http.Response, error)

func (f answerTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func TestAnswerMailerDelivery(t *testing.T) {
	f := &answerFixture{ref: uuid.New(), n: answerNotice{
		outbox: uuid.New(), claim: uuid.New(), report: uuid.New(), reporter: uuid.New(),
		app: "skyapp", text: "Yanıt", reported: time.Date(2026, 12, 18, 0, 15, 0, 0, time.UTC),
	}}
	calls := 0
	key := mailoutbox.IdempotencyKey(mailoutbox.KindProblemAnswered, f.n.outbox)
	trip := answerTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		var n mail.Notification
		if !f.checked || req.Header.Get("Idempotency-Key") != key || json.NewDecoder(req.Body).Decode(&n) != nil ||
			len(n.Recipients) != 1 || n.Recipients[0].Sub != f.n.reporter || n.Variables["Answer"] != f.n.text ||
			n.Variables["AppName"] != "SkyApp" || n.Variables["ReportDate"] != "18 Aralık 2026" ||
			n.Variables["ReportId"] != f.n.report.String() || n.ExpiresAt != nil {
			t.Fatal("wrong answer, recipient, key, date or inbox lifetime")
		}
		return &http.Response{StatusCode: 201, Body: http.NoBody}, nil
	})
	m := answerMailer{store: f, sky: &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: trip}}}
	for _, err := range []error{mailoutbox.ErrNothingToSend, ErrUnavailable} {
		f.loadErr = err
		if !errors.Is(m.DeliverMail(t.Context(), f.ref, key), err) {
			t.Fatal("lost load outcome")
		}
		f.loadErr = nil
		f.finalErr = err
		if !errors.Is(m.DeliverMail(t.Context(), f.ref, key), err) {
			t.Fatal("lost final check outcome")
		}
	}
	f.finalErr = nil
	f.checked = false
	// The report's waiting row is another one: this row's answer changed.
	if err := m.DeliverMail(t.Context(), f.ref, "earlier row"); err != mailoutbox.ErrNothingToSend || f.checked || calls != 0 {
		t.Fatal("sent a later answer under an earlier row's key")
	}
	if err := m.DeliverMail(t.Context(), f.ref, key); err != nil || calls != 1 {
		t.Fatal("delivery failed")
	}
}

// Every registered app needs a name for the answer notice. A register with
// an unnamed app refuses the mailer at startup instead of skipping its
// notices one by one.
func TestNewAnswerMailerNeedsAppNames(t *testing.T) {
	for name, apps := range map[string][]string{
		"no register": nil,
		"unnamed app": {"skyapp", "unnamed"},
	} {
		if m, err := NewAnswerMailer(nil, nil, apps); err == nil || m != nil {
			t.Errorf("%s: built a mailer", name)
		}
	}
	if m, err := NewAnswerMailer(nil, nil, []string{"skyapp"}); err != nil || m != nil {
		t.Fatalf("unconfigured: %v", err)
	}
	f := &answerFixture{ref: uuid.New(), n: answerNotice{outbox: uuid.New(), claim: uuid.New(), app: "retired"}}
	m := answerMailer{store: f, sky: &mail.SkyNotify{}}
	if err := m.DeliverMail(t.Context(), f.ref, mailoutbox.IdempotencyKey(mailoutbox.KindProblemAnswered, f.n.outbox)); !errors.Is(err, ErrAppUnknown) {
		t.Fatalf("unnamed stored app: %v", err)
	}
}
