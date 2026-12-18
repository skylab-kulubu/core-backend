package account

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// ErasureSender sends one service its Erasure command.
type ErasureSender interface {
	Erase(context.Context, erasure.Command) (erasure.Result, error)
}

// ErasureAddressSource reads the person's addresses fresh for one pass. They
// are held in memory for that pass only. An error it returns must not carry an
// address.
type ErasureAddressSource interface {
	ErasureAddresses(context.Context, uuid.UUID) ([]string, error)
}

// ServiceStep is one service erasure saga step.
type ServiceStep struct {
	Step   user.DeletionStep
	Sender ErasureSender
	// WaitAfterIdentityClosed holds the command back until this long after
	// the identity was closed (erasure.Service). NewServiceErasure takes it
	// from the registry.
	WaitAfterIdentityClosed time.Duration
	// Transport is how the service is asked; empty is erasure.TransportHTTP.
	// A step whose transport sends no command needs no Sender.
	Transport erasure.Transport
}

func (s ServiceStep) transport() erasure.Transport {
	if s.Transport == "" {
		return erasure.TransportHTTP
	}
	return s.Transport
}

// ServiceErasure is the service erasure step group. Every pass attempts each
// step that is not checkpointed yet, even when another fails; the request
// advances only when all of them are checkpointed.
type ServiceErasure struct {
	Steps     []ServiceStep
	Addresses ErasureAddressSource
	// ReplyTimeout is how long after the erasure event's publishing a missing
	// reply sends the request to manual intervention
	// (erasure.DefaultReplyTimeout when zero).
	ReplyTimeout time.Duration
}

// publishes reports whether a step is asked with the erasure event.
func (s ServiceErasure) publishes() bool {
	return slices.ContainsFunc(s.Steps, func(step ServiceStep) bool { return step.transport().Publishes() })
}

// NewServiceErasure builds the group from the registry configuration: one
// client per service, each with its own token cache for its own erase scope.
func NewServiceErasure(config erasure.Config, tokenURL string, addresses ErasureAddressSource) ServiceErasure {
	services := ServiceErasure{Addresses: addresses, ReplyTimeout: config.ReplyTimeout}
	for _, endpoint := range config.Endpoints {
		services.Steps = append(services.Steps, ServiceStep{
			Step:                    endpoint.Service.Step,
			Sender:                  erasure.NewClient(endpoint, tokenURL, config.ClientID, config.ClientSecret),
			WaitAfterIdentityClosed: endpoint.Service.WaitAfterIdentityClosed,
			Transport:               config.Transports.Of(endpoint.Service.Step),
		})
	}
	for _, service := range erasure.Registry() {
		if transport := config.Transports.Of(service.Step); !transport.Commands() {
			services.Steps = append(services.Steps, ServiceStep{
				Step: service.Step, WaitAfterIdentityClosed: service.WaitAfterIdentityClosed, Transport: transport,
			})
		}
	}
	return services
}

// permanentFailure is a rejection no retry fixes; the request goes to manual
// intervention under its code at once.
type permanentFailure interface {
	PermanentCode() string
}

type deferredFailure interface {
	RetryAt() time.Time
}

type serviceFailure struct {
	step user.DeletionStep
	err  error
}

// registryServices puts the configured steps in registry order and gives an
// entry nobody configured a sender that refuses. Startup already refuses a
// worker without every service URL (erasure.ConfigFromEnv); this keeps a
// worker built any other way from treating a service as erased.
func registryServices(configured ServiceErasure) ServiceErasure {
	return registryServicesWith(configured, true)
}

