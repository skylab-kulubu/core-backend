package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

func TestEventMessagesOn(t *testing.T) {
	for _, value := range []string{"", "off", "on", "typo"} {
		on, err := eventMessagesOn(func(name string) string {
			if name != "EVENT_MESSAGES" {
				t.Fatal(name)
			}
			return value
		})
		if (err != nil) != (value == "typo") || on != (value == "on") {
			t.Fatalf("%q: on %t, err %v", value, on, err)
		}
	}
}

type idleMessageStore struct {
	eventMessageStore
	expired, claimed chan struct{}
}

func (s *idleMessageStore) Expire(context.Context) (int64, error) {
	close(s.expired)
	return 0, nil
}
func (s *idleMessageStore) Claim(ctx context.Context, _ time.Duration) (eventmessage.Job, bool, error) {
	close(s.claimed)
	<-ctx.Done()
	return eventmessage.Job{}, false, errors.New("private delivery data")
}

type unusedMessageSource struct {
	eventmessage.DeliverySource
	eventmessage.Audience
}

// sourceWithoutAudience cannot tell the routes who a message reaches.
type sourceWithoutAudience struct{ eventmessage.DeliverySource }

// busyMessageStore has several messages due at once. Each fails at once
// because it is not in the sending state.
type busyMessageStore struct {
	eventMessageStore
	left   atomic.Int32
	claims chan struct{}
}

func (s *busyMessageStore) Expire(context.Context) (int64, error) { return 0, nil }
func (s *busyMessageStore) Claim(context.Context, time.Duration) (eventmessage.Job, bool, error) {
	if s.left.Add(-1) < 0 {
		return eventmessage.Job{}, false, nil
	}
	s.claims <- struct{}{}
	return eventmessage.Job{Message: eventmessage.Message{ID: uuid.New(), Schedule: eventmessage.Schedule{Status: eventmessage.Queued}}}, true, nil
}
func (s *busyMessageStore) Finish(context.Context, eventmessage.Job, eventmessage.Status) error {
	return nil
}

type unusedMessageAudit struct{ ticket.EventAuditor }
type unusedMessageTransport struct{}

func (unusedMessageTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("unexpected delivery")
}

func messagePrefs() *commpref.Service {
	return commpref.NewService(commpref.Config{Enabled: true}, commpref.NewMemoryStore(), nil, nil)
}

func messageClient() *mail.SkyNotify {
	return &mail.SkyNotify{BaseURL: "http://notify.test", Tokens: mail.StaticToken("unused"), HTTP: &http.Client{Transport: unusedMessageTransport{}}}
}

func TestEventMessageDeliveryConfiguration(t *testing.T) {
	page := ticket.PageConfig{URL: "https://example.test/t/{key}"}
	source := unusedMessageSource{}
	prefs := messagePrefs()
	for _, change := range []func(*mail.SkyNotify){
		func(s *mail.SkyNotify) { s.BaseURL = "" },
		func(s *mail.SkyNotify) { s.BaseURL = "https://user@example.test" },
		func(s *mail.SkyNotify) { s.BaseURL = "https://example.test/?secret=x" },
		func(s *mail.SkyNotify) { s.BaseURL = "file:///tmp" },
		func(s *mail.SkyNotify) { s.Tokens = nil },
		func(s *mail.SkyNotify) { s.URLMissing = true },
		func(s *mail.SkyNotify) { s.HTTP = nil },
		func(s *mail.SkyNotify) { s.HTTP.Transport = nil },
	} {
		client := messageClient()
		change(client)
		if _, err := eventMessageDelivery(source, prefs, page, client); err == nil {
			t.Fatal("accepted incomplete client")
		}
	}
	if _, err := eventMessageDelivery(source, prefs, page, nil); err == nil {
		t.Fatal("no client")
	}
	if _, err := eventMessageDelivery(source, nil, page, messageClient()); err == nil {
		t.Fatal("no preferences")
	}
	if _, err := eventMessageDelivery(nil, prefs, page, messageClient()); err == nil {
		t.Fatal("no source")
	}
}

