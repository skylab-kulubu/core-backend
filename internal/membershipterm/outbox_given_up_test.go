package membershipterm

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

// mailQueue is the mail queue part of Store, one mail at a time.
type mailQueue struct {
	Store
	waiting []Mail
	dropped int
}

func (q *mailQueue) DropBefore(context.Context, time.Time) (int, error) {
	n := q.dropped
	q.dropped = 0
	return n, nil
}

func (q *mailQueue) Claim(_ context.Context, now time.Time, _ time.Duration) (*Mail, error) {
	if len(q.waiting) == 0 {
		return nil, nil
	}
	m := q.waiting[0]
	q.waiting = q.waiting[1:]
	m.ClaimedAt = now
	return &m, nil
}

func (q *mailQueue) Complete(context.Context, Mail) error                           { return nil }
func (q *mailQueue) Retry(context.Context, Mail, time.Time) error                   { return nil }
func (q *mailQueue) Backlog(context.Context, time.Time) (int, time.Duration, error) { return 0, 0, nil }

type termPeople struct{}

func (termPeople) Recipient(context.Context, uuid.UUID) (teammail.Recipient, teammail.SkipReason, error) {
	return teammail.Recipient{Email: "ada@example.test", FullName: "Ada Lovelace"}, "", nil
}
func (termPeople) DisplayName(context.Context, uuid.UUID) string { return "" }

type refusingMail struct{ err error }

func (refusingMail) ManagementTermConfigured() bool { return true }
func (m refusingMail) ManagementTerm(context.Context, string, string, map[string]string) error {
	return m.err
}

func (m refusingMail) ManagementTermNotification(context.Context, uuid.UUID, mail.MembershipRecipient, map[string]string) error {
	return m.err
}

// A warning SkyNotify refuses and the mails dropped past 72 hours are
// given up on the shared outbox counter (docs/outbox-metrics.md). Not
// parallel: the counter is the process's.
func TestMailPassCountsGiveUpsOnTheOutboxCounter(t *testing.T) {
	expired := outbox.GivenUp(outbox.ManagementTermMails, outbox.Expired)
	refused := outbox.GivenUp(outbox.ManagementTermMails, outbox.Refused)
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	queue := &mailQueue{dropped: 2, waiting: []Mail{{ID: uuid.New(), RecipientID: uuid.New(), Notice: NoticeWarning14d,
		GroupPath: "/UYELER/YK", OccurredAt: now, NextAttemptAt: now}}}
	s := &Service{config: Config{Store: queue, People: termPeople{}, Mail: refusingMail{err: &mail.SendError{Status: http.StatusBadRequest}},
		Directory: identity.NewMemory(), Rules: DefaultRules()}, now: func() time.Time { return now }, outcomes: map[string]int64{}}
	if _, err := s.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outbox.GivenUp(outbox.ManagementTermMails, outbox.Expired) - expired; got != 2 {
		t.Fatalf("expired %d", got)
	}
	if got := outbox.GivenUp(outbox.ManagementTermMails, outbox.Refused) - refused; got != 1 {
		t.Fatalf("refused %d", got)
	}
}
