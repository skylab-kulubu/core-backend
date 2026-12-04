package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// The publisher of core's own events (ADR-0071's 2026-12-04 addendum,
// docs/core-events.md): they go out on core.events from the outbox
// (internal/coreevents), one at a time, each confirmed by the broker before
// its outbox row goes, on a channel of core's publishing connection.

// Publishing is one message to publish: the outbox row's id (the
// CloudEvents id and the AMQP message-id), its routing key, its CloudEvents
// type (the AMQP type) and its CloudEvents body.
type Publishing struct {
	ID         string
	RoutingKey string
	Type       string
	Body       []byte
	// Time is the event's time, the AMQP timestamp.
	Time time.Time
}

// The ways a publish fails; each leaves the outbox row for a later try.
var (
	// ErrNotConnected: the publisher has no channel open now.
	ErrNotConnected = errors.New("events: publisher not connected")
	// ErrNacked: the broker refused the message (basic.nack).
	ErrNacked = errors.New("events: publish nacked by the broker")
	// ErrReturned: the message had nowhere to go (basic.return of a
	// mandatory message: no binding and no alternate exchange).
	ErrReturned = errors.New("events: publish returned unroutable")
	// ErrConfirmTimeout: no confirm came within ConfirmTimeout.
	ErrConfirmTimeout = errors.New("events: publish not confirmed in time")
)

// PublishFailure is the metric label of a failed publish.
func PublishFailure(err error) string {
	switch {
	case errors.Is(err, ErrNotConnected):
		return "not_connected"
	case errors.Is(err, ErrNacked):
		return "nacked"
	case errors.Is(err, ErrReturned):
		return "returned"
	case errors.Is(err, ErrConfirmTimeout):
		return "timeout"
	}
	return "closed"
}

const (
	// ConfirmTimeout bounds the wait for one message's confirm.
	ConfirmTimeout = 10 * time.Second
	// AppID is the AMQP app-id core's messages carry.
	AppID = "core"
	// returnBuffer holds the broker's returns until the publish that
	// caused them reads them (a return comes before its message's ack).
	returnBuffer = 16
)

// Publisher keeps one channel in confirm mode on core's publishing
// connection (PublishConnection, shared with the delayed retries' copies),
// and opens it again, with the consumer's growing wait, when the channel or
// the connection is lost. Publish is safe to call from several goroutines;
// the messages go one at a time.
type Publisher struct {
	conn       *PublishConnection
	exchange   string
	minBackoff time.Duration
	maxBackoff time.Duration
	logf       func(string, ...any)

	mu      sync.Mutex // one publish at a time
	stateMu sync.Mutex
	ch      *amqp.Channel
	returns chan amqp.Return
	metrics publisherMetrics
}

// PublisherOptions are a Publisher's settings; zero values take the
// defaults.
type PublisherOptions struct {
	MinBackoff, MaxBackoff time.Duration
	Logf                   func(format string, args ...any)
}

// NewPublisher publishes on exchange through conn.
func NewPublisher(conn *PublishConnection, exchange string, options PublisherOptions) *Publisher {
	p := &Publisher{
		conn: conn, exchange: exchange,
		minBackoff: options.MinBackoff, maxBackoff: options.MaxBackoff,
		logf: options.Logf,
	}
	if p.minBackoff <= 0 {
		p.minBackoff = minBackoff
	}
	if p.maxBackoff < p.minBackoff {
		p.maxBackoff = max(maxBackoff, p.minBackoff)
	}
	if p.logf == nil {
		p.logf = func(string, ...any) {}
	}
	return p
}

// Run opens the confirm channel and keeps it until ctx ends, opening it
// again (and the connection, when it was lost) with a growing wait. It never
// blocks the caller; the channel it returns closes once Run has stopped (the
// connection is its owner's to close).
func (p *Publisher) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait := backoff{min: p.minBackoff, max: p.maxBackoff}
		for ctx.Err() == nil {
			lost, err := p.session(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				p.metrics.connectFailed()
				p.logf(`{"event":"events_publisher_connect_failed","level":"warn","broker":%q,"error":%q}`, p.conn.config.addr(), p.redact(err))
				sleep(ctx, wait.next())
				continue
			}
			wait.reset()
			p.logf(`{"event":"events_publisher_connection_lost","level":"warn","error":%q}`, p.redact(lost))
			sleep(ctx, wait.next())
		}
	}()
	return done
}