func TestEventMessageWorkerStartAndShutdown(t *testing.T) {
	wait := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("worker did not reach expected step")
		}
	}
	for _, on := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		q := &idleMessageStore{expired: make(chan struct{}), claimed: make(chan struct{})}
		policy := authz.DefaultPolicy()
		policy.EventMessages = on
		az := authz.NewAuthorizer(policy)
		var logs strings.Builder
		api, done, err := startEventMessages(ctx, on, q, az, unusedMessageAudit{}, func() (eventmessage.Worker, error) {
			if !on {
				t.Fatal("off constructed the delivery source")
			}
			return eventMessageDelivery(unusedMessageSource{}, messagePrefs(), ticket.PageConfig{URL: "https://example.test/t/{key}"}, messageClient())
		}, func(format string, args ...any) { fmt.Fprintf(&logs, format, args...) })
		if err != nil || (api != nil) != on || done == nil {
			cancel()
			t.Fatal("unexpected startup", err)
		}
		wait(q.expired)
		if on {
			wait(q.claimed)
		}
		cancel()
		wait(done)
		if !on {
			select {
			case <-q.claimed:
				t.Fatal("off claimed a message")
			default:
			}
		}
		if logs.String() != "event messages: "+onWord(on)+" (EVENT_MESSAGES)" {
			t.Fatalf("unexpected log %q", logs.String())
		}
	}
}

func TestEventMessageWorkerFailsClosed(t *testing.T) {
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	for _, build := range []func() (eventmessage.Worker, error){
		nil,
		func() (eventmessage.Worker, error) { return eventmessage.Worker{}, eventmessage.ErrWorker },
		func() (eventmessage.Worker, error) { return eventmessage.Worker{}, nil },
	} {
		if api, done, err := startEventMessages(t.Context(), true, &idleMessageStore{}, az, unusedMessageAudit{}, build, t.Logf); api != nil || done != nil || err == nil {
			t.Fatal("missing worker exposed the API")
		}
	}
	if api, done, err := startEventMessages(t.Context(), true, &idleMessageStore{}, az, nil, nil, t.Logf); api != nil || done != nil || err == nil {
		t.Fatal("missing audit exposed the API")
	}
	partial := func() (eventmessage.Worker, error) {
		return eventMessageDelivery(sourceWithoutAudience{}, messagePrefs(), ticket.PageConfig{URL: "https://example.test/t/{key}"}, messageClient())
	}
	if api, done, err := startEventMessages(t.Context(), true, &idleMessageStore{}, az, unusedMessageAudit{}, partial, t.Logf); api != nil || done != nil || err == nil {
		t.Fatal("a source without the delivery rule exposed the API")
	}
}

// Messages due together do not each wait for another tick.
func TestEventMessageWorkerDrainsDueMessages(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := &busyMessageStore{claims: make(chan struct{}, 8)}
	q.left.Store(3)
	az := authz.NewAuthorizer(authz.DefaultPolicy())
	_, done, err := startEventMessages(ctx, true, q, az, unusedMessageAudit{}, func() (eventmessage.Worker, error) {
		return eventMessageDelivery(unusedMessageSource{}, messagePrefs(), ticket.PageConfig{URL: "https://example.test/t/{key}"}, messageClient())
	}, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case <-q.claims:
		case <-time.After(2 * time.Second):
			t.Fatal("a due message waited for the next tick")
		}
	}
	cancel()
	<-done
}

func TestEventMessageOutboxCounts(t *testing.T) {
	expired := outbox.GivenUp(outbox.EventMessages, outbox.Expired)
	refused := outbox.GivenUp(outbox.EventMessages, outbox.Refused)
	var line string
	recordEventMessages(eventmessage.Report{Expired: 2, Rejected: 3, Failed: true}, func(format string, args ...any) { line = fmt.Sprintf(format, args...) })
	if outbox.GivenUp(outbox.EventMessages, outbox.Expired) != expired+2 || outbox.GivenUp(outbox.EventMessages, outbox.Refused) != refused+3 {
		t.Fatal("gave up counts")
	}
	if line != "event messages: 2 expired, 0 accepted, 3 refused, 0 skipped, 0 retried, 1 failed" {
		t.Fatal(line)
	}
}
