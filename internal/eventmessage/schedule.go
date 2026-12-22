package eventmessage

import (
	"errors"
	"slices"
	"time"
)

const (
	undoWindow  = time.Minute
	afterEnd    = 7 * 24 * time.Hour
	maxMessages = 5
	window      = 24 * time.Hour
	GiveUpAfter = 2 * time.Hour
)

var (
	ErrNotFound       = errors.New("event message: not found")
	ErrCancelled      = errors.New("event_cancelled")
	ErrNotPublished   = errors.New("event_not_published")
	ErrEnded          = errors.New("event_ended")
	ErrAlreadySending = errors.New("event_message_already_sending")
	ErrNotReady       = errors.New("event message: not ready")
	ErrExpired        = errors.New("event message: expired")
)

// Event is the current state at submission or claim. EndsAt is the result
// of event.Event.EndsAt, nil for an undated Event.
type Event struct {
	Published bool
	Cancelled bool
	Archived  bool
	EndsAt    *time.Time
}

func (e Event) Check(now time.Time) error {
	switch {
	case e.Archived:
		return ErrNotFound
	case e.Cancelled:
		return ErrCancelled
	case !e.Published:
		return ErrNotPublished
	case e.EndsAt != nil && !now.Before(e.EndsAt.Add(afterEnd)):
		return ErrEnded
	}
	return nil
}

type Status string

const (
	Queued    Status = "queued"
	Sending   Status = "sending"
	Sent      Status = "sent"
	Cancelled Status = "cancelled"
	Failed    Status = "failed"
)

// Schedule describes one row. A store must serialize Cancel and Claim on the
// same row and commit the resulting state, including a failed Event check.
type Schedule struct {
	CreatedAt time.Time
	Status    Status
}

func (s Schedule) DueAt() time.Time { return s.CreatedAt.Add(undoWindow) }

func (s *Schedule) Cancel(now time.Time) error {
	if s.Status != Queued || now.Before(s.CreatedAt) || !now.Before(s.DueAt()) {
		return ErrAlreadySending
	}
	s.Status = Cancelled
	return nil
}

// Claim starts delivery without any approval step. Retries stay in Sending
// until the worker finishes the row.
func (s *Schedule) Claim(now time.Time, event Event) error {
	if s.Status != Queued {
		return ErrNotReady
	}
	if err := s.CheckDelivery(now, event); err != nil {
		return err
	}
	s.Status = Sending
	return nil
}

// CheckDelivery rechecks the Event on claim and before each retry. The
// deadline starts when the message is submitted, including its undo window.
func (s *Schedule) CheckDelivery(now time.Time, event Event) error {
	if (s.Status != Queued && s.Status != Sending) || now.Before(s.DueAt()) {
		return ErrNotReady
	}
	if !now.Before(s.CreatedAt.Add(GiveUpAfter)) {
		s.Status = Failed
		return ErrExpired
	}
	if err := event.Check(now); err != nil {
		s.Status = Failed
		return err
	}
	return nil
}

func (s *Schedule) Finish(result Status) error {
	if s.Status != Sending || (result != Sent && result != Failed) {
		return ErrNotReady
	}
	s.Status = result
	return nil
}

// RetryAfter is zero if a new message fits. Call after checking for a replay,
// with the Event's history locked against other submissions.
func RetryAfter(now time.Time, history []Schedule) time.Duration {
	var expires []time.Time
	for _, s := range history {
		until := s.CreatedAt.Add(window)
		if s.Status != Cancelled && until.After(now) && !s.CreatedAt.After(now) {
			expires = append(expires, until)
		}
	}
	if len(expires) < maxMessages {
		return 0
	}
	slices.SortFunc(expires, time.Time.Compare)
	return expires[len(expires)-maxMessages].Sub(now)
}
