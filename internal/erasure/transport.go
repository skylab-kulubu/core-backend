package erasure

import (
	"fmt"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Transport is the way core asks a service to erase a person and learns that
// it did (docs/account-erasure-command.md §13).
type Transport string

const (
	// TransportHTTP sends the Erasure command; its 200 confirms the step.
	TransportHTTP Transport = "http"
	// TransportBoth publishes the erasure event and sends the command too.
	// Whichever confirms first confirms the step; a reply that comes after is
	// recorded and its counts compared. It proves the reply line before a
	// service is moved to TransportEvent.
	TransportBoth Transport = "both"
	// TransportEvent publishes the erasure event; the service's reply event
	// confirms the step.
	TransportEvent Transport = "event"
	// TransportManual sends nothing: an operator erases the person's data in
	// the service and records it (erasure-manual-step).
	TransportManual Transport = "manual"
)

// Publishes reports whether the service is asked with the erasure event.
func (t Transport) Publishes() bool { return t == TransportBoth || t == TransportEvent }

// Commands reports whether the service is sent the HTTP command.
func (t Transport) Commands() bool { return t == TransportHTTP || t == TransportBoth }

const (
	// TransportsEnv names every registry service's transport:
	// skynotify=event,skymail=event,forms=http,cms=manual. Unset, every
	// service's is TransportHTTP.
	TransportsEnv = "ACCOUNT_ERASURE_TRANSPORTS"
	// ReplyTimeoutEnv is how long after the erasure event's publishing a
	// service's missing reply sends the request to manual intervention.
	ReplyTimeoutEnv = "ACCOUNT_ERASURE_REPLY_TIMEOUT"
	// DefaultReplyTimeout is ReplyTimeoutEnv's default.
	DefaultReplyTimeout = 48 * time.Hour
)

// Transports is each registry step's transport. A step it does not hold is
// asked over HTTP.
type Transports map[user.DeletionStep]Transport

// Of is the step's transport.
func (t Transports) Of(step user.DeletionStep) Transport {
	if transport, ok := t[step]; ok {
		return transport
	}
	return TransportHTTP
}

// Publishes reports whether any service is asked with the erasure event.
func (t Transports) Publishes() bool {
	for _, transport := range t {
		if transport.Publishes() {
			return true
		}
	}
	return false
}

// TransportsFromEnv reads TransportsEnv. Set, it names every registry service
// exactly once with a known transport; a service without an event consumer
// (no EventSource) takes neither event nor both. An error names the variable
// and, at most, a registry service, never the value.
func TransportsFromEnv(getenv func(string) string) (Transports, error) {
	raw := strings.TrimSpace(getenv(TransportsEnv))
	if raw == "" {
		return nil, nil
	}
	transports := Transports{}
	for _, part := range strings.Split(raw, ",") {
		name, value, ok := strings.Cut(part, "=")
		service, known := ServiceNamed(strings.TrimSpace(name))
		if !ok || !known {
			return nil, fmt.Errorf("%s must be <service>=<http|both|event|manual>, separated by commas, for registry services only", TransportsEnv)
		}
		if _, twice := transports[service.Step]; twice {
			return nil, fmt.Errorf("%s names %s twice", TransportsEnv, service.Name)
		}
		transport := Transport(strings.TrimSpace(value))
		switch transport {
		case TransportHTTP, TransportBoth, TransportEvent, TransportManual:
		default:
			return nil, fmt.Errorf("%s: %s must be http, both, event or manual", TransportsEnv, service.Name)
		}
		if transport.Publishes() && service.EventSource == "" {
			return nil, fmt.Errorf("%s: %s reads no erasure event; it must be http or manual", TransportsEnv, service.Name)
		}
		transports[service.Step] = transport
	}
	for _, service := range registry {
		if _, ok := transports[service.Step]; !ok {
			return nil, fmt.Errorf("%s does not name %s", TransportsEnv, service.Name)
		}
	}
	return transports, nil
}

// ReplyRoutingKey is the routing key the service's reply comes with; empty for
// a service that reads no erasure event.
func (s Service) ReplyRoutingKey() string {
	if s.EventSource == "" {
		return ""
	}
	return s.Name + ".account.erasure_completed"
}

// ServiceForReply returns the registry entry whose reply comes with that
// routing key.
func ServiceForReply(routingKey string) (Service, bool) {
	for _, service := range registry {
		if key := service.ReplyRoutingKey(); key != "" && key == routingKey {
			return service, true
		}
	}
	return Service{}, false
}