// registryServicesWith is registryServices; with registryWaits each step
// waits at least its registry entry's WaitAfterIdentityClosed, so a worker
// built without NewServiceErasure cannot call the CMS inside the token window.
func registryServicesWith(configured ServiceErasure, registryWaits bool) ServiceErasure {
	services := ServiceErasure{Addresses: configured.Addresses, ReplyTimeout: configured.ReplyTimeout}
	if services.ReplyTimeout <= 0 {
		services.ReplyTimeout = erasure.DefaultReplyTimeout
	}
	for _, entry := range erasure.Registry() {
		step := ServiceStep{Step: entry.Step, Sender: unconfiguredService{step: entry.Step}}
		for _, candidate := range configured.Steps {
			if candidate.Step == entry.Step && (candidate.Sender != nil || !candidate.transport().Commands()) {
				step.Transport = candidate.Transport
				step.WaitAfterIdentityClosed = candidate.WaitAfterIdentityClosed
				if candidate.Sender != nil {
					step.Sender = candidate.Sender
				}
			}
		}
		if registryWaits {
			step.WaitAfterIdentityClosed = max(step.WaitAfterIdentityClosed, entry.WaitAfterIdentityClosed)
		}
		services.Steps = append(services.Steps, step)
	}
	return services
}

// takesAddresses reports whether the registry entry of the step keeps data
// under the person's addresses. The registry decides, however the step was
// built; a step outside the registry gets them, as every service did before.
func takesAddresses(step user.DeletionStep) bool {
	for _, entry := range erasure.Registry() {
		if entry.Step == step {
			return !entry.NoAddresses
		}
	}
	return true
}

// unconfiguredService stands for a registry entry the worker has no sender
// for. It never calls anything.
type unconfiguredService struct {
	step user.DeletionStep
}

func (s unconfiguredService) Erase(context.Context, erasure.Command) (erasure.Result, error) {
	return erasure.Result{}, notConfiguredError(s)
}

// notConfiguredError sends the request to manual intervention under
// `erase_<service>_not_configured`.
type notConfiguredError struct {
	step user.DeletionStep
}

func (e notConfiguredError) Error() string         { return string(e.step) + ": service not configured" }
func (e notConfiguredError) PermanentCode() string { return string(e.step) + "_not_configured" }

// notYetDue holds back the command to a service without the access gate
// until a token issued before the identity was closed has expired there. It
// is deferred: the attempt is refunded and the request comes back at At.
type notYetDue struct {
	step user.DeletionStep
	at   time.Time
}

func (e notYetDue) Error() string {
	return string(e.step) + ": waits for access tokens issued before the identity was closed to expire"
}
func (e notYetDue) RetryAt() time.Time { return e.at }

// awaitingReply says the service was asked with the erasure event and its
// reply has not come. The wait has its own limit (ServiceErasure.ReplyTimeout),
// so it never spends an attempt.
type awaitingReply struct {
	step user.DeletionStep
	at   time.Time
}

func (e awaitingReply) Error() string {
	return string(e.step) + ": waits for the service's reply event"
}
func (e awaitingReply) RetryAt() time.Time { return e.at }

// replyTimedOut sends the request to manual intervention under
// `erase_<service>_reply_timeout`.
type replyTimedOut struct {
	step user.DeletionStep
}

func (e replyTimedOut) Error() string         { return string(e.step) + ": no reply event in time" }
func (e replyTimedOut) PermanentCode() string { return user.ReplyTimeoutErrorCode(e.step) }

// manualStep sends the request to manual intervention under
// `erase_<service>_manual`: the service's transport is manual and an operator
// records the step (erasure-manual-step).
type manualStep struct {
	step user.DeletionStep
}

func (e manualStep) Error() string         { return string(e.step) + ": waits for an operator" }
func (e manualStep) PermanentCode() string { return user.ManualErrorCode(e.step) }

// replyPollInterval is how often a request that only waits for replies is
// looked at again; a reply brings it back at once.
const replyPollInterval = time.Hour

// erasureEventStore is the store side of the erasure event
// (user.PostgresStore). A store without it cannot ask a service with an event.
type erasureEventStore interface {
	ErasureDispatch(context.Context, uuid.UUID) (user.ErasureDispatch, bool, error)
	DispatchErasure(ctx context.Context, requestID, leaseToken uuid.UUID, at time.Time, steps []user.DeletionStep) error
	DeferServiceErasure(ctx context.Context, requestID, leaseToken uuid.UUID, deferral user.ServiceErasureDeferral) error
}

