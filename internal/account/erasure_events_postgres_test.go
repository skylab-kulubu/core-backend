package account_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/events"
)

// senderFunc is an HTTP command's answer.
type senderFunc func(erasure.Command) (erasure.Result, error)

func (f senderFunc) Erase(_ context.Context, command erasure.Command) (erasure.Result, error) {
	return f(command)
}

// eventSaga runs one person's deletion with the real store, outbox and reply
// reader; the test moves the clock and answers as the services.
type eventSaga struct {
	t        *testing.T
	pool     *pgxpool.Pool
	store    *user.PostgresStore
	request  user.DeletionRequest
	now      time.Time
	identity *countingIdentity
	config   account.WorkerConfig
	replies  *account.ErasureReplies
	records  *events.Postgres
	sent     map[user.DeletionStep]int
	answers  map[user.DeletionStep]senderFunc
}

func newEventSaga(t *testing.T) *eventSaga {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := user.NewPostgresStore(pool)
	subject := uuid.New()
	if _, _, err := user.NewService(store).Ensure(ctx, subject, user.Profile{Email: "erase-me@example.test", FirstName: "Erased"}); err != nil {
		t.Fatal(err)
	}
	request, err := store.RequestDeletion(ctx, subject, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &eventSaga{t: t, pool: pool, store: store, request: request, now: request.NextAttemptAt.Add(10 * time.Minute).UTC().Truncate(time.Microsecond),
		identity: &countingIdentity{}, records: events.NewPostgres(pool), sent: map[user.DeletionStep]int{}, answers: map[user.DeletionStep]senderFunc{}}
	confirmDeletionProjection(t, store, request, s.now.Add(-10*time.Minute))
	s.replies = account.NewErasureReplies(func() time.Time { return s.now })
	s.config = account.WorkerConfig{
		ContactConsents: consentsErased{}, SkyPassWallet: walletErased{},
		CommunicationPreferences: communicationPreferencesErased{}, AppPreferences: appPreferencesErased{},
		Now: func() time.Time { return s.now }, Lease: time.Minute, MaxAttempts: 3, RetryDelay: time.Second,
		AccessBlocker: &accountBlockWriter{},
	}
	return s
}

// transports sets the services' transports; the HTTP ones answer 200 with no
// counts unless answers says otherwise.
func (s *eventSaga) transports(raw string) {
	s.t.Helper()
	transports, err := erasure.TransportsFromEnv(func(string) string { return raw })
	if err != nil {
		s.t.Fatal(err)
	}
	services := account.ServiceErasure{Addresses: &fixedAddresses{emails: []string{"erase-me@example.test"}}, ReplyTimeout: 48 * time.Hour}
	for _, service := range erasure.Registry() {
		step := account.ServiceStep{Step: service.Step, Transport: transports.Of(service.Step)}
		if step.Transport.Commands() {
			step.Sender = senderFunc(func(command erasure.Command) (erasure.Result, error) {
				s.sent[service.Step]++
				if answer := s.answers[service.Step]; answer != nil {
					return answer(command)
				}
				return erasure.Result{Counts: map[string]int64{"rows": 1}}, nil
			})
		}
		services.Steps = append(services.Steps, step)
	}
	s.config.Services = services
}

// passAsShipped is pass with the worker production builds: the CMS waits out
// its six minutes.
func (s *eventSaga) passAsShipped() user.DeletionRequest {
	s.t.Helper()
	worked, err := account.NewWorker(s.store, s.identity, s.config, noAccountMedia{}).RunOnce(context.Background())
	if !worked {
		s.t.Fatalf("no request was due at %s (err=%v)", s.now, err)
	}
	return s.state()
}

// pass runs the worker once and returns the request after it. A new worker
// every time: nothing of a pass may live in the process.
func (s *eventSaga) pass() user.DeletionRequest {
	s.t.Helper()
	worked, err := account.NewWorkerWithConfiguredWaits(s.store, s.identity, s.config, noAccountMedia{}).RunOnce(context.Background())
	if !worked {
		s.t.Fatalf("no request was due at %s (err=%v)", s.now, err)
	}
	return s.state()
}

func (s *eventSaga) idle() {
	s.t.Helper()
	if worked, err := account.NewWorkerWithConfiguredWaits(s.store, s.identity, s.config, noAccountMedia{}).RunOnce(context.Background()); worked || err != nil {
		s.t.Fatalf("the request was worked on while nothing was due: err=%v", err)
	}
}

func (s *eventSaga) state() user.DeletionRequest {
	s.t.Helper()
	request, err := s.store.DeletionRequest(context.Background(), s.request.SubjectID)
	if err != nil {
		s.t.Fatal(err)
	}
	return request
}

func (s *eventSaga) expect(request user.DeletionRequest, status user.DeletionRequestStatus, code string) {
	s.t.Helper()
	if request.Status != status || request.LastErrorCode != code {
		s.t.Fatalf("request is %s under %q, want %s under %q", request.Status, request.LastErrorCode, status, code)
	}
	// Core's own data and the identity go only after every service: until
	// then nothing after the group has run.
	if status != user.DeletionRequestCompleted && s.identity.deleteCalls != 0 {
		s.t.Fatal("the identity was deleted before every service confirmed")
	}
}

// published returns the ids of the erasure events in the outbox, oldest
// first, and checks that each holds the request and the subject and nothing
// else.
func (s *eventSaga) published() []string {
	s.t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT id::text, body FROM core_event_outbox WHERE type = $1 ORDER BY created_at, id`, coreevents.TypeErasureRequested)
	if err != nil {
		s.t.Fatal(err)
	}
	var ids []string
	var id string
	var body []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &body}, func() error {
		var event struct {
			ID   string         `json:"id"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &event); err != nil {
			return err
		}
		if event.ID != id || len(event.Data) != 2 || event.Data["request_id"] != s.request.ID.String() || event.Data["sub"] != s.request.SubjectID.String() {
			s.t.Fatalf("event %s", body)
		}
		if strings.Contains(string(body), "example.test") {
			s.t.Fatal("the event carries an address")
		}
		ids = append(ids, id)
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	return ids
}

