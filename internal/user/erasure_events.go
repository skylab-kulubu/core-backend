package user

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
)

// The erasure event's side of a deletion request (ADR 0106,
// docs/account-erasure-command.md §13): which event asked the services, the
// replies that confirm their steps, and the operator's second publishing.

// ErasureDispatch is the record of the request's latest erasure event.
type ErasureDispatch struct {
	EventID      uuid.UUID
	DispatchedAt time.Time
	// Steps are the service steps the events so far were meant for.
	Steps []DeletionStep
	// RedispatchRequested: an operator, or the person's retry after a reply
	// that never came, asked for the event once more.
	RedispatchRequested bool
}

// Covers reports whether an event was published for the step.
func (d ErasureDispatch) Covers(step DeletionStep) bool { return slices.Contains(d.Steps, step) }

// ServiceErasureDeferral ends a pass of the service erasure group that is not
// done: RetryDeletionRequest's arguments, with the erasure event to publish
// in the same transaction.
type ServiceErasureDeferral struct {
	At, Next      time.Time
	Code          string
	Manual        bool
	RefundAttempt bool
	// Dispatch are the steps to publish the erasure event for; none publishes
	// nothing.
	Dispatch []DeletionStep
	// Completed are the steps the pass knows are checkpointed. A step a reply
	// checkpointed meanwhile makes the pass's verdict stale: the request comes
	// back at At instead, its attempt given back.
	Completed []DeletionStep
}

// ReplyTimeoutErrorCode is the last_error_code of a request whose service did
// not reply to the erasure event in time.
func ReplyTimeoutErrorCode(step DeletionStep) string { return string(step) + replyTimeoutSuffix }

// AwaitingReplyErrorCode is the last_error_code of a request that waits for
// the service's reply to the erasure event.
func AwaitingReplyErrorCode(step DeletionStep) string { return string(step) + awaitingReplySuffix }

const (
	replyTimeoutSuffix  = "_reply_timeout"
	awaitingReplySuffix = "_awaiting_reply"
)

// AwaitsReply reports whether the request waits for a service's reply.
func (r DeletionRequest) AwaitsReply() bool {
	return r.Status != DeletionRequestCompleted && strings.HasSuffix(r.LastErrorCode, awaitingReplySuffix)
}

// ErasureDispatch reads the record of the request's erasure event; false when
// none was published.
func (s *PostgresStore) ErasureDispatch(ctx context.Context, requestID uuid.UUID) (ErasureDispatch, bool, error) {
	return erasureDispatch(ctx, s.pool, requestID)
}

func erasureDispatch(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, requestID uuid.UUID) (ErasureDispatch, bool, error) {
	var dispatch ErasureDispatch
	var steps []string
	err := q.QueryRow(ctx, `
		SELECT event_id, dispatched_at, steps, redispatch_requested_at IS NOT NULL
		FROM account_deletion_dispatches WHERE request_id = $1
	`, requestID).Scan(&dispatch.EventID, &dispatch.DispatchedAt, &steps, &dispatch.RedispatchRequested)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErasureDispatch{}, false, nil
	}
	if err != nil {
		return ErasureDispatch{}, false, err
	}
	for _, step := range steps {
		dispatch.Steps = append(dispatch.Steps, DeletionStep(step))
	}
	return dispatch, true, nil
}

// lockLeased locks the request's row under the lease fence and returns its
// subject. Every writer of the request's steps takes this lock first.
func lockLeased(ctx context.Context, tx pgx.Tx, requestID, leaseToken uuid.UUID) (uuid.UUID, error) {
	var subjectID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT subject_id FROM account_deletion_requests
		WHERE id = $1 AND status = 'processing' AND lease_token = $2
		FOR UPDATE
	`, requestID, leaseToken).Scan(&subjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrLeaseLost
	}
	return subjectID, err
}

// DispatchErasure publishes the erasure event for the steps under the lease
// fence: the event goes to core's outbox and its record to the request, in
// one transaction. The record keeps every step an event was meant for and
// clears the request for another publishing.
func (s *PostgresStore) DispatchErasure(ctx context.Context, requestID, leaseToken uuid.UUID, at time.Time, steps []DeletionStep) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		subjectID, err := lockLeased(ctx, tx, requestID, leaseToken)
		if err != nil {
			return err
		}
		return dispatchErasure(ctx, tx, requestID, subjectID, at, steps)
	})
}

func dispatchErasure(ctx context.Context, tx pgx.Tx, requestID, subjectID uuid.UUID, at time.Time, steps []DeletionStep) error {
	if len(steps) == 0 {
		return errors.New("erasure event without a step")
	}
	ids, err := coreevents.Insert(ctx, tx, coreevents.Event{
		Type: coreevents.TypeErasureRequested, Time: at,
		Data: coreevents.ErasureRequested{RequestID: requestID, Sub: subjectID},
	})
	if err != nil {
		return err
	}
	names := make([]string, 0, len(steps))
	for _, step := range steps {
		names = append(names, string(step))
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO account_deletion_dispatches (request_id, event_id, dispatched_at, steps)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (request_id) DO UPDATE
		SET event_id = EXCLUDED.event_id, dispatched_at = EXCLUDED.dispatched_at,
			steps = ARRAY(SELECT DISTINCT unnest(account_deletion_dispatches.steps || EXCLUDED.steps) ORDER BY 1),
			redispatch_count = account_deletion_dispatches.redispatch_count + 1,
			redispatch_requested_at = NULL
	`, requestID, ids[0], at, names)
	return err
}

