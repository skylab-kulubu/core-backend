package events

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Delayed retries (docs/integration-events.md "Delayed retries"): a
// transient failure the in-process retries did not get past is handed to a
// wait queue ops sets up, <queue>.retry.<wait> (core.forms.retry.10s), whose
// message TTL is that wait and whose dead-letter exchange takes the message
// back to the queue when the wait is over. Core publishes the copy to
// RetryExchange (the only exchange its user may write to), waits for the
// broker's confirm, and only then acks the delivery: a crash in between
// leaves two copies, and the second is a duplicate (consumed_events).
const (
	// RetryExchange is the direct exchange core publishes a delivery's
	// copy to, by its wait queue's name, and the one the wait queues
	// dead-letter it back through, by the queue's name.
	RetryExchange = "core.retry"
	// RetryCountHeader is how many delayed retries the copy has had: 1 in
	// the first wait queue. Read only from a delivery RetryExchange
	// brought back: a publisher's header, or ops' put-back from the DLQ
	// (which comes through the default exchange), starts from 0.
	RetryCountHeader = "skylab-retry-count"
	// RetryRoutingKeyHeader is the routing key the event was first
	// published with (Keycloak's provider puts the realm in it): the copy
	// comes back by the queue's name.
	RetryRoutingKeyHeader = "skylab-retry-routing-key"
)

// DefaultRetryWaits are the delayed retries' waits, after the in-process
// ones: about an hour and eleven minutes from the first failure to the DLQ.
// Each is a wait queue's TTL in ops' topology, and its name.
var DefaultRetryWaits = []time.Duration{10 * time.Second, time.Minute, 10 * time.Minute, time.Hour}

// retryPublishTimeout bounds one copy's publish and its confirm.
const retryPublishTimeout = 10 * time.Second

// WaitName is a wait as its wait queue's name ends: 10s, 1m, 10m, 1h, and
// 250ms for a test's.
func WaitName(wait time.Duration) string {
	switch {
	case wait <= 0:
		return "0s"
	case wait%time.Hour == 0:
		return strconv.FormatInt(int64(wait/time.Hour), 10) + "h"
	case wait%time.Minute == 0:
		return strconv.FormatInt(int64(wait/time.Minute), 10) + "m"
	case wait%time.Second == 0:
		return strconv.FormatInt(int64(wait/time.Second), 10) + "s"
	default:
		return strconv.FormatInt(int64(wait/time.Millisecond), 10) + "ms"
	}
}

// WaitQueue is queue's wait queue for wait: core.forms.retry.10s.
func WaitQueue(queue string, wait time.Duration) string {
	return queue + ".retry." + WaitName(wait)
}

// retriesOf is how many delayed retries d has had. Only a delivery that came
// back through RetryExchange counts them; any other way in (the publisher,
// ops' put-back from the DLQ through the default exchange) is a fresh start.
func retriesOf(d amqp.Delivery) int {
	if d.Exchange != RetryExchange {
		return 0
	}
	n, ok := headerInt(d.Headers[RetryCountHeader])
	if !ok || n < 0 {
		return 0
	}
	return n
}

// routingKeyOf is the key the event was first published with: a copy that
// came back from a wait queue (RetryExchange), or was put back from the DLQ
// by ops (the default exchange, which only ops may write to), carries it in
// RetryRoutingKeyHeader; any other delivery has its own.
func routingKeyOf(d amqp.Delivery) string {
	if d.Exchange == RetryExchange || d.Exchange == "" {
		if key, ok := d.Headers[RetryRoutingKeyHeader].(string); ok && key != "" {
			return key
		}
	}
	return d.RoutingKey
}

// headerInt reads a whole number AMQP may carry in any of its integer types.
func headerInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		return int(n), true
	}
	return 0, false
}

// brokerHeaders are the headers the broker writes on a dead-lettered or
// redelivered message. A copy leaves them behind: it is a new message, and
// the wait queue's dead-lettering writes its own.
var brokerHeaders = []string{
	"x-death", "x-delivery-count",
	"x-first-death-exchange", "x-first-death-queue", "x-first-death-reason",
	"x-last-death-exchange", "x-last-death-queue", "x-last-death-reason",
}