// eventPass is the erasure event's part of one pass.
type eventPass struct {
	store     erasureEventStore
	dispatch  user.ErasureDispatch
	published bool
	// publish are the steps this pass publishes the event for, in its last
	// transaction; none once it is published or not needed.
	publish []user.DeletionStep
}

// newEventPass reads the request's erasure event and decides whether this
// pass publishes one. The first goes out for every service asked with events,
// the ones HTTP confirmed already included (TransportBoth proves the reply
// line that way). Another goes out only when it was asked for (the request's
// redispatch mark) or for an unconfirmed service no event was meant for yet:
// its transport changed while the request was open.
func (w *Worker) newEventPass(ctx context.Context, request user.DeletionRequest, completed map[user.DeletionStep]bool, steps []ServiceStep) (*eventPass, error) {
	store, ok := w.store.(erasureEventStore)
	if !ok {
		return nil, errors.New("the store keeps no erasure events")
	}
	dispatch, published, err := store.ErasureDispatch(ctx, request.ID)
	if err != nil {
		return nil, errors.New("the request's erasure event could not be read")
	}
	pass := &eventPass{store: store, dispatch: dispatch, published: published}
	var targets []user.DeletionStep
	uncovered := false
	for _, step := range steps {
		if !step.transport().Publishes() {
			continue
		}
		targets = append(targets, step.Step)
		uncovered = uncovered || (!completed[step.Step] && !dispatch.Covers(step.Step))
	}
	if !published || dispatch.RedispatchRequested || uncovered {
		pass.publish = targets
	}
	return pass, nil
}

// awaits is the failure of a step that only an event asks and no reply has
// confirmed: it waits until the reply timeout, counted from the latest
// publishing.
func (e *eventPass) awaits(step user.DeletionStep, now time.Time, timeout time.Duration) error {
	asked := e.dispatch.DispatchedAt
	if len(e.publish) > 0 || !e.dispatch.Covers(step) {
		// Asked by this pass, or by a later one once the event may go out.
		asked = now
	}
	deadline := asked.Add(timeout)
	if !now.Before(deadline) {
		return replyTimedOut{step: step}
	}
	at := now.Add(replyPollInterval)
	if deadline.Before(at) {
		at = deadline
	}
	return awaitingReply{step: step, at: at}
}

// closedAtTolerance bounds how far in the future a stored close time may lie
// (clock skew between the database and this worker) before it is capped: a
// time far ahead would otherwise hold the step back, refund after refund.
const closedAtTolerance = time.Minute

// futureCloseLogged keeps the capped-close log line to one per request.
var futureCloseLogged sync.Map

// identityClosedAt is when the person's last token could have been issued:
// the latest of the platform block and the disable_identity and
// logout_sessions checkpoints. Keycloak does not read the account access
// marker, so a session could still mint an access token between the block
// and the disable. With none of them known it is now; a time beyond
// now+closedAtTolerance is capped there.
func identityClosedAt(request user.DeletionRequest, checkpoints map[user.DeletionStep]time.Time, now time.Time) time.Time {
	var closed time.Time
	if request.PlatformBlockedAt != nil {
		closed = *request.PlatformBlockedAt
	}
	for _, step := range []user.DeletionStep{user.DeletionStepDisableIdentity, user.DeletionStepLogoutSessions} {
		if at := checkpoints[step]; at.After(closed) {
			closed = at
		}
	}
	if closed.IsZero() {
		return now
	}
	if limit := now.Add(closedAtTolerance); closed.After(limit) {
		if _, seen := futureCloseLogged.LoadOrStore(request.ID, true); !seen {
			log.Printf("account erasure request_id=%s: identity close time is %s ahead of this worker's clock; capped at %s",
				request.ID, closed.Sub(now).Round(time.Second), closedAtTolerance)
		}
		return limit
	}
	return closed
}

