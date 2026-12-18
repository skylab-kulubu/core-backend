package account_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/events"
	"github.com/skylab-kulubu/skykit-go/testkit/rabbitmq"
)

var erasureBroker = rabbitmq.Fixture{Name: "core-erasure", ImageEnv: "CORE_TEST_RABBITMQ_IMAGE"}

// fakeEraser stands for SkyNotify or SkyMail on the broker: it reads
// core.account.* from its own queue, erases once per request and replies on
// its own exchange with its own user. failFirst makes its first delivery fail
// after the work began, so the broker's redelivery is part of the way.
type fakeEraser struct {
	name      string
	claims    *account.ErasureClaims
	failFirst bool

	mu       sync.Mutex
	attempts int
	erased   map[uuid.UUID]int
	bodies   []string
}

func (f *fakeEraser) handle(publisher *events.Publisher) events.Handler {
	service, _ := erasure.ServiceNamed(f.name)
	return func(ctx context.Context, _ pgx.Tx, e events.Event) error {
		if e.Type != coreevents.CloudType(coreevents.TypeErasureRequested) {
			return events.ErrUnrelated
		}
		f.mu.Lock()
		f.attempts++
		first := f.attempts == 1
		f.bodies = append(f.bodies, string(e.Data))
		f.mu.Unlock()
		if f.failFirst && first {
			return errors.New("the mailbox is down")
		}
		var asked coreevents.ErasureRequested
		if err := json.Unmarshal(e.Data, &asked); err != nil {
			return events.Permanent(err)
		}
		if f.claims != nil {
			claim, err := f.claims.Claim(ctx, asked.RequestID, service)
			if errors.Is(err, account.ErrErasureNotLive) {
				return nil
			}
			if err != nil || claim.SubjectID != asked.Sub || len(claim.Emails) != 1 {
				return errors.New("claim check failed")
			}
		}
		f.mu.Lock()
		f.erased[asked.RequestID]++
		f.mu.Unlock()
		key := service.ReplyRoutingKey()
		id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(f.name+asked.RequestID.String()+"/"+e.ID)).String()
		body, err := json.Marshal(map[string]any{
			"specversion": "1.0", "id": id, "source": service.EventSource, "type": coreevents.CloudType(key),
			"time": time.Now().UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json", "dataschema": coreevents.DataSchema(key),
			"data": map[string]any{"request_id": asked.RequestID, "completed_at": time.Now().UTC(), "counts": map[string]int{"rows": 2}},
		})
		if err != nil {
			return err
		}
		return publisher.Publish(ctx, events.Publishing{ID: id, RoutingKey: key, Type: coreevents.CloudType(key), Body: body, Time: time.Now()})
	}
}

