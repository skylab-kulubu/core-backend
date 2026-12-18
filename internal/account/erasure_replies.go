package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/events"
)

// ErasureReplyQueue is where the services' replies to the erasure event
// arrive (docs/account-erasure-command.md §13); ops declares it.
const ErasureReplyQueue = "core.erasure"

// errErasureReply is a reply core cannot read. It says nothing of what the
// message held.
var errErasureReply = errors.New("account erasure reply: invalid event")

// replyOutcomes are ErasureReplies' results, for the metrics.
var replyOutcomes = []string{"confirmed", "repeated", "unasked", "unknown_request"}

// ErasureReplies takes the services' replies to the erasure event: each one
// confirms its service's step of the deletion request, once. Only a reply to
// an event core published for that request and that service confirms
// anything; every other one goes to the DLQ.
type ErasureReplies struct {
	now func() time.Time

	mu         sync.Mutex
	results    map[string]map[string]int64
	mismatches map[string]int64
}

// NewErasureReplies counts from zero; a nil now is the clock.
func NewErasureReplies(now func() time.Time) *ErasureReplies {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &ErasureReplies{now: now, results: map[string]map[string]int64{}, mismatches: map[string]int64{}}
}

// Subscription is core.erasure with r.
func (r *ErasureReplies) Subscription() events.Subscription {
	return events.Subscription{Queue: ErasureReplyQueue, Decode: DecodeErasureReply, Handle: r.handle}
}

// erasureReplyData is the data of <service>.account.erasure_completed.
type erasureReplyData struct {
	RequestID   string          `json:"request_id"`
	CompletedAt time.Time       `json:"completed_at"`
	Counts      json.RawMessage `json:"counts"`
}

// DecodeErasureReply reads a delivery on core.erasure. The routing key names
// the service, and the envelope's source and type must be that service's: a
// service confirms its own step and no other's. A delivery that does not hold
// together goes to the DLQ before anything of it is recorded.
func DecodeErasureReply(m events.Message) (events.Event, error) {
	e, err := events.DecodeCloudEvent(m)
	if err != nil {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	service, ok := erasure.ServiceForReply(m.RoutingKey)
	if !ok || e.Type != coreevents.CloudType(m.RoutingKey) {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	if _, err := readErasureReply(e, service); err != nil {
		return events.Event{}, events.ErrInvalidEnvelope
	}
	return e, nil
}

// readErasureReply checks the reply and returns what it says. Fields it does
// not know are left alone.
func readErasureReply(e events.Event, service erasure.Service) (user.ErasureReply, error) {
	key := service.ReplyRoutingKey()
	if key == "" || e.Source != service.EventSource || e.Type != coreevents.CloudType(key) || e.DataSchema != coreevents.DataSchema(key) {
		return user.ErasureReply{}, errErasureReply
	}
	if id, err := uuid.Parse(e.ID); err != nil || id.String() != e.ID {
		return user.ErasureReply{}, errErasureReply
	}
	var data erasureReplyData
	if err := json.NewDecoder(bytes.NewReader(e.Data)).Decode(&data); err != nil || data.CompletedAt.IsZero() {
		return user.ErasureReply{}, errErasureReply
	}
	requestID, err := uuid.Parse(data.RequestID)
	if err != nil || requestID == uuid.Nil || requestID.String() != data.RequestID {
		return user.ErasureReply{}, errErasureReply
	}
	counts, err := erasure.ParseCounts(data.Counts)
	if err != nil {
		return user.ErasureReply{}, errErasureReply
	}
	return user.ErasureReply{RequestID: requestID, Step: service.Step, Counts: counts}, nil
}

func (r *ErasureReplies) handle(ctx context.Context, tx pgx.Tx, e events.Event) error {
	service, ok := erasure.ServiceForReply(strings.TrimPrefix(e.Type, coreevents.TypePrefix))
	if !ok {
		return events.Permanent(errErasureReply)
	}
	reply, err := readErasureReply(e, service)
	if err != nil {
		return events.Permanent(err)
	}
	reply.ReceivedAt = r.now()
	outcome, err := user.ConfirmErasureReply(ctx, tx, reply)
	switch {
	case errors.Is(err, user.ErrNotFound):
		r.count(service.Name, "unknown_request")
		return events.Permanent(errors.New("account erasure reply: unknown request"))
	case errors.Is(err, user.ErrErasureReplyUnasked):
		r.count(service.Name, "unasked")
		return events.Permanent(err)
	case err != nil:
		return fmt.Errorf("account erasure reply request_id=%s: %w", reply.RequestID, err)
	}
	events.AfterCommit(ctx, func() {
		result := "repeated"
		if outcome.Confirmed {
			result = "confirmed"
		}
		r.count(service.Name, result)
		if outcome.Mismatch {
			r.mu.Lock()
			r.mismatches[service.Name]++
			r.mu.Unlock()
		}
	})
	return nil
}

func (r *ErasureReplies) count(service, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.results[service] == nil {
		r.results[service] = map[string]int64{}
	}
	r.results[service][result]++
}

// Prometheus renders the replies by service and result, and the replies whose
// counts were not the ones HTTP had confirmed the step with. Every series is
// there from the start.
func (r *ErasureReplies) Prometheus() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var replies, mismatches strings.Builder
	replies.WriteString("# TYPE skylab_account_erasure_replies_total counter\n")
	mismatches.WriteString("# TYPE skylab_account_erasure_reply_mismatch_total counter\n")
	for _, service := range erasure.Registry() {
		if service.EventSource == "" {
			continue
		}
		for _, result := range replyOutcomes {
			fmt.Fprintf(&replies, "skylab_account_erasure_replies_total{service=%q,result=%q} %d\n", service.Name, result, r.results[service.Name][result])
		}
		fmt.Fprintf(&mismatches, "skylab_account_erasure_reply_mismatch_total{service=%q} %d\n", service.Name, r.mismatches[service.Name])
	}
	return replies.String() + mismatches.String()
}
