package main

import (
	"fmt"
	"strings"

	"github.com/skylab-kulubu/skykit-go/events"
)

// Core's side of the broker (ADR-0071, docs/integration-events.md): the
// consumer of Integration events and the publisher of core's own events
// (docs/core-events.md) are skykit-go's events package; what is core's is
// the two switches, the connections' name and its retry exchange.
const (
	// eventsEnabledEnv turns the consumer on with true. Off (the default),
	// core never connects to RabbitMQ.
	eventsEnabledEnv = "EVENTS_ENABLED"
	// eventsPublishEnv turns the publisher of core's own events on with
	// true (docs/core-events.md); it needs eventsEnabledEnv=true, whose
	// broker settings it shares. Off (the default), core publishes nothing
	// and records no member events.
	eventsPublishEnv = "EVENTS_PUBLISH_ENABLED"
	// eventsConnectionName is core's connections' name in the management
	// UI: core-backend, and core-backend-publisher for the publishing one.
	eventsConnectionName = "core-backend"
	// retryExchange is the direct exchange core publishes a delivery's
	// copy to, by its wait queue's name, and the one the wait queues
	// dead-letter it back through (docs/integration-events.md "Delayed
	// retries"): the only exchange besides core.events core's user may
	// write to.
	retryExchange = "core.retry"
	// eventsAppID is the AMQP app-id of core's own events.
	eventsAppID = "core"
)

// eventsSettings is how core reaches the broker: its switches and, on, the
// broker (events.BrokerFromEnv: RABBITMQ_*). The password is never printed.
type eventsSettings struct {
	Enabled bool
	// Publish is the publisher's switch (eventsPublishEnv).
	Publish bool
	Broker  events.Broker
}

// eventsSettingsFromEnv reads the variables. Off, nothing else is read. On, the
// broker's host, the user name and the password are required. A value core
// cannot read is an error, which names the variable and never the value.
func eventsSettingsFromEnv(getenv func(string) string) (eventsSettings, error) {
	var config eventsSettings
	switch raw := strings.TrimSpace(getenv(eventsPublishEnv)); raw {
	case "", "false":
	case "true":
		config.Publish = true
	default:
		return eventsSettings{}, fmt.Errorf("%s must be true or false", eventsPublishEnv)
	}
	switch raw := strings.TrimSpace(getenv(eventsEnabledEnv)); raw {
	case "", "false":
		if config.Publish {
			return eventsSettings{}, fmt.Errorf("%s=true needs %s=true: the publisher uses its broker settings", eventsPublishEnv, eventsEnabledEnv)
		}
		return config, nil
	case "true":
		config.Enabled = true
	default:
		return eventsSettings{}, fmt.Errorf("%s must be true or false", eventsEnabledEnv)
	}
	broker, err := events.BrokerFromEnv(getenv)
	if err != nil {
		return eventsSettings{}, fmt.Errorf("%w (%s=true)", err, eventsEnabledEnv)
	}
	broker.ConnectionName = eventsConnectionName
	config.Broker = broker
	return config, nil
}

// String is the startup line's summary: the broker, the vhost and the user,
// never the password.
func (c eventsSettings) String() string {
	if !c.Enabled {
		return fmt.Sprintf("off (%s=false); core does not connect to RabbitMQ", eventsEnabledEnv)
	}
	publish := "core's events off (" + eventsPublishEnv + "=false)"
	if c.Publish {
		publish = "core's events on " + "core.events"
	}
	return fmt.Sprintf("on, %s; %s", c.Broker, publish)
}

// GoString keeps %#v from printing the password.
func (c eventsSettings) GoString() string { return "eventsSettings{" + c.String() + "}" }
