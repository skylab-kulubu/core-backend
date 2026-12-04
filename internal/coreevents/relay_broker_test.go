package coreevents_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/events"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/testrabbitmq"
)

// core's user on the broker, with the 2026-12-04 addendum's permissions:
// no configure, write to core.events only with core.-prefixed routing keys,
// read of core's own queues.
const (
	coreUser     = "core_test"
	corePassword = "core-test-password"
)

func insert(t *testing.T, pool *pgxpool.Pool, list ...coreevents.Event) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids, err := coreevents.Insert(ctx, tx, list...)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func get(t *testing.T, ch *amqp.Channel, queue string) (amqp.Delivery, bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d, ok, err := ch.Get(queue, true)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return d, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return amqp.Delivery{}, false
}

func waitConnected(t *testing.T, p *events.Publisher, want bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for p.Connected() != want {
		if time.Now().After(deadline) {
			t.Fatalf("publisher connected = %v, want %v", p.Connected(), want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func outboxRow(t *testing.T, pool *pgxpool.Pool, id string) (attempts int, lastError string, present bool) {
	t.Helper()
	var last *string
	err := pool.QueryRow(context.Background(), `SELECT attempts, last_error FROM core_event_outbox WHERE id = $1`, id).Scan(&attempts, &last)
	if err != nil {
		return 0, "", false
	}
	if last != nil {
		lastError = *last
	}
	return attempts, lastError, true
}

// The relay against a real RabbitMQ 4 with ops' topology: a bound type
// reaches its queue with the contract's properties and its row goes; a type
// nobody binds goes to unrouted through the alternate exchange (routed, as
// RabbitMQ counts it) and its row goes; without the alternate exchange the
// broker returns it (mandatory) and the row stays, put off; core's user may
// write nothing outside core.events; the publisher comes back after the
// broker drops its connection.
func TestRelayBroker(t *testing.T) {
	broker := testrabbitmq.Start(t)
	broker.AddUser(t, coreUser, corePassword, "^$", `^core\.events$`, `^core\.[a-z]+$`)
	broker.Ctl(t, "set_topic_permissions", "-p", testrabbitmq.Vhost, coreUser, coreevents.Exchange, `^core\.`, "^$")
	admin := broker.Admin(t)
	for _, x := range []struct{ name, kind string }{{coreevents.Exchange, "topic"}, {"unrouted", "fanout"}, {"forms.events", "topic"}} {
		if err := admin.ExchangeDeclare(x.name, x.kind, true, false, false, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"skymail.core", "unrouted"} {
		if _, err := admin.QueueDeclare(q, true, false, false, false, amqp.Table{"x-queue-type": "quorum"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"core.member.*", "core.yk.*", "core.account.*"} {
		if err := admin.QueueBind("skymail.core", key, coreevents.Exchange, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.QueueBind("unrouted", "", "unrouted", false, nil); err != nil {
		t.Fatal(err)
	}
	broker.Ctl(t, "set_policy", "-p", testrabbitmq.Vhost, "--apply-to", "exchanges", "events", `^[a-z]+\.events$`, `{"alternate-exchange":"unrouted"}`)

	pool := testpostgres.Start(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	config := events.Config{Enabled: true, Publish: true, Host: broker.Host, Port: broker.Port, Vhost: testrabbitmq.Vhost,
		Username: coreUser, Password: corePassword}
	publishing := events.NewPublishConnection(config)
	defer publishing.Close()
	publisher := events.NewPublisher(publishing, coreevents.Exchange, events.PublisherOptions{
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond, Logf: t.Logf,
	})
	stopped := publisher.Run(ctx)
	defer func() { cancel(); <-stopped }()
	waitConnected(t, publisher, true)
	relay := coreevents.NewRelay(pool, publisher, coreevents.RelayOptions{Logf: t.Logf})
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	sub := "5f7c2a8e-0000-4000-8000-000000000001"

	t.Run("bound and unbound types", func(t *testing.T) {
		ids := insert(t, pool,
			coreevents.Event{Type: coreevents.TypeMemberLeft, Time: at, Data: map[string]any{"sub": sub, "version": 3}},
			coreevents.Event{Type: "core.team.renamed", Time: at, Data: map[string]any{"team": "x"}})
		if n, err := relay.Pass(ctx); err != nil || n != 2 {
			t.Fatalf("pass: %d %v", n, err)
		}
		for _, id := range ids {
			if _, _, present := outboxRow(t, pool, id); present {
				t.Fatalf("row %s stayed after the broker confirmed it", id)
			}
		}
		d, ok := get(t, admin, "skymail.core")
		if !ok {
			t.Fatal("the bound event did not reach its queue")
		}
		if d.MessageId != ids[0] || d.Type != "com.yildizskylab.core.member.left" || d.AppId != "core" || d.DeliveryMode != amqp.Persistent ||
			d.ContentType != events.CloudEventsContentType || d.RoutingKey != coreevents.TypeMemberLeft || d.Timestamp.IsZero() {
			t.Fatalf("properties %+v", d)
		}
		e, err := events.DecodeCloudEvent(events.Message{Body: d.Body, ContentType: d.ContentType})
		if err != nil || e.ID != ids[0] || e.Source != coreevents.Source || !strings.Contains(string(e.Data), `"version":3`) {
			t.Fatalf("decoded %+v %v", e, err)
		}
		if _, ok := get(t, admin, "unrouted"); !ok {
			t.Fatal("the unbound event did not reach unrouted through the alternate exchange")
		}
	})

	t.Run("returned without an alternate exchange", func(t *testing.T) {
		broker.Ctl(t, "clear_policy", "-p", testrabbitmq.Vhost, "events")
		defer broker.Ctl(t, "set_policy", "-p", testrabbitmq.Vhost, "--apply-to", "exchanges", "events", `^[a-z]+\.events$`, `{"alternate-exchange":"unrouted"}`)
		ids := insert(t, pool, coreevents.Event{Type: "core.team.renamed", Time: at, Data: map[string]any{}})
		if _, err := relay.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		attempts, last, present := outboxRow(t, pool, ids[0])
		if !present || attempts != 1 || last != "returned" {
			t.Fatalf("row %v attempts %d last %q", present, attempts, last)
		}
		// Put off: the next pass does not take it.
		if n, err := relay.Pass(ctx); err != nil || n != 0 {
			t.Fatalf("taken again at once: %d %v", n, err)
		}
		if !strings.Contains(relay.Prometheus(), `skylab_core_events_publish_failures_total{reason="returned"} 1`) {
			t.Fatalf("metrics:\n%s", relay.Prometheus())
		}
		if _, err := pool.Exec(ctx, `DELETE FROM core_event_outbox`); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("core's user writes core.events only", func(t *testing.T) {
		// Another job's channel on the same connection.
		other := events.NewPublisher(publishing, "forms.events", events.PublisherOptions{MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond})
		otherCtx, otherCancel := context.WithCancel(ctx)
		otherStopped := other.Run(otherCtx)
		defer func() { otherCancel(); <-otherStopped }()
		waitConnected(t, other, true)
		// Two jobs, one publishing connection.
		if n := strings.Count(broker.Ctl(t, "list_connections", "-p", testrabbitmq.Vhost, "client_properties"), "core-backend-publisher"); n != 1 {
			t.Fatalf("%d publishing connections, want 1", n)
		}
		err := other.Publish(ctx, events.Publishing{ID: "x", RoutingKey: "forms.response.created", Type: "com.yildizskylab.forms.response.created", Body: []byte(`{}`), Time: at})
		if err == nil {
			t.Fatal("core's user published on forms.events")
		}
		// The refusal closed that job's channel only.
		if !publisher.Connected() {
			t.Fatal("a refused channel took the shared connection down")
		}
	})

	t.Run("reconnects", func(t *testing.T) {
		broker.Ctl(t, "close_all_connections", "-p", testrabbitmq.Vhost, "test")
		waitConnected(t, publisher, false)
		waitConnected(t, publisher, true)
		ids := insert(t, pool, coreevents.Event{Type: coreevents.TypeYKJoined, Time: at, Data: map[string]any{"sub": sub, "version": 4}})
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := relay.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if _, _, present := outboxRow(t, pool, ids[0]); !present {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("not published after the reconnection")
			}
			time.Sleep(100 * time.Millisecond)
		}
		// The administrator's connection was closed too.
		if d, ok := get(t, broker.Admin(t), "skymail.core"); !ok || d.MessageId != ids[0] {
			t.Fatalf("after the reconnection: %v %s", ok, d.MessageId)
		}
		pending, oldest, err := coreevents.Backlog(ctx, pool)
		if err != nil || pending != 0 || oldest != 0 {
			t.Fatalf("backlog %d %f %v", pending, oldest, err)
		}
	})
}
