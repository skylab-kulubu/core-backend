package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/formsfeed"
	"github.com/skylab-kulubu/core-backend/internal/memberstate"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/events"
)

// startEvents starts the Integration events side of core
// (docs/integration-events.md): the hourly cleanup of consumed_events,
// always, and with EVENTS_ENABLED=true the consumer, which connects to
// RabbitMQ in the background (a broker that is down never holds up startup or
// readiness). Off, core never connects. The consumer reads core.keycloak,
// whose events wake the user sync and the communication preference cleanup
// and remove a person Keycloak deleted outside the erasure saga
// (keycloakEvents; a part that is off acks its events unread). With forms
// (EVENTS_FORMS_ENABLED=true) it reads core.forms too, whose events write
// Tickets, mark feedback invites answered and close feedback forms' reminders
// by the one Ticket rule (formsfeed). The hourly cleanup of
// forms_record_versions runs always, as consumed_events'. With erasureReplies
// it reads core.erasure, the services' replies to core's erasure event
// (docs/account-erasure-command.md §13). With core (the
// publishing side, EVENTS_PUBLISH_ENABLED=true; docs/core-events.md) it runs
// the publisher's connection, the outbox's relay and the record of people's
// relations. It returns what /v1/metrics shows and a channel that closes
// once all have stopped. config is eventsSettingsFromEnv's.
func startEvents(ctx context.Context, pool *pgxpool.Pool, config eventsSettings, publishing *events.PublishConnection,
	keycloak *keycloakHandling, forms *formsfeed.Recorder, core *coreEventParts, erasureReplies *account.ErasureReplies) (interface{ Prometheus() string }, <-chan struct{}) {
	store := events.NewPostgres(pool)
	cleanup := events.NewRetention(store, log.Printf)
	// slog's records (docs/observability.md): the consumer's lines carry
	// its span's trace_id and span_id; msg is the event's name.
	cleanup.SetLogger(slog.Default())
	cleanupStopped := cleanup.Run(ctx)
	versionsStopped := formsfeed.RunVersionCleanup(ctx, pool, log.Printf)
	var consumer *events.Consumer
	consumerStopped := (<-chan struct{})(closedChannel())
	if config.Enabled {
		var err error
		consumer, err = events.NewConsumer(config.Broker, store, events.Options{RetryExchange: retryExchange, Logger: slog.Default(), Publishing: publishing})
		if err != nil {
			obslog.Fatal(err)
		}
		if keycloak.logf == nil {
			keycloak.logf = log.Printf
		}
		if err := consumer.Subscribe(keycloakEvents(keycloak)); err != nil {
			obslog.Fatal(err)
		}
		log.Printf("integration events: %s %s", keycloakQueue, keycloak)
		if forms != nil {
			if err := consumer.Subscribe(formsfeed.Subscription(forms)); err != nil {
				obslog.Fatal(err)
			}
			log.Printf("integration events: %s on (%s=true)", formsfeed.Queue, formsEventsEnv)
		} else {
			log.Printf("integration events: %s off (%s=false); its events wait in the queue", formsfeed.Queue, formsEventsEnv)
		}
		if erasureReplies != nil {
			if err := consumer.Subscribe(erasureReplies.Subscription()); err != nil {
				obslog.Fatal(err)
			}
			log.Printf("integration events: %s on (%s is set)", account.ErasureReplyQueue, erasure.TransportsEnv)
		}
		consumerStopped = consumer.Run(ctx)
	} else if forms != nil {
		log.Printf("integration events: %s=true reads no %s while %s=false; the pulls from Forms run (docs/form-pulls.md)", formsEventsEnv, formsfeed.Queue, eventsEnabledEnv)
	}
	log.Printf("integration events: %s", config)
	publishers := []<-chan struct{}{}
	if core == nil {
		// Off: the erasure request's trigger marks nobody
		// (docs/core-events.md "Off by default").
		if err := memberstate.SetEnabled(ctx, pool, false); err != nil {
			log.Printf(`{"event":"member_state_disable_failed","level":"warn","error":%q}`, err.Error())
		}
	}
	if core != nil {
		publishers = append(publishers, core.relay.Run(ctx), core.recorder.Run(ctx))
		log.Printf("integration events: core's member events on %s (%s=true): outbox relay, hourly pass", coreevents.Exchange, eventsPublishEnv)
	}
	done := make(chan struct{})
	go func() {
		<-consumerStopped
		<-cleanupStopped
		<-versionsStopped
		for _, stopped := range publishers {
			<-stopped
		}
		// Everything that publishes has stopped.
		if core != nil {
			core.publisher.Close()
		}
		publishing.Close()
		close(done)
	}()
	metrics := eventsMetrics{consumer: consumer, cleanup: cleanup, core: core, publishing: publishing, erasureReplies: erasureReplies}
	if consumer != nil {
		metrics.keycloak = keycloak
	}
	return metrics, done
}

// erasureRepliesFor is the reader of the services' replies to the erasure
// event: nil while the erasure worker is off or every service is asked over
// HTTP by default (ACCOUNT_ERASURE_TRANSPORTS unset). A service asked with the
// event needs core's publisher and consumer, or its step would wait for a
// reply no one was asked for.
func erasureRepliesFor(workerEnabled bool, config erasure.Config, broker eventsSettings) (*account.ErasureReplies, error) {
	if !workerEnabled || config.Transports == nil {
		return nil, nil
	}
	if config.Transports.Publishes() && (!broker.Enabled || !broker.Publish) {
		return nil, fmt.Errorf("%s asks a service with the erasure event: it needs %s=true and %s=true",
			erasure.TransportsEnv, eventsEnabledEnv, eventsPublishEnv)
	}
	return account.NewErasureReplies(nil), nil
}

// publishingFor is core's one publishing connection when the broker is on
// (it dials when a publisher first needs it); nil when off.
func publishingFor(config eventsSettings) *events.PublishConnection {
	if !config.Enabled {
		return nil
	}
	return events.NewPublishConnection(config.Broker)
}

// brokerConfig is eventsSettingsFromEnv; a setting core cannot read stops
// startup, naming the variable and never its value.
func brokerConfig(getenv func(string) string) eventsSettings {
	config, err := eventsSettingsFromEnv(getenv)
	if err != nil {
		obslog.Fatal(err)
	}
	return config
}

func closedChannel() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// eventsMetrics is the consumer's metrics (enabled 0 when it is off), the
// cleanup's and, when the consumer is on, core.keycloak's count of people
// deleted outside the erasure saga. core.forms' counters are formsMetrics'
// (the pulls share its recorder).
type eventsMetrics struct {
	consumer   *events.Consumer
	cleanup    *events.Retention
	keycloak   *keycloakHandling
	core       *coreEventParts
	publishing *events.PublishConnection
	// erasureReplies is nil while core.erasure is not read.
	erasureReplies *account.ErasureReplies
}

func (m eventsMetrics) Prometheus() string {
	out := m.consumer.Prometheus() + m.cleanup.Prometheus()
	if m.keycloak != nil {
		out += m.keycloak.prometheus()
	}
	publish := 0
	if m.core != nil {
		publish = 1
		out += m.core.relay.Prometheus() + m.core.recorder.Prometheus()
	}
	out += m.publishing.Prometheus() + m.erasureReplies.Prometheus()
	return out + fmt.Sprintf("# TYPE skylab_core_events_publish_enabled gauge\nskylab_core_events_publish_enabled %d\n", publish)
}