// DeferServiceErasure releases the claim after a pass of the service erasure
// group and publishes the erasure event the pass decided on, in one
// transaction under the lease fence. The request's row is locked before the
// steps are read: a reply is confirmed under the same lock, so a step the
// pass did not know of is always seen, and the request is never put off while
// the reply it waits for is already there.
func (s *PostgresStore) DeferServiceErasure(ctx context.Context, requestID, leaseToken uuid.UUID, deferral ServiceErasureDeferral) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		subjectID, err := lockLeased(ctx, tx, requestID, leaseToken)
		if err != nil {
			return err
		}
		known := make([]string, 0, len(deferral.Completed))
		for _, step := range deferral.Completed {
			known = append(known, string(step))
		}
		var replied bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM account_deletion_steps WHERE request_id = $1 AND NOT (step = ANY ($2)))
		`, requestID, known).Scan(&replied); err != nil {
			return err
		}
		if len(deferral.Dispatch) > 0 {
			if err := dispatchErasure(ctx, tx, requestID, subjectID, deferral.At, deferral.Dispatch); err != nil {
				return err
			}
		}
		status, next, refund := DeletionRequestPending, deferral.Next, deferral.RefundAttempt
		if deferral.Manual {
			status = DeletionRequestManualIntervention
		}
		if replied {
			status, next, refund = DeletionRequestPending, deferral.At, true
		}
		_, err = tx.Exec(ctx, `
			UPDATE account_deletion_requests
			SET status = $2, next_attempt_at = $3, lease_until = NULL, lease_token = NULL,
				last_error_code = $4, updated_at = $6,
				attempt_count = CASE WHEN $5 THEN GREATEST(attempt_count - 1, 0) ELSE attempt_count END
			WHERE id = $1
		`, requestID, status, next, deferral.Code, refund, deferral.At)
		return err
	})
}

// ErasureReply is a service's reply to the erasure event: it erased the
// person, and what it counted.
type ErasureReply struct {
	RequestID  uuid.UUID
	Step       DeletionStep
	ReceivedAt time.Time
	Counts     map[string]int64
}

// ErasureReplyOutcome is what a reply did to its request.
type ErasureReplyOutcome struct {
	// Confirmed: the reply checkpointed the step. False when the step was
	// checkpointed before it.
	Confirmed bool
	// Mismatch: the step was confirmed over HTTP and the reply's counts are
	// not the same.
	Mismatch bool
}

// ErrErasureReplyUnasked is a reply to an erasure event core did not publish
// for that request and service, whose step is not checkpointed. It confirms
// nothing.
var ErrErasureReplyUnasked = errors.New("erasure reply without its event")

// ConfirmErasureReply takes a service's reply in tx. It checkpoints the step
// with the reply's counts unless it is checkpointed already, records when the
// reply came, and wakes the request. A request in manual intervention goes
// back to pending when what it stopped on was this service, whatever the code
// says of it (no reply in time, its HTTP command refused or failed too often
// under TransportBoth): the step it stopped on is done. ErrNotFound when core
// holds no such request.
func ConfirmErasureReply(ctx context.Context, tx pgx.Tx, reply ErasureReply) (ErasureReplyOutcome, error) {
	var status DeletionRequestStatus
	var code string
	err := tx.QueryRow(ctx, `
		SELECT status, last_error_code FROM account_deletion_requests WHERE id = $1 FOR UPDATE
	`, reply.RequestID).Scan(&status, &code)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErasureReplyOutcome{}, ErrNotFound
	}
	if err != nil {
		return ErasureReplyOutcome{}, err
	}
	dispatch, published, err := erasureDispatch(ctx, tx, reply.RequestID)
	if err != nil {
		return ErasureReplyOutcome{}, err
	}
	if !published || !dispatch.Covers(reply.Step) {
		// Every service hears the one event, one asked over HTTP too: its
		// reply after its own confirmation is no one's alarm. Nothing of it
		// is kept.
		var done bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM account_deletion_steps WHERE request_id = $1 AND step = $2)
		`, reply.RequestID, reply.Step).Scan(&done); err != nil {
			return ErasureReplyOutcome{}, err
		}
		if done {
			return ErasureReplyOutcome{}, nil
		}
		return ErasureReplyOutcome{}, ErrErasureReplyUnasked
	}
	counts := reply.Counts
	if counts == nil {
		counts = map[string]int64{}
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return ErasureReplyOutcome{}, err
	}
	var outcome ErasureReplyOutcome
	tag, err := tx.Exec(ctx, `
		INSERT INTO account_deletion_steps (request_id, step, completed_at, counts, transport, reply_received_at)
		VALUES ($1, $2, $3, $4::jsonb, 'event', $3)
		ON CONFLICT (request_id, step) DO NOTHING
	`, reply.RequestID, reply.Step, reply.ReceivedAt, string(raw))
	if err != nil {
		return ErasureReplyOutcome{}, err
	}
	outcome.Confirmed = tag.RowsAffected() > 0
	if !outcome.Confirmed {
		// The first confirmation stays; the first reply's time is kept.
		err := tx.QueryRow(ctx, `
			UPDATE account_deletion_steps
			SET reply_received_at = COALESCE(reply_received_at, $3)
			WHERE request_id = $1 AND step = $2
			RETURNING transport = 'http' AND counts IS DISTINCT FROM $4::jsonb
		`, reply.RequestID, reply.Step, reply.ReceivedAt, string(raw)).Scan(&outcome.Mismatch)
		return outcome, err
	}
	stopped := status == DeletionRequestManualIntervention && strings.HasPrefix(code, string(reply.Step)+"_")
	switch {
	case stopped:
		_, err = tx.Exec(ctx, `
			UPDATE account_deletion_requests
			SET status = 'pending', attempt_count = 0, next_attempt_at = $2,
				lease_until = NULL, lease_token = NULL, last_error_code = '', updated_at = $2
			WHERE id = $1
		`, reply.RequestID, reply.ReceivedAt)
	case status == DeletionRequestPending:
		_, err = tx.Exec(ctx, `
			UPDATE account_deletion_requests
			SET next_attempt_at = LEAST(next_attempt_at, $2), updated_at = $2
			WHERE id = $1
		`, reply.RequestID, reply.ReceivedAt)
	}
	// A request in process is told by DeferServiceErasure.
	return outcome, err
}