// message is the reply a service sends to the event.
func (s *eventSaga) message(service, eventID string, requestID uuid.UUID, counts string) events.Message {
	entry, ok := erasure.ServiceNamed(service)
	if !ok {
		s.t.Fatalf("no service %s", service)
	}
	key := entry.ReplyRoutingKey()
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(service+requestID.String()+"/"+eventID)).String()
	body, err := json.Marshal(map[string]any{
		"specversion": "1.0", "id": id, "source": entry.EventSource, "type": coreevents.CloudType(key),
		"time": s.now.Format(time.RFC3339Nano), "datacontenttype": "application/json", "dataschema": coreevents.DataSchema(key),
		"data": map[string]any{"request_id": requestID.String(), "completed_at": s.now.Format(time.RFC3339Nano), "counts": json.RawMessage(counts)},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return events.Message{Body: body, ContentType: events.CloudEventsContentType, RoutingKey: key}
}

// deliver hands a message to the reply reader as the consumer does: decoded,
// then in one transaction with its consumed_events row.
func (s *eventSaga) deliver(m events.Message) (duplicate bool, err error) {
	subscription := s.replies.Subscription()
	event, err := subscription.Decode(m)
	if err != nil {
		return false, err
	}
	ctx := context.Background()
	return s.records.Consume(ctx, subscription.Queue, event.Source, event.ID, func(tx pgx.Tx) error {
		return subscription.Handle(ctx, tx, event)
	})
}

func (s *eventSaga) reply(service, eventID, counts string) {
	s.t.Helper()
	if duplicate, err := s.deliver(s.message(service, eventID, s.request.ID, counts)); err != nil || duplicate {
		s.t.Fatalf("%s's reply: duplicate=%v err=%v", service, duplicate, err)
	}
}

type stepRow struct {
	transport string
	replied   bool
	counts    map[string]int64
}

func (s *eventSaga) step(step user.DeletionStep) (stepRow, bool) {
	s.t.Helper()
	var row stepRow
	var counts []byte
	err := s.pool.QueryRow(context.Background(), `SELECT transport, reply_received_at IS NOT NULL, COALESCE(counts, '{}')
		FROM account_deletion_steps WHERE request_id = $1 AND step = $2`, s.request.ID, string(step)).Scan(&row.transport, &row.replied, &counts)
	if errors.Is(err, pgx.ErrNoRows) {
		return stepRow{}, false
	}
	if err == nil {
		err = json.Unmarshal(counts, &row.counts)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return row, true
}

func (s *eventSaga) claim(service string) error {
	entry, _ := erasure.ServiceNamed(service)
	transports := erasure.Transports{}
	for _, step := range s.config.Services.Steps {
		transports[step.Step] = step.Transport
	}
	_, err := account.NewErasureClaims(s.store, &fixedAddresses{}, transports).Claim(context.Background(), s.request.ID, entry)
	return err
}

// The whole way: the request, the event, the operator's step, the replies in
// any order and repeated, and only then core's own data and the identity.
func TestErasureEventSagaCompletesOnlyOnceEveryServiceHasConfirmed(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=event,forms=http,cms=manual")
	if err := s.claim("skynotify"); !errors.Is(err, account.ErrErasureNotLive) {
		t.Fatalf("claim check before the event: %v", err)
	}

	s.expect(s.pass(), user.DeletionRequestManualIntervention, "erase_cms_manual")
	published := s.published()
	if len(published) != 1 || s.sent[user.DeletionStepEraseForms] != 1 || s.sent[user.DeletionStepEraseSkyNotify]+s.sent[user.DeletionStepEraseSkyMail] != 0 {
		t.Fatalf("events %v, commands %v", published, s.sent)
	}
	if err := s.claim("skynotify"); err != nil {
		t.Fatalf("claim check of a live request: %v", err)
	}
	if err := s.claim("forms"); !errors.Is(err, account.ErrErasureNotLive) {
		t.Fatalf("claim check of a service asked over HTTP: %v", err)
	}

	// A reply while an operator's step is open confirms its own step and
	// leaves the request with the operator.
	s.now = s.now.Add(time.Minute)
	s.reply("skymail", published[0], `{"addresses_released":2}`)
	s.expect(s.state(), user.DeletionRequestManualIntervention, "erase_cms_manual")
	if err := s.store.RecordOperatorErasureStep(context.Background(), s.request.ID, user.DeletionStepEraseCMS, s.now, map[string]int64{"actor_columns_replaced": 0}); err != nil {
		t.Fatal(err)
	}

	waiting := s.pass()
	s.expect(waiting, user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	if !waiting.NextAttemptAt.Equal(s.now.Add(time.Hour)) || waiting.AttemptCount != 0 || len(s.published()) != 1 {
		t.Fatalf("waits until %s with %d attempts and %d events", waiting.NextAttemptAt, waiting.AttemptCount, len(s.published()))
	}
	s.idle()

	// SkyMail's reply again: nothing changes, the request is not woken.
	if duplicate, err := s.deliver(s.message("skymail", published[0], s.request.ID, `{"addresses_released":2}`)); err != nil || !duplicate {
		t.Fatalf("a repeated reply: duplicate=%v err=%v", duplicate, err)
	}
	s.idle()

	s.now = s.now.Add(time.Minute)
	s.reply("skynotify", published[0], `{"recipients_deleted":3}`)
	if err := s.claim("skynotify"); !errors.Is(err, account.ErrErasureNotLive) {
		t.Fatalf("claim check after the reply: %v", err)
	}
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
	if s.identity.deleteCalls != 1 {
		t.Fatalf("identity deleted %d times", s.identity.deleteCalls)
	}
	for step, want := range map[user.DeletionStep]stepRow{
		user.DeletionStepEraseSkyNotify: {transport: "event", replied: true, counts: map[string]int64{"recipients_deleted": 3}},
		user.DeletionStepEraseSkyMail:   {transport: "event", replied: true, counts: map[string]int64{"addresses_released": 2}},
		user.DeletionStepEraseForms:     {transport: "http", counts: map[string]int64{"rows": 1}},
		user.DeletionStepEraseCMS:       {transport: "operator", counts: map[string]int64{"actor_columns_replaced": 0, "operator_recorded": 1}},
	} {
		got, ok := s.step(step)
		if !ok || got.transport != want.transport || got.replied != want.replied || len(got.counts) != len(want.counts) {
			t.Fatalf("%s = %+v (%v), want %+v", step, got, ok, want)
		}
	}
}

// A reply that commits while a pass is at work is never put off by the
// deferral the pass writes after it.
func TestAReplyDuringAPassBringsTheRequestBackAtOnce(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=event,forms=http,cms=http")
	late := s.now.Add(10 * time.Minute)
	down := func(erasure.Command) (erasure.Result, error) {
		return erasure.Result{}, &erasure.DeferredError{Step: user.DeletionStepEraseForms, Reason: "down", At: late, Status: 503}
	}
	s.answers[user.DeletionStepEraseForms] = down
	s.expect(s.pass(), user.DeletionRequestPending, "erase_forms_failed")
	event := s.published()[0]

	s.now = late
	late = s.now.Add(10 * time.Minute)
	s.answers[user.DeletionStepEraseForms] = func(command erasure.Command) (erasure.Result, error) {
		s.reply("skynotify", event, `{}`)
		return down(command)
	}
	after := s.pass()
	if after.Status != user.DeletionRequestPending || after.NextAttemptAt.After(s.now) || after.AttemptCount != 0 {
		t.Fatalf("the request comes back at %s (now %s), %s, %d attempts", after.NextAttemptAt, s.now, after.Status, after.AttemptCount)
	}
	s.answers[user.DeletionStepEraseForms] = nil
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skymail_awaiting_reply")
	s.reply("skymail", event, `{}`)
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
	if len(s.published()) != 1 {
		t.Fatalf("published %d events", len(s.published()))
	}
}

// No reply in time: an operator's, never completed. The late reply resumes
// the request by itself; erasure-redispatch publishes a new event.
func TestAMissingReplyGoesToAnOperatorAndComesBack(t *testing.T) {
	s := newEventSaga(t)
	ctx := context.Background()
	s.transports("skynotify=event,skymail=event,forms=http,cms=http")
	if err := s.store.RequestErasureRedispatch(ctx, s.request.ID, s.now); !errors.Is(err, user.ErrOperatorStepRefused) {
		t.Fatalf("redispatch of a request that waits for no reply: %v", err)
	}
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	// Past the deferral horizon and every attempt: the wait spends none.
	for range 47 {
		s.now = s.now.Add(time.Hour)
		if got := s.pass(); got.Status != user.DeletionRequestPending || got.AttemptCount != 0 {
			t.Fatalf("after %s: %+v", s.now, got)
		}
	}
	s.now = s.now.Add(time.Hour)
	s.expect(s.pass(), user.DeletionRequestManualIntervention, "erase_skynotify_reply_timeout")
	s.idle()

	// Another service's reply does not resume what waits on SkyNotify.
	first := s.published()[0]
	s.reply("skymail", first, `{}`)
	s.expect(s.state(), user.DeletionRequestManualIntervention, "erase_skynotify_reply_timeout")

	if err := s.store.RequestErasureRedispatch(ctx, s.request.ID, s.now); err != nil {
		t.Fatal(err)
	}
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	published := s.published()
	if len(published) != 2 || published[0] == published[1] {
		t.Fatalf("events %v", published)
	}
	s.now = s.now.Add(time.Hour)
	s.pass()
	if len(s.published()) != 2 {
		t.Fatal("the mark published more than once")
	}

	// The second wait runs out too; the DLQ's reply then resumes it.
	s.now = s.now.Add(48 * time.Hour)
	s.expect(s.pass(), user.DeletionRequestManualIntervention, "erase_skynotify_reply_timeout")
	s.reply("skynotify", first, `{}`)
	s.expect(s.state(), user.DeletionRequestPending, "")
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
}

// both: HTTP confirms, the reply is recorded and compared and changes nothing.
func TestBothTransportsConfirmOnceAndCompareTheReply(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=both,skymail=both,forms=http,cms=http")
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
	published := s.published()
	if len(published) != 1 {
		t.Fatalf("events %v", published)
	}
	s.reply("skynotify", published[0], `{"rows":1}`)
	s.reply("skymail", published[0], `{"rows":4}`)
	for _, step := range []user.DeletionStep{user.DeletionStepEraseSkyNotify, user.DeletionStepEraseSkyMail} {
		if got, _ := s.step(step); got.transport != "http" || !got.replied || got.counts["rows"] != 1 {
			t.Fatalf("%s = %+v", step, got)
		}
	}
	metrics := s.replies.Prometheus()
	for _, want := range []string{
		`skylab_account_erasure_reply_mismatch_total{service="skymail"} 1`,
		`skylab_account_erasure_reply_mismatch_total{service="skynotify"} 0`,
		`skylab_account_erasure_replies_total{service="skymail",result="repeated"} 1`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Fatalf("no %q in\n%s", want, metrics)
		}
	}
}

// A reply nobody asked for confirms nothing, whoever sends it.
func TestAReplyWithoutItsEventConfirmsNothing(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=http,skymail=event,forms=http,cms=http")
	s.answers[user.DeletionStepEraseSkyNotify] = func(erasure.Command) (erasure.Result, error) {
		return erasure.Result{}, &erasure.DeferredError{Step: user.DeletionStepEraseSkyNotify, Reason: "down", At: s.now.Add(time.Minute), Status: 503}
	}
	unasked := s.message("skymail", uuid.NewString(), s.request.ID, `{}`)
	if _, err := s.deliver(unasked); !errors.Is(err, user.ErrErasureReplyUnasked) {
		t.Fatalf("a reply before any event: %v", err)
	}
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_failed")
	event := s.published()[0]
	if _, err := s.deliver(s.message("skynotify", event, s.request.ID, `{}`)); !errors.Is(err, user.ErrErasureReplyUnasked) {
		t.Fatalf("a reply of a service that was not asked: %v", err)
	}
	if _, err := s.deliver(s.message("skymail", event, uuid.New(), `{}`)); err == nil {
		t.Fatal("a reply for a request core does not hold was taken")
	}
	// One service's event on another's key, a foreign source, another schema
	// and bad counts never get as far as the database.
	forged := s.message("skymail", event, s.request.ID, `{}`)
	forged.RoutingKey = "skynotify.account.erasure_completed"
	foreign := s.message("skymail", event, s.request.ID, `{}`)
	foreign.Body = []byte(strings.Replace(string(foreign.Body), "https://mail.", "https://notify.", 1))
	schema := s.message("skymail", event, s.request.ID, `{}`)
	schema.Body = []byte(strings.Replace(string(schema.Body), "erasure_completed:1", "erasure_completed:2", 1))
	// Moved back by hand from core.erasure.dlq it comes with the queue's name
	// for a key: refused, so the operator publishes the event again instead.
	movedBack := s.message("skymail", event, s.request.ID, `{}`)
	movedBack.RoutingKey = account.ErasureReplyQueue
	for name, m := range map[string]events.Message{
		"moved back by hand": movedBack, "another service's key": forged, "another source": foreign, "another schema": schema,
		"a negative count":        s.message("skymail", event, s.request.ID, `{"rows":-1}`),
		"counts that are no map":  s.message("skymail", event, s.request.ID, `[]`),
		"an address as a count":   s.message("skymail", event, s.request.ID, `{"erase-me@example.test":1}`),
		"not the reply's message": {Body: []byte(`{}`), ContentType: events.CloudEventsContentType, RoutingKey: "skymail.account.erasure_completed"},
	} {
		if _, err := s.deliver(m); !errors.Is(err, events.ErrInvalidEnvelope) || strings.Contains(err.Error(), "example.test") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, step := range []user.DeletionStep{user.DeletionStepEraseSkyNotify, user.DeletionStepEraseSkyMail} {
		if _, ok := s.step(step); ok {
			t.Fatalf("%s was confirmed", step)
		}
	}
}

// A service moved to events while a request is open is asked by a new event;
// one moved back to HTTP gets the command and the claim check closes.
func TestATransportChangeReachesAnOpenRequest(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=http,forms=http,cms=http")
	s.answers[user.DeletionStepEraseForms] = func(erasure.Command) (erasure.Result, error) {
		return erasure.Result{}, &erasure.DeferredError{Step: user.DeletionStepEraseForms, Reason: "down", At: s.now.Add(time.Minute), Status: 503}
	}
	s.pass()
	s.transports("skynotify=http,skymail=http,forms=event,cms=http")
	s.now = s.now.Add(time.Minute)
	s.expect(s.pass(), user.DeletionRequestPending, "erase_forms_awaiting_reply")
	published := s.published()
	if len(published) != 2 || s.sent[user.DeletionStepEraseSkyNotify] != 1 {
		t.Fatalf("events %v, commands %v", published, s.sent)
	}
	if err := s.claim("skynotify"); !errors.Is(err, account.ErrErasureNotLive) {
		t.Fatalf("claim check after the move to HTTP: %v", err)
	}
	if err := s.claim("forms"); err != nil {
		t.Fatalf("Forms' claim check: %v", err)
	}
	s.reply("forms", published[1], `{}`)
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
}

// The addresses that cannot be read hold the event back: a service would ask
// for them as soon as it had it. Core's own steps are done here, so it is the
// service group that reads them.
func TestNoEventGoesOutWhileTheAddressesCannotBeRead(t *testing.T) {
	for _, tc := range []struct {
		cms    string
		status user.DeletionRequestStatus
		code   string
	}{
		{"http", user.DeletionRequestPending, "erase_skynotify_awaiting_reply"},
		// No command needs the addresses here: the event alone does.
		{"manual", user.DeletionRequestManualIntervention, "erase_cms_manual"},
	} {
		t.Run("cms="+tc.cms, func(t *testing.T) {
			s := newEventSaga(t)
			s.transports("skynotify=event,skymail=event,forms=event,cms=" + tc.cms)
			for _, step := range []user.DeletionStep{
				user.DeletionStepDisableIdentity, user.DeletionStepLogoutSessions, user.DeletionStepEraseContactConsents,
				user.DeletionStepEraseSkyPassWallet, user.DeletionStepEraseCommunicationPreferences, user.DeletionStepEraseAppPreferences,
			} {
				if _, err := s.pool.Exec(context.Background(), `INSERT INTO account_deletion_steps (request_id, step, completed_at) VALUES ($1, $2, $3)`,
					s.request.ID, string(step), s.now); err != nil {
					t.Fatal(err)
				}
			}
			readable := s.config.Services.Addresses
			s.config.Services.Addresses = &fixedAddresses{err: errors.New("Keycloak down")}
			s.expect(s.pass(), user.DeletionRequestPending, "erasure_addresses_failed")
			if len(s.published()) != 0 || s.sent[user.DeletionStepEraseCMS] != 0 {
				t.Fatalf("events %v, commands %v", s.published(), s.sent)
			}
			s.config.Services.Addresses = readable
			s.now = s.now.Add(time.Minute)
			s.expect(s.pass(), tc.status, tc.code)
			if len(s.published()) != 1 {
				t.Fatalf("events %v once the addresses could be read", s.published())
			}
		})
	}
}

// An operator does not wait for the timeout: a reply lost on the way (core's
// dead-letter queue holds it, or no one does) is asked for again at once, and
// a reply to either event confirms.
func TestAnOperatorPublishesAgainWhileTheRequestWaits(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=event,forms=http,cms=http")
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	s.idle()
	if err := s.store.RequestErasureRedispatch(context.Background(), s.request.ID, s.now); err != nil {
		t.Fatal(err)
	}
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	published := s.published()
	if len(published) != 2 {
		t.Fatalf("events %v", published)
	}
	s.reply("skynotify", published[0], `{}`)
	s.reply("skymail", published[1], `{}`)
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
}

// both: an HTTP command that failed until its attempts ran out leaves the
// request with an operator; the service's reply is what it waited for.
func TestAReplyResumesARequestWhoseCommandKeptFailing(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=http,skymail=both,forms=http,cms=http")
	s.answers[user.DeletionStepEraseSkyMail] = func(erasure.Command) (erasure.Result, error) {
		return erasure.Result{}, &erasure.Error{Step: user.DeletionStepEraseSkyMail, Reason: "token rejected (401)"}
	}
	for s.state().Status != user.DeletionRequestManualIntervention {
		if s.sent[user.DeletionStepEraseSkyMail] > s.config.MaxAttempts {
			t.Fatalf("still %+v after %d commands", s.state(), s.sent[user.DeletionStepEraseSkyMail])
		}
		s.pass()
		s.now = s.now.Add(time.Minute)
	}
	s.expect(s.state(), user.DeletionRequestManualIntervention, "erase_skymail_failed")
	s.reply("skymail", s.published()[0], `{}`)
	s.expect(s.state(), user.DeletionRequestPending, "")
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
}

// The services hear the same event whatever their transport: one asked over
// HTTP replies too. Its step is confirmed already, so the reply is taken
// without an alarm and changes nothing.
func TestAServiceAskedOverHTTPMayReplyToo(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=http,skymail=event,forms=http,cms=http")
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skymail_awaiting_reply")
	s.reply("skynotify", s.published()[0], `{"rows":7}`)
	if got, _ := s.step(user.DeletionStepEraseSkyNotify); got.transport != "http" || got.replied || got.counts["rows"] != 1 {
		t.Fatalf("erase_skynotify = %+v", got)
	}
	metrics := s.replies.Prometheus()
	for _, want := range []string{
		`skylab_account_erasure_replies_total{service="skynotify",result="repeated"} 1`,
		`skylab_account_erasure_replies_total{service="skynotify",result="unasked"} 0`,
		`skylab_account_erasure_reply_mismatch_total{service="skynotify"} 0`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Fatalf("no %q in\n%s", want, metrics)
		}
	}
	s.idle()
}

// With the CMS left to an operator the request waits out the CMS's six
// minutes first: the services' replies come into it meanwhile, and the request
// goes to the operator with nothing else open.
func TestRepliesComeBeforeTheOperatorsStep(t *testing.T) {
	s := newEventSaga(t)
	s.transports("skynotify=event,skymail=event,forms=http,cms=manual")
	s.expect(s.passAsShipped(), user.DeletionRequestPending, "erase_cms_waiting")
	event := s.published()[0]
	s.now = s.now.Add(5 * time.Second)
	s.reply("skynotify", event, `{}`)
	s.reply("skymail", event, `{}`)
	s.expect(s.passAsShipped(), user.DeletionRequestPending, "erase_cms_waiting")
	s.now = s.now.Add(6 * time.Minute)
	s.expect(s.passAsShipped(), user.DeletionRequestManualIntervention, "erase_cms_manual")
	if len(s.published()) != 1 {
		t.Fatalf("published %d events", len(s.published()))
	}
}

// Without ACCOUNT_ERASURE_TRANSPORTS nothing of the event path is touched.
func TestHTTPAloneWritesNoEvent(t *testing.T) {
	s := newEventSaga(t)
	s.config.Services = erasedServices()
	s.expect(s.pass(), user.DeletionRequestCompleted, "")
	var dispatches int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM account_deletion_dispatches`).Scan(&dispatches); err != nil || dispatches != 0 || len(s.published()) != 0 {
		t.Fatalf("%d dispatches, %d events, %v", dispatches, len(s.published()), err)
	}
	if got, _ := s.step(user.DeletionStepEraseSkyMail); got.transport != "http" || got.replied {
		t.Fatalf("erase_skymail = %+v", got)
	}
}

// The person's own retry after a reply that never came asks for the event
// once more, or the same wait would end the same way.
func TestThePersonsRetryPublishesTheEventOnceMore(t *testing.T) {
	s := newEventSaga(t)
	ctx := context.Background()
	s.transports("skynotify=event,skymail=event,forms=http,cms=http")
	s.pass()
	s.now = s.now.Add(48 * time.Hour)
	s.expect(s.pass(), user.DeletionRequestManualIntervention, "erase_skynotify_reply_timeout")
	lookup := [32]byte{7}
	if _, err := s.pool.Exec(ctx, `INSERT INTO account_deletion_self_intakes
		(request_id, idempotency_key_hash, receipt_lookup_hash, receipt_hash, receipt_expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, s.request.ID, slices.Repeat([]byte{1}, 32), lookup[:], slices.Repeat([]byte{2}, 32), s.now.Add(time.Hour), s.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.RetrySelfDeletion(ctx, lookup, s.now); err != nil {
		t.Fatal(err)
	}
	s.expect(s.pass(), user.DeletionRequestPending, "erase_skynotify_awaiting_reply")
	if len(s.published()) != 2 {
		t.Fatalf("published %d events", len(s.published()))
	}
}
