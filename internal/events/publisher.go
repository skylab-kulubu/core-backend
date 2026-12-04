package events

import (
	"context"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// The publisher of core's own events (ADR-0071's 2026-12-04 addenda,
// docs/core-events.md): they go out on core.events from the outbox
// (internal/coreevents), one at a time, each confirmed by the broker before
// its outbox row goes, on a confirm channel of core's publishing
// connection (PublishConnection), with the delayed retries' protections:
// nothing waits on the broker for longer than ConfirmTimeout, and while the
// broker blocks the connection (a resource alarm) a publish fails at once.

// Publishing is one message to publish: the outbox row's id (the
// CloudEvents id and the AMQP message-id), its routing key, its CloudEvents
// type (the AMQP type), its CloudEvents body and its time.
type Publishing struct {
	ID         string
	RoutingKey string
	Type       string
	Body       []byte
	Time       time.Time
}

const (
	// ConfirmTimeout bounds one message's publish and its confirm, the
	// channel's opening included.
	ConfirmTimeout = 10 * time.Second
	// AppID is the AMQP app-id core's messages carry.
	AppID = "core"
)

// Publisher publishes on exchange through its own confirm channel on the
// publishing connection. Publish is safe to call from several goroutines;
// the messages go one at a time.
type Publisher struct {
	exchange string
	confirm  confirmChannel
}

// NewPublisher publishes on exchange through conn.
func NewPublisher(conn *PublishConnection, exchange string) *Publisher {
	return &Publisher{exchange: exchange, confirm: confirmChannel{conn: conn}}
}

// Publish sends m persistent and mandatory with m.RoutingKey and waits for
// the broker's confirm: nil only when the broker acked it and did not return
// it (a message routed through the exchange's alternate exchange counts as
// routed). Any error leaves the message unsent as far as the caller knows
// (PublishFailure names why); sending it again is safe (consumers drop
// repeats by its id). Opening the connection or the channel, and a broker
// that blocks the connection, are among the failures: they wait no longer
// than ConfirmTimeout, and a blocked connection fails at once.
func (p *Publisher) Publish(ctx context.Context, m Publishing) error {
	ctx, cancel := context.WithTimeout(ctx, ConfirmTimeout)
	defer cancel()
	return p.confirm.publish(ctx, p.exchange, m.RoutingKey, amqp.Publishing{
		ContentType:  CloudEventsContentType,
		DeliveryMode: amqp.Persistent,
		MessageId:    m.ID,
		Type:         m.Type,
		AppId:        AppID,
		Timestamp:    m.Time,
		Body:         m.Body,
	})
}

// Close lets the channel go; the connection is its owner's.
func (p *Publisher) Close() {
	if p != nil {
		p.confirm.close()
	}
}
