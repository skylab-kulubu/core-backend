package coreevents_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/testkit/rabbitmq"
)

// core's user on the broker, with the 2026-12-04 addendum's permissions:
// no configure, write to core.events only with core.-prefixed routing keys,
// read of core's own queues.
const (
	coreUser     = "core_test"
	corePassword = "core-test-password"
)

// testBroker is core's RabbitMQ for its broker tests.
var testBroker = rabbitmq.Fixture{Name: "core", ImageEnv: "CORE_TEST_RABBITMQ_IMAGE"}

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

// publishingConnections counts core's publishing connections on the broker.
func publishingConnections(t *testing.T, broker *rabbitmq.Broker) int {
	t.Helper()
	return strings.Count(broker.Ctl(t, "list_connections", "-p", rabbitmq.Vhost, "client_properties"), "core-backend-publisher")
}

// waitAlarm waits until the node's memory alarm is on or off.
func waitAlarm(t *testing.T, broker *rabbitmq.Broker, on bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		alarms := broker.Ctl(t, "eval", "rabbit_alarm:get_alarms().")
		if strings.Contains(alarms, "memory") == on {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("memory alarm never %v: %s", on, alarms)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// passUntil makes passes until id is published, for at most d.
func passUntil(t *testing.T, ctx context.Context, relay *coreevents.Relay, pool *pgxpool.Pool, id string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		if _, _, present := outboxRow(t, pool, id); !present {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not published", id)
		}
		if _, err := pool.Exec(ctx, `UPDATE core_event_outbox SET next_attempt_at = clock_timestamp()`); err != nil {
			t.Fatal(err)
		}
		if _, err := relay.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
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
	broker := testBroker.Start(t)
	// Ops' users.json: core's permissions as they are on the broker.
	broker.AddUser(t, coreUser, corePassword, "^$", `^core\.(events|retry)$`, `^core\.(forms|keycloak)$`)
	broker.Ctl(t, "set_topic_permissions", "-p", rabbitmq.Vhost, coreUser, coreevents.Exchange, `^core\.`, "^$")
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
	broker.Ctl(t, "set_policy", "-p", rabbitmq.Vhost, "--apply-to", "exchanges", "events", `^[a-z]+\.events$`, `{"alternate-exchange":"unrouted"}`)

	pool := testpostgres.Start(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	config := events.Broker{Host: broker.Host, Port: broker.Port, Vhost: rabbitmq.Vhost,
		Username: coreUser, Password: corePassword, ConnectionName: "core-backend"}
	publishing := events.NewPublishConnection(config)
	defer publishing.Close()
	publisher := events.NewPublisher(publishing, coreevents.Exchange, "core")
	defer publisher.Close()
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
		broker.Ctl(t, "clear_policy", "-p", rabbitmq.Vhost, "events")
		defer broker.Ctl(t, "set_policy", "-p", rabbitmq.Vhost, "--apply-to", "exchanges", "events", `^[a-z]+\.events$`, `{"alternate-exchange":"unrouted"}`)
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
		// Another job's channel on the same connection: still one.
		other := events.NewPublisher(publishing, "forms.events", "core")
		defer other.Close()
		err := other.Publish(ctx, events.Publishing{ID: "x", RoutingKey: "forms.response.created", Type: "com.yildizskylab.forms.response.created", Body: []byte(`{}`), Time: at})
		if err == nil {
			t.Fatal("core's user published on forms.events")
		}
		if n := publishingConnections(t, broker); n != 1 {
			t.Fatalf("%d publishing connections, want 1", n)
		}
		// The refusal closed that job's channel only: core.events still
		// goes, on the same connection.
		ids := insert(t, pool, coreevents.Event{Type: coreevents.TypeYKLeft, Time: at, Data: map[string]any{"sub": sub, "version": 5}})
		passUntil(t, ctx, relay, pool, ids[0], 5*time.Second)
		if n := publishingConnections(t, broker); n != 1 {
			t.Fatalf("%d publishing connections after the refusal, want 1", n)
		}
		if d, ok := get(t, admin, "skymail.core"); !ok || d.MessageId != ids[0] {
			t.Fatalf("after the refusal: %v %s", ok, d.MessageId)
		}
	})

	t.Run("reconnects", func(t *testing.T) {
		broker.Ctl(t, "close_all_connections", "-p", rabbitmq.Vhost, "test")
		ids := insert(t, pool, coreevents.Event{Type: coreevents.TypeYKJoined, Time: at, Data: map[string]any{"sub": sub, "version": 4}})
		passUntil(t, ctx, relay, pool, ids[0], 15*time.Second)
		// The administrator's connection was closed too.
		if d, ok := get(t, broker.Admin(t), "skymail.core"); !ok || d.MessageId != ids[0] {
			t.Fatalf("after the reconnection: %v %s", ok, d.MessageId)
		}
		var pending int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM core_event_outbox`).Scan(&pending); err != nil || pending != 0 {
			t.Fatalf("backlog %d %v", pending, err)
		}
	})

	// A memory alarm blocks the publishing connection: the first event
	// gives up within the publish's bound, the next fails at once, both rows
	// stay (put off, never given up), the relay stops at once on shutdown,
	// and once the alarm is over both go. Run last: the alarm is the whole
	// node's.
	t.Run("a resource alarm holds nothing up and loses nothing", func(t *testing.T) {
		broker.Ctl(t, "set_vm_memory_high_watermark", "0.0000001")
		t.Cleanup(func() {
			broker.Ctl(t, "set_vm_memory_high_watermark", "0.6")
			waitAlarm(t, broker, false)
		})
		waitAlarm(t, broker, true)
		first := insert(t, pool, coreevents.Event{Type: coreevents.TypeMemberJoined, Time: at, Data: map[string]any{"sub": sub, "version": 6}})
		started := time.Now()
		if _, err := relay.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(started); took > events.ConfirmTimeout+5*time.Second {
			t.Fatalf("the first publish took %s to give up", took)
		}
		second := insert(t, pool, coreevents.Event{Type: coreevents.TypeMemberJoined, Time: at, Data: map[string]any{"sub": sub, "version": 7}})
		if _, err := pool.Exec(ctx, `UPDATE core_event_outbox SET next_attempt_at = clock_timestamp()`); err != nil {
			t.Fatal(err)
		}
		started = time.Now()
		if _, err := relay.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Fatalf("a publish on the blocked connection took %s", took)
		}
		// The first row was tried twice, the second time refused at once
		// (blocked), and the pass left the second row for later.
		if attempts, last, present := outboxRow(t, pool, first[0]); !present || attempts != 2 || last != "blocked" {
			t.Fatalf("first row: present %v attempts %d last %q", present, attempts, last)
		}
		if _, _, present := outboxRow(t, pool, second[0]); !present {
			t.Fatal("the second row is gone")
		}
		if !strings.Contains(publishing.Prometheus(), "skylab_events_publishing_blocked 1") {
			t.Fatalf("not shown blocked:\n%s", publishing.Prometheus())
		}
		// A relay running during the alarm stops at once.
		runCtx, stop := context.WithCancel(ctx)
		done := relay.Run(runCtx)
		time.Sleep(500 * time.Millisecond)
		stop()
		select {
		case <-done:
		case <-time.After(events.ConfirmTimeout + 5*time.Second):
			t.Fatal("the relay did not stop during the alarm")
		}
		broker.Ctl(t, "set_vm_memory_high_watermark", "0.6")
		waitAlarm(t, broker, false)
		passUntil(t, ctx, relay, pool, first[0], 20*time.Second)
		passUntil(t, ctx, relay, pool, second[0], 20*time.Second)
	})
}