// RequestErasureRedispatch asks for the request's erasure event once more and
// brings it back at once (the operator's erasure-redispatch). Only a request
// that waits for a reply takes it, or one in manual intervention because the
// reply did not come; ErrOperatorStepRefused otherwise, with nothing changed. A
// request the worker holds at this moment is refused too: it is free again
// seconds later.
func (s *PostgresStore) RequestErasureRedispatch(ctx context.Context, requestID uuid.UUID, at time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status DeletionRequestStatus
		var code string
		err := tx.QueryRow(ctx, `
			SELECT status, last_error_code FROM account_deletion_requests WHERE id = $1 FOR UPDATE
		`, requestID).Scan(&status, &code)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		timedOut := status == DeletionRequestManualIntervention && strings.HasSuffix(code, replyTimeoutSuffix)
		waits := status == DeletionRequestPending && strings.HasSuffix(code, awaitingReplySuffix)
		if !timedOut && !waits {
			return ErrOperatorStepRefused
		}
		if marked, err := markRedispatch(ctx, tx, requestID, at); err != nil {
			return err
		} else if !marked {
			return ErrOperatorStepRefused
		}
		_, err = tx.Exec(ctx, `
			UPDATE account_deletion_requests
			SET status = 'pending', attempt_count = 0, next_attempt_at = $2,
				lease_until = NULL, lease_token = NULL, last_error_code = '', updated_at = $2
			WHERE id = $1
		`, requestID, at)
		return err
	})
}

// markRedispatch notes that the request's erasure event is to be published
// once more; the next publishing clears it.
func markRedispatch(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE account_deletion_dispatches SET redispatch_requested_at = COALESCE(redispatch_requested_at, $2)
		WHERE request_id = $1
	`, requestID, at)
	return tag.RowsAffected() > 0, err
}