// retryCopy is d as it goes to a wait queue: the same body, message id,
// type and content type (the event's id stays the same, so the copy is the
// same event), persistent, with its count of delayed retries and the
// routing key it was first published with. The user id is left out (the
// broker checks it against the publishing user) and so is an expiration.
func retryCopy(d amqp.Delivery, retries int) amqp.Publishing {
	headers := amqp.Table{}
	for k, v := range d.Headers {
		headers[k] = v
	}
	for _, k := range brokerHeaders {
		delete(headers, k)
	}
	if _, ok := headers[RetryRoutingKeyHeader].(string); !ok || (d.Exchange != RetryExchange && d.Exchange != "") {
		headers[RetryRoutingKeyHeader] = d.RoutingKey
	}
	headers[RetryCountHeader] = int32(retries)
	return amqp.Publishing{
		Headers:         headers,
		ContentType:     d.ContentType,
		ContentEncoding: d.ContentEncoding,
		DeliveryMode:    amqp.Persistent,
		Priority:        d.Priority,
		CorrelationId:   d.CorrelationId,
		ReplyTo:         d.ReplyTo,
		MessageId:       d.MessageId,
		Timestamp:       d.Timestamp,
		Type:            d.Type,
		AppId:           d.AppId,
		Body:            d.Body,
	}
}

// retryPublisher hands a copy to a wait queue: nil once the broker has
// confirmed it was routed and stored.
type retryPublisher interface {
	publish(ctx context.Context, waitQueue string, msg amqp.Publishing) error
	close()
}

// brokerRetry publishes on a connection of its own ("core-backend-retry"),
// opened when the first copy needs it and again after it is lost:
// RabbitMQ blocks a connection that publishes when a resource alarm goes
// off, and the consumer's connection must keep acking then. One channel in
// confirm mode serves every copy, one at a time, mandatory: a wait queue
// that is missing comes back as a return, a full one as a nack, a refused
// permission as the channel's close, and every one of them is an error.
//
// Nothing waits on the broker for longer than retryPublishTimeout, which
// the AMQP calls without a context (opening the channel, confirm mode,
// closing) are held to as well. While the broker says the connection is
// blocked (connection.blocked: a memory or disk alarm) a copy fails at
// once and its delivery goes to the DLQ; the connection is kept, so the
// next copy goes as soon as the broker unblocks it. A broker that does not
// answer in time otherwise costs the connection, closed with a deadline.
type brokerRetry struct {
	config Config
	dial   func(Config) (*amqp.Connection, error)

	mu       sync.Mutex
	conn     *amqp.Connection
	blocked  *atomic.Bool
	ch       *amqp.Channel
	returned chan amqp.Return
	closed   chan *amqp.Error
}

// errBlocked is a copy refused at once while the broker blocks the
// connection.
var errBlocked = errors.New("the broker blocks the retry connection (a resource alarm)")

func (r *brokerRetry) publish(ctx context.Context, waitQueue string, msg amqp.Publishing) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, retryPublishTimeout)
	defer cancel()
	if err := r.ready(ctx); err != nil {
		return err
	}
	// Nothing is left over from an earlier copy (each was answered, or
	// its channel let go), but a return must never be read as this one's.
	select {
	case <-r.returned:
	default:
	}
	confirm, err := r.ch.PublishWithDeferredConfirmWithContext(ctx, RetryExchange, waitQueue, true, false, msg)
	if err != nil {
		r.dropChannel()
		return fmt.Errorf("publish to %s: %w", waitQueue, err)
	}
	acked, err := confirm.WaitContext(ctx)
	if err != nil {
		if r.blocked.Load() {
			// The broker blocked the connection on this publish: the
			// channel is let go (closing it would wait for the alarm),
			// the connection kept, and the next copy fails at once.
			r.dropChannel()
			return fmt.Errorf("publish to %s: %w", waitQueue, errBlocked)
		}
		r.drop()
		return fmt.Errorf("publish to %s: no confirm: %w", waitQueue, err)
	}
	// The broker sends a mandatory message's return before its ack, and
	// the library hands it over before it settles the confirm. A channel
	// the broker closed closes this one too: that is no return.
	select {
	case ret, ok := <-r.returned:
		if ok {
			return fmt.Errorf("publish to %s: unroutable (%d %s): is the wait queue set up?", waitQueue, ret.ReplyCode, ret.ReplyText)
		}
	default:
	}
	if !acked {
		if r.ch.IsClosed() {
			var amqpErr *amqp.Error
			select {
			case amqpErr = <-r.closed:
			default:
			}
			r.ch = nil
			if amqpErr != nil {
				return fmt.Errorf("publish to %s: %w", waitQueue, amqpErr)
			}
			return fmt.Errorf("publish to %s: the channel closed", waitQueue)
		}
		return fmt.Errorf("publish to %s: the broker refused it (a full wait queue?)", waitQueue)
	}
	return nil
}