// runServiceErasure runs one pass of the group. It returns nil when every
// service step is checkpointed; otherwise it has already scheduled the retry
// and returns that error.
func (w *Worker) runServiceErasure(ctx context.Context, request user.DeletionRequest, leaseToken uuid.UUID, completed map[user.DeletionStep]bool, now time.Time, services *ServiceErasure, pass *erasurePass) error {
	// SkyNotify erased the person in an earlier pass: the received notice
	// may go now (deletion_notices.go).
	w.noticeReceived(ctx, request, leaseToken, completed, services, pass)
	pending := make([]ServiceStep, 0, len(services.Steps))
	for _, step := range services.Steps {
		if !completed[step.Step] {
			pending = append(pending, step)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	// A service without a sender is refused before the addresses are read or
	// any other service is called.
	for _, step := range pending {
		if unconfigured, ok := step.Sender.(unconfiguredService); ok && step.transport().Commands() {
			err := notConfiguredError(unconfigured)
			return w.retry(ctx, request, now, err.PermanentCode(), err, true)
		}
	}
	var asked *eventPass
	if services.publishes() {
		read, err := w.newEventPass(ctx, request, completed, services.Steps)
		if err != nil {
			return w.retry(ctx, request, now, "erasure_event_failed", err, false)
		}
		asked = read
	}
	// release ends a pass that is not done, with its erasure event.
	release := func(code string, cause error, permanent bool) error {
		if asked == nil {
			return w.retry(ctx, request, now, code, cause, permanent)
		}
		known := make([]user.DeletionStep, 0, len(completed)+len(pass.checkpoints))
		for step, done := range completed {
			if done {
				known = append(known, step)
			}
		}
		for step := range pass.checkpoints {
			known = append(known, step)
		}
		return w.retryWith(ctx, request, now, code, cause, permanent, func(next time.Time, manual, refund bool) error {
			return asked.store.DeferServiceErasure(ctx, request.ID, leaseToken, user.ServiceErasureDeferral{
				At: w.config.Now(), Next: next, Code: code, Manual: manual, RefundAttempt: refund,
				Dispatch: asked.publish, Completed: known,
			})
		})
	}
	// A service without the access gate is called only once a token issued
	// before the identity was closed has expired, or an edit made with it
	// would bring the person's sub back after the erasure (spec §3.2).
	due := make([]ServiceStep, 0, len(pending))
	var waiting []serviceFailure
	for _, step := range services.Steps {
		if step.WaitAfterIdentityClosed <= 0 {
			if !completed[step.Step] {
				due = append(due, step)
			}
			continue
		}
		at := identityClosedAt(request, pass.checkpoints, now).Add(step.WaitAfterIdentityClosed)
		if !now.Before(at) {
			if !completed[step.Step] {
				due = append(due, step)
			}
			continue
		}
		if !completed[step.Step] {
			waiting = append(waiting, serviceFailure{step: step.Step, err: notYetDue{step: step.Step, at: at}})
		}
		// One event asks every service at once, so it goes out only after
		// the longest wait among the services it is meant for.
		if asked != nil && step.transport().Publishes() {
			asked.publish = nil
		}
	}
	if len(due) == 0 {
		code, permanent, cause := classifyServiceFailures(waiting)
		return release(code, cause, permanent)
	}
	// The addresses are read only when a service due now keeps data under
	// them; a service that keeps none (erasure.Service.NoAddresses) gets an
	// empty list. An event carries none, but it goes out only while they can
	// be read: the service asks for them as soon as it has it.
	publishing := func(step ServiceStep) bool { return asked != nil && slices.Contains(asked.publish, step.Step) }
	var emails []string
	if slices.ContainsFunc(services.Steps, func(step ServiceStep) bool {
		return takesAddresses(step.Step) &&
			(publishing(step) || (step.transport().Commands() && slices.ContainsFunc(due, func(d ServiceStep) bool { return d.Step == step.Step })))
	}) {
		read, err := w.passAddresses(ctx, request, pass, services.Addresses)
		if err != nil {
			return w.retry(ctx, request, now, "erasure_addresses_failed", err, false)
		}
		emails = read
	}

	var failures, awaiting []serviceFailure
	for _, step := range due {
		switch {
		case step.transport() == erasure.TransportManual:
			failures = append(failures, serviceFailure{step: step.Step, err: manualStep{step: step.Step}})
			continue
		case !step.transport().Commands():
			awaiting = append(awaiting, serviceFailure{step: step.Step, err: asked.awaits(step.Step, now, services.ReplyTimeout)})
			continue
		}
		command := erasure.Command{RequestID: request.ID, SubjectID: request.SubjectID}
		if takesAddresses(step.Step) {
			command.Emails = emails
		}
		stepCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
		result, err := step.Sender.Erase(stepCtx, command)
		cancel()
		if err != nil {
			failures = append(failures, serviceFailure{step: step.Step, err: err})
			continue
		}
		if err := w.store.CompleteServiceErasureStep(ctx, request.ID, leaseToken, step.Step, w.config.Now(), result.Counts); err != nil {
			// A lost lease means another worker owns the request now: stop
			// before calling anything else under a stale claim.
			return w.retry(ctx, request, now, string(step.Step)+"_checkpoint_failed", err, false)
		}
		completed[step.Step] = true
	}
	// SkyNotify erased the person in this pass: the received notice goes
	// before the pass ends, whatever the other services answered.
	w.noticeReceived(ctx, request, leaseToken, completed, services, pass)
	// A wait comes last, so the code names a service that failed when there
	// is one.
	failures = append(append(failures, waiting...), awaiting...)
	if len(failures) == 0 {
		if asked != nil && len(asked.publish) > 0 {
			// HTTP confirmed every service in this pass: the event still goes
			// out, so their replies prove the line (TransportBoth).
			if err := asked.store.DispatchErasure(ctx, request.ID, leaseToken, w.config.Now(), asked.publish); err != nil {
				return w.retry(ctx, request, now, "erasure_event_failed", err, false)
			}
		}
		return nil
	}
	code, permanent, cause := classifyServiceFailures(failures)
	return release(code, cause, permanent)
}

// classifyServiceFailures turns one pass's failures into one retry decision:
// any rejection sends the request to manual intervention; otherwise any
// ordinary failure spends an attempt; only when every failure is deferred is
// the attempt refunded, until the earliest time a service asked for. When the
// first failure is a step that only waits, every failure is one, and the code
// is `erase_<service>_waiting`, or `erase_<service>_awaiting_reply` when it
// waits for the service's reply event.
func classifyServiceFailures(failures []serviceFailure) (code string, permanent bool, cause error) {
	messages := make([]string, 0, len(failures))
	for _, failure := range failures {
		messages = append(messages, failure.err.Error())
	}
	message := strings.Join(messages, "; ")
	for _, failure := range failures {
		var rejected permanentFailure
		if errors.As(failure.err, &rejected) {
			return rejected.PermanentCode(), true, errors.New(message)
		}
	}
	var earliest time.Time
	for _, failure := range failures {
		var deferred deferredFailure
		if !errors.As(failure.err, &deferred) {
			// Flattened on purpose: the joined cause must not expose a
			// deferred member, or the retry would refund this attempt.
			return string(failure.step) + "_failed", false, errors.New(message)
		}
		if at := deferred.RetryAt(); earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	code = string(failures[0].step) + "_failed"
	waiting := true
	switch failures[0].err.(type) {
	case notYetDue:
		code = string(failures[0].step) + "_waiting"
	case awaitingReply:
		code = user.AwaitingReplyErrorCode(failures[0].step)
	default:
		waiting = false
	}
	return code, false, deferredServiceErasure{message: message, at: earliest, waiting: waiting}
}

type deferredServiceErasure struct {
	message string
	at      time.Time
	// waiting: every failure only waits for a token window or a reply event.
	// The wait ends at a known time, so it is refunded past the deferral
	// horizon too.
	waiting bool
}

func (e deferredServiceErasure) Error() string      { return e.message }
func (e deferredServiceErasure) RetryAt() time.Time { return e.at }
func (e deferredServiceErasure) Waiting() bool      { return e.waiting }