// session opens the confirm channel and serves until the channel (or its
// connection) closes (lost) or ctx ends. err is a session that never opened.
func (p *Publisher) session(ctx context.Context) (lost error, err error) {
	ch, err := p.conn.Channel()
	if err != nil {
		return nil, err
	}
	defer func() { _ = ch.Close() }()
	if err := ch.Confirm(false); err != nil {
		return nil, err
	}
	returns := ch.NotifyReturn(make(chan amqp.Return, returnBuffer))
	chClosed := ch.NotifyClose(make(chan *amqp.Error, 1))
	p.setChannel(ch, returns)
	p.logf(`{"event":"events_publisher_connected","broker":%q,"vhost":%q,"exchange":%q}`, p.conn.config.addr(), p.conn.config.Vhost, p.exchange)
	defer p.setChannel(nil, nil)
	lost = errors.New("channel closed")
	select {
	case <-ctx.Done():
		return nil, nil
	case amqpErr, ok := <-chClosed:
		if ok && amqpErr != nil {
			lost = amqpErr
		}
	}
	return lost, nil
}

func (p *Publisher) setChannel(ch *amqp.Channel, returns chan amqp.Return) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	p.ch, p.returns = ch, returns
	p.metrics.setConnected(ch != nil)
}

func (p *Publisher) channel() (*amqp.Channel, chan amqp.Return) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.ch, p.returns
}

// Connected reports whether a confirm channel is open now.
func (p *Publisher) Connected() bool {
	ch, _ := p.channel()
	return ch != nil
}

// Publish sends m persistent and mandatory, with m.RoutingKey,
// and waits for the broker's confirm. nil only when the broker acked it and
// did not return it: a message routed through the exchange's alternate
// exchange counts as routed (RabbitMQ: the AE's message is not returned).
// Any error leaves the message unsent as far as the caller knows; sending
// it again is safe (the consumers drop repeats by its id).
func (p *Publisher) Publish(ctx context.Context, m Publishing) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, returns := p.channel()
	if ch == nil {
		return ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, ConfirmTimeout)
	defer cancel()
	confirm, err := ch.PublishWithDeferredConfirmWithContext(ctx, p.exchange, m.RoutingKey, true, false, amqp.Publishing{
		ContentType:  CloudEventsContentType,
		DeliveryMode: amqp.Persistent,
		MessageId:    m.ID,
		Type:         m.Type,
		AppId:        AppID,
		Timestamp:    m.Time,
		Body:         m.Body,
	})
	if err != nil {
		return fmt.Errorf("events: publish: %w", err)
	}
	acked, err := confirm.WaitContext(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ErrConfirmTimeout
		}
		return err
	}
	// The broker sends a mandatory message's return before its ack: when
	// the ack is here, the return, if any, is in the buffer.
	returned := false
	for draining := true; draining; {
		select {
		case r, open := <-returns:
			switch {
			case !open:
				// The channel closed: the library closed its returns.
				draining = false
			case r.MessageId == m.ID:
				returned = true
			}
		default:
			draining = false
		}
	}
	switch {
	case returned:
		return ErrReturned
	case !acked:
		return ErrNacked
	}
	return nil
}

func (p *Publisher) redact(err error) string {
	if err == nil {
		return ""
	}
	return (&Consumer{config: p.conn.config}).redact(err)
}

// Prometheus is the publisher's connection state and failed connects.
func (p *Publisher) Prometheus() string {
	if p == nil {
		return ""
	}
	return p.metrics.prometheus()
}

type publisherMetrics struct {
	mu              sync.Mutex
	connected       bool
	connectFailures int64
}

func (m *publisherMetrics) setConnected(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connected = on
}

func (m *publisherMetrics) connectFailed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connectFailures++
}

func (m *publisherMetrics) prometheus() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	connected := 0
	if m.connected {
		connected = 1
	}
	return fmt.Sprintf("# TYPE skylab_events_publisher_connected gauge\nskylab_events_publisher_connected %d\n"+
		"# TYPE skylab_events_publisher_connect_failures_total counter\nskylab_events_publisher_connect_failures_total %d\n",
		connected, m.connectFailures)
}