// ready opens the connection and the channel when they are not there, each
// within ctx, and fails at once while the broker blocks the connection.
func (r *brokerRetry) ready(ctx context.Context) error {
	if r.conn == nil || r.conn.IsClosed() {
		r.conn, r.ch = nil, nil
		conn, err := within(ctx, func() (*amqp.Connection, error) { return r.dial(r.config) },
			func(late *amqp.Connection) { closeSoon(late) })
		if err != nil {
			return fmt.Errorf("retry connection: %w", err)
		}
		blocked := new(atomic.Bool)
		notes := conn.NotifyBlocked(make(chan amqp.Blocking, 1))
		go func() {
			for b := range notes {
				blocked.Store(b.Active)
			}
		}()
		r.conn, r.blocked = conn, blocked
	}
	if r.blocked.Load() {
		return errBlocked
	}
	if r.ch != nil && !r.ch.IsClosed() {
		return nil
	}
	conn := r.conn
	ch, err := within(ctx, func() (*amqp.Channel, error) {
		ch, err := conn.Channel()
		if err != nil {
			return nil, err
		}
		if err := ch.Confirm(false); err != nil {
			go func() { _ = ch.Close() }()
			return nil, err
		}
		return ch, nil
	}, func(late *amqp.Channel) { go func() { _ = late.Close() }() })
	if err != nil {
		if ctx.Err() != nil {
			r.drop()
		}
		return fmt.Errorf("retry channel: %w", err)
	}
	r.ch = ch
	r.returned = ch.NotifyReturn(make(chan amqp.Return, 1))
	r.closed = ch.NotifyClose(make(chan *amqp.Error, 1))
	return nil
}

// dropChannel lets the channel go: its close waits in the background (on a
// blocked connection, until the broker unblocks it or the connection
// closes).
func (r *brokerRetry) dropChannel() {
	if ch := r.ch; ch != nil {
		go func() { _ = ch.Close() }()
	}
	r.ch = nil
}

// drop lets the connection go, closed with a deadline.
func (r *brokerRetry) drop() {
	closeSoon(r.conn)
	r.conn, r.ch = nil, nil
}

func (r *brokerRetry) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop()
}

// closeTimeout bounds a close the broker may never answer (a blocked
// connection).
const closeTimeout = 2 * time.Second

// closeSoon closes conn, giving the broker closeTimeout to answer.
func closeSoon(conn *amqp.Connection) {
	if conn != nil {
		_ = conn.CloseDeadline(time.Now().Add(closeTimeout))
	}
}

// within runs call and waits for it until ctx ends. A result that comes
// after is handed to late (to close it); the call itself ends when what it
// waits on is closed.
func within[T any](ctx context.Context, call func() (T, error), late func(T)) (T, error) {
	type result struct {
		v   T
		err error
	}
	got := make(chan result, 1)
	go func() {
		v, err := call()
		got <- result{v, err}
	}()
	select {
	case res := <-got:
		return res.v, res.err
	case <-ctx.Done():
		go func() {
			if res := <-got; res.err == nil && late != nil {
				late(res.v)
			}
		}()
		var zero T
		return zero, ctx.Err()
	}
}