// The deletion over a real RabbitMQ with the users and bindings ops sets up:
// core publishes the event from its outbox, both services read it from their
// own queues, one of them after a failed delivery, and reply on their own
// exchanges; core confirms each step once and finishes. A reply nobody asked
// for ends in the DLQ and confirms nothing.
func TestErasureEventsThroughTheBroker(t *testing.T) {
	broker := erasureBroker.Start(t)
	const password = "erasure-test-password"
	broker.AddUser(t, "core_test", password, "^$", `^core\.(events|retry)$`, `^core\.(forms|keycloak|erasure)$`)
	broker.Ctl(t, "set_topic_permissions", "-p", rabbitmq.Vhost, "core_test", coreevents.Exchange, `^core\.`, "^$")
	for _, service := range []string{"skynotify", "skymail"} {
		broker.AddUser(t, service+"_test", password, "^$", `^`+service+`\.(retry|events)$`, `^`+service+`\.core$`)
		broker.Ctl(t, "set_topic_permissions", "-p", rabbitmq.Vhost, service+"_test", service+".events", `^`+service+`\.account\.erasure_completed$`, "^$")
	}
	admin := broker.Admin(t)
	for _, x := range []struct{ name, kind string }{{coreevents.Exchange, "topic"}, {"skynotify.events", "topic"}, {"skymail.events", "topic"}, {"dlx", "direct"}} {
		if err := admin.ExchangeDeclare(x.name, x.kind, true, false, false, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, queue := range []string{account.ErasureReplyQueue, "skynotify.core", "skymail.core"} {
		if _, err := admin.QueueDeclare(queue+".dlq", true, false, false, false, amqp.Table{"x-queue-type": "quorum"}); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueueBind(queue+".dlq", queue, "dlx", false, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.QueueDeclare(queue, true, false, false, false, amqp.Table{
			"x-queue-type": "quorum", "x-delivery-limit": 5, "x-dead-letter-exchange": "dlx", "x-dead-letter-routing-key": queue,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []struct{ queue, key, exchange string }{
		{"skynotify.core", "core.account.*", coreevents.Exchange},
		{"skymail.core", "core.account.*", coreevents.Exchange},
		{account.ErasureReplyQueue, "skynotify.account.erasure_completed", "skynotify.events"},
		{account.ErasureReplyQueue, "skymail.account.erasure_completed", "skymail.events"},
	} {
		if err := admin.QueueBind(b.queue, b.key, b.exchange, false, nil); err != nil {
			t.Fatal(err)
		}
	}

	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=event,forms=http,cms=http")
	s.config.Now = func() time.Time { return time.Now().UTC() }
	s.replies = account.NewErasureReplies(nil)
	ctx, cancel := context.WithCancel(context.Background())
	connect := func(username string) events.Broker {
		return events.Broker{Host: broker.Host, Port: broker.Port, Vhost: rabbitmq.Vhost, Username: username, Password: password, ConnectionName: username}
	}
	options := func(retryExchange string) events.Options {
		return events.Options{RetryExchange: retryExchange, RetryDelays: []time.Duration{50 * time.Millisecond, 50 * time.Millisecond},
			RetryWaits: []time.Duration{}, Logf: t.Logf, MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond}
	}
	var stopped []<-chan struct{}
	consume := func(username, retryExchange string, subscription events.Subscription) {
		t.Helper()
		consumer, err := events.NewConsumer(connect(username), events.NewPostgres(s.pool), options(retryExchange))
		if err != nil {
			t.Fatal(err)
		}
		if err := consumer.Subscribe(subscription); err != nil {
			t.Fatal(err)
		}
		stopped = append(stopped, consumer.Run(ctx))
	}
	publisherFor := func(username, exchange, app string) *events.Publisher {
		connection := events.NewPublishConnection(connect(username))
		t.Cleanup(connection.Close)
		publisher := events.NewPublisher(connection, exchange, app)
		t.Cleanup(publisher.Close)
		return publisher
	}
	defer func() {
		cancel()
		for _, done := range stopped {
			<-done
		}
	}()

	claims := account.NewErasureClaims(s.store, &fixedAddresses{emails: []string{"erase-me@example.test"}},
		erasure.Transports{user.DeletionStepEraseSkyNotify: erasure.TransportEvent})
	skynotify := &fakeEraser{name: "skynotify", claims: claims, erased: map[uuid.UUID]int{}}
	skymail := &fakeEraser{name: "skymail", failFirst: true, erased: map[uuid.UUID]int{}}
	skymailPublisher := publisherFor("skymail_test", "skymail.events", "skymail-backend")
	consume("skynotify_test", "skynotify.retry", events.Subscription{Queue: "skynotify.core", Handle: skynotify.handle(publisherFor("skynotify_test", "skynotify.events", "skynotify-backend"))})
	consume("skymail_test", "skymail.retry", events.Subscription{Queue: "skymail.core", Handle: skymail.handle(skymailPublisher)})
	consume("core_test", "core.retry", s.replies.Subscription())

	// A reply nobody asked for, before core published anything.
	unasked := s.message("skymail", uuid.NewString(), s.request.ID, `{"rows":9}`)
	if err := skymailPublisher.Publish(ctx, events.Publishing{ID: uuid.NewString(), RoutingKey: unasked.RoutingKey,
		Type: coreevents.CloudType(unasked.RoutingKey), Body: unasked.Body, Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	dead := waitDelivery(t, admin, account.ErasureReplyQueue+".dlq")
	if strings.Contains(string(dead.Body), "example.test") || strings.Contains(string(dead.Body), s.request.SubjectID.String()) {
		t.Fatal("the dead letter names the person")
	}
	if _, confirmed := s.step(user.DeletionStepEraseSkyMail); confirmed {
		t.Fatal("a reply without its event confirmed the step")
	}

	stopped = append(stopped, coreevents.NewRelay(s.pool, publisherFor("core_test", coreevents.Exchange, "core"), coreevents.RelayOptions{Poll: 50 * time.Millisecond, Logf: t.Logf}).Run(ctx))
	deadline := time.Now().Add(60 * time.Second)
	for s.state().Status != user.DeletionRequestCompleted {
		if time.Now().After(deadline) {
			t.Fatalf("the request did not complete: %+v", s.state())
		}
		if _, err := account.NewWorkerWithConfiguredWaits(s.store, s.identity, s.config, noAccountMedia{}).RunOnce(ctx); err != nil {
			t.Log(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, f := range []*fakeEraser{skynotify, skymail} {
		f.mu.Lock()
		if f.erased[s.request.ID] != 1 || len(f.erased) != 1 {
			t.Errorf("%s erased %v", f.name, f.erased)
		}
		for _, body := range f.bodies {
			if strings.Contains(body, "example.test") {
				t.Errorf("%s's event carries an address", f.name)
			}
		}
		f.mu.Unlock()
	}
	if skymail.attempts != 2 || skynotify.attempts != 1 {
		t.Errorf("deliveries: skynotify %d, skymail %d", skynotify.attempts, skymail.attempts)
	}
	for _, step := range []user.DeletionStep{user.DeletionStepEraseSkyNotify, user.DeletionStepEraseSkyMail} {
		if got, ok := s.step(step); !ok || got.transport != "event" || !got.replied || got.counts["rows"] != 2 {
			t.Errorf("%s = %+v", step, got)
		}
	}
	if s.identity.deleteCalls != 1 {
		t.Errorf("identity deleted %d times", s.identity.deleteCalls)
	}
}

func waitDelivery(t *testing.T, ch *amqp.Channel, queue string) amqp.Delivery {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		d, ok, err := ch.Get(queue, true)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return d
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("nothing reached %s", queue)
	return amqp.Delivery{}
}
