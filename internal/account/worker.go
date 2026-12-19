package account

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessgate"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type Store interface {
	ClaimDeletionRequest(context.Context, time.Time, time.Duration) (user.DeletionRequest, bool, error)
	// CompletedDeletionSteps returns each checkpointed step with the time it
	// was checkpointed.
	CompletedDeletionSteps(context.Context, uuid.UUID, uuid.UUID) (map[user.DeletionStep]time.Time, error)
	CompleteDeletionStep(context.Context, uuid.UUID, uuid.UUID, user.DeletionStep, time.Time) error
	CompleteServiceErasureStep(context.Context, uuid.UUID, uuid.UUID, user.DeletionStep, time.Time, map[string]int64) error
	RetryDeletionRequest(ctx context.Context, requestID, leaseToken uuid.UUID, at, next time.Time, code string, manual, refundAttempt bool) error
	CompleteDeletionRequest(context.Context, uuid.UUID, uuid.UUID, time.Time) error
	AnonymizeAccount(context.Context, uuid.UUID, time.Time, []string) error
	MediaForDeletion(context.Context, uuid.UUID) ([]uuid.UUID, error)
}

// countedAnonymizer is a Store whose anonymize_core answers counts for the
// completion proof (user.PostgresStore).
type countedAnonymizer interface {
	AnonymizeAccountCounted(context.Context, uuid.UUID, time.Time, []string) (map[string]int64, error)
}

type Identity interface {
	EnsureDisabled(context.Context, uuid.UUID) error
	EnsureLoggedOut(context.Context, uuid.UUID) error
	EnsureDeleted(context.Context, uuid.UUID) error
}

// ContactConsentEraser deletes every contact consent of a person: their
// account's and those given for any of their addresses (internal/consent).
type ContactConsentEraser interface {
	EraseSubject(ctx context.Context, userID uuid.UUID, addresses []string) (int64, error)
}

// SkyPassWalletEraser withdraws every SkyPass Wallet pass of a person: its
// codes stop and Google's copy loses their name and skyNumber
// (internal/skypass).
type SkyPassWalletEraser interface {
	EraseSubject(ctx context.Context, userID uuid.UUID) (int64, error)
}

// CommunicationPreferenceEraser deletes every communication preference of a person
// (internal/commpref).
type CommunicationPreferenceEraser interface {
	EraseSubject(ctx context.Context, userID uuid.UUID) (int64, error)
}

// AppPreferenceEraser deletes every App preference of a person, in every app
// (internal/apppref).
type AppPreferenceEraser interface {
	EraseSubject(ctx context.Context, userID uuid.UUID) (int64, error)
}

type MediaEraser interface {
	EnsureErased(context.Context, uuid.UUID, time.Time) error
	EnsureSubjectUploadsErased(context.Context, uuid.UUID, time.Time) error
}

type WorkerConfig struct {
	Now                  func() time.Time
	Lease                time.Duration
	RetryDelay           time.Duration
	MaxAttempts          int
	StepTimeout          time.Duration
	DeferredRetryHorizon time.Duration
	AccessBlocker        accessgate.BlockWriter
	// Services is the service erasure step group (ADR-0051), built by
	// NewServiceErasure. The saga holds a step for every registry entry
	// whether or not Services has a sender for it: an entry without one sends
	// the request to manual intervention, so no service is ever passed over
	// as erased.
	Services ServiceErasure
	// ContactConsents erases the person's contact consents in the
	// erase_contact_consents step. Nil fails the step: a person is never
	// reported erased while their consents may remain.
	ContactConsents ContactConsentEraser
	// SkyPassWallet withdraws the person's Google Wallet passes in the
	// erase_skypass_wallet step. Nil fails the step, as above.
	SkyPassWallet SkyPassWalletEraser
	// CommunicationPreferences deletes the person's communication preferences in the
	// erase_communication_preferences step. Nil fails the step, as above.
	CommunicationPreferences CommunicationPreferenceEraser
	// AppPreferences deletes the person's App preferences in the
	// erase_app_preferences step. Nil fails the step, as above.
	AppPreferences AppPreferenceEraser
	// Notices tells the person their request was received and that their
	// account was deleted (deletion_notices.go). Nil sends neither; they
	// are best effort and never hold the erasure back.
	Notices *DeletionNotices
}

type Worker struct {
	store    Store
	identity Identity
	media    MediaEraser
	config   WorkerConfig
	// services holds one step per registry entry, in registry order.
	services ServiceErasure
	// saga lists the steps of one pass in order.
	saga func(user.DeletionRequest, time.Time) []sagaStep
}

// sagaStep is one checkpointed step, or, when services is set, the service
// erasure group whose steps are checkpointed one by one. A step with
// withAddresses runs with the person's addresses of the pass instead of run.
type sagaStep struct {
	name          user.DeletionStep
	run           func(context.Context, uuid.UUID) error
	withAddresses func(context.Context, uuid.UUID, []string) error
	// counted is withAddresses that also answers counts for the proof
	// (anonymize_core); its checkpoint keeps them.
	counted  func(context.Context, uuid.UUID, []string) (map[string]int64, error)
	services *ServiceErasure
}

// erasurePass is what one pass reads once and keeps for that pass only: the
// person's addresses, for the service steps and anonymize_core alike, and the
// time each step was checkpointed, this pass's checkpoints included.
type erasurePass struct {
	emails      []string
	read        bool
	checkpoints map[user.DeletionStep]time.Time
	// The deletion notices of the pass (deletion_notices.go): whether the
	// received one was tried, and the addresses the completed one goes to,
	// read before the identity is deleted.
	receivedNoticeTried   bool
	completedNoticeRead   bool
	completedNoticeEmails []string
}

func NewWorker(store Store, identity Identity, config WorkerConfig, media ...MediaEraser) *Worker {
	if config.Now == nil {
		config.Now = func() time.Time { return time.Now().UTC() }
	}
	if config.Lease <= 0 {
		config.Lease = 5 * time.Minute
	}
	if config.RetryDelay < 0 {
		config.RetryDelay = 0
	}
	if config.MaxAttempts <= 0 {
		config.MaxAttempts = 8
	}
	if config.StepTimeout <= 0 {
		config.StepTimeout = 15 * time.Second
	}
	if config.DeferredRetryHorizon <= 0 {
		config.DeferredRetryHorizon = 48 * time.Hour
	}
	worker := &Worker{store: store, identity: identity, config: config, services: registryServices(config.Services)}
	if len(media) > 0 {
		worker.media = media[0]
	}
	worker.saga = worker.coreSaga
	return worker
}

func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	now := w.config.Now()
	request, ok, err := w.store.ClaimDeletionRequest(ctx, now, w.config.Lease)
	if err != nil || !ok {
		return ok, err
	}
	if request.LeaseToken == nil {
		return true, fmt.Errorf("account erasure claim request_id=%s: missing lease token", request.ID)
	}
	leaseToken := *request.LeaseToken
	if w.config.AccessBlocker == nil {
		return true, w.retry(ctx, request, now, "platform_block_failed", errors.New("account access marker writer unavailable"), false)
	}
	if err := w.config.AccessBlocker.EnsureBlocked(ctx, request.SubjectID.String()); err != nil {
		return true, w.retry(ctx, request, now, "platform_block_failed", err, false)
	}
	checkpoints, err := w.store.CompletedDeletionSteps(ctx, request.ID, leaseToken)
	if err != nil {
		return true, w.retry(ctx, request, now, "read_steps_failed", err, false)
	}
	completed := make(map[user.DeletionStep]bool, len(checkpoints))
	for step := range checkpoints {
		completed[step] = true
	}
	// Steps run in order and a failure ends the pass, so a step runs only
	// after every step before it is checkpointed: anonymize_core waits for
	// every service, delete_identity for everything.
	pass := &erasurePass{checkpoints: checkpoints}
	for _, step := range w.saga(request, now) {
		if step.services != nil {
			if err := w.runServiceErasure(ctx, request, leaseToken, completed, now, step.services, pass); err != nil {
				return true, err
			}
			continue
		}
		if completed[step.name] {
			continue
		}
		if step.name == user.DeletionStepDeleteIdentity {
			// The last moment the person's addresses can be read.
			w.completedNoticeAddresses(ctx, request, pass)
		}
		run := step.run
		var counts map[string]int64
		if step.withAddresses != nil || step.counted != nil {
			emails, err := w.passAddresses(ctx, request, pass, w.services.Addresses)
			if err != nil {
				return true, w.retry(ctx, request, now, "erasure_addresses_failed", err, false)
			}
			if step.counted != nil {
				run = func(ctx context.Context, id uuid.UUID) (err error) {
					counts, err = step.counted(ctx, id, emails)
					return err
				}
			} else {
				run = func(ctx context.Context, id uuid.UUID) error { return step.withAddresses(ctx, id, emails) }
			}
		}
		stepCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
		err := run(stepCtx, request.SubjectID)
		cancel()
		if err != nil {
			return true, w.retry(ctx, request, now, string(step.name)+"_failed", err, false)
		}
		// A checkpoint carries the time its step finished, not the start of
		// the pass: the completion proof lists when each step was done.
		finished := w.config.Now()
		checkpoint := func() error { return w.store.CompleteDeletionStep(ctx, request.ID, leaseToken, step.name, finished) }
		if len(counts) > 0 {
			checkpoint = func() error {
				return w.store.CompleteServiceErasureStep(ctx, request.ID, leaseToken, step.name, finished, counts)
			}
		}
		if err := checkpoint(); err != nil {
			return true, w.retry(ctx, request, now, string(step.name)+"_checkpoint_failed", err, false)
		}
		pass.checkpoints[step.name] = finished
	}
	// The completed notice is claimed under the lease, so it is sent once,
	// and sent only once the completion is written: it never says deleted
	// of a request that is not.
	notify := w.claimCompleted(ctx, request, leaseToken)
	if err := w.store.CompleteDeletionRequest(ctx, request.ID, leaseToken, w.config.Now()); err != nil {
		return true, w.retry(ctx, request, now, "complete_request_failed", err, false)
	}
	if notify {
		w.noticeCompleted(ctx, request, pass)
	}
	return true, nil
}

// coreSaga is the erasure order (ADR-0051, spec §4): block the identity, erase
// the person's contact consents (ADR-0062), withdraw their SkyPass from
// Google Wallet, delete their communication preferences (ADR 0067), have
// every service erase the person, erase core and its guest data, then
// media, and delete the identity last.
//
// The consents go before the services: they are core's own and wait for no
// one, and a service can hold the saga for a long time (the CMS waits out
// its token window, a service that is down defers for days). A person who
// asked to be erased gets no further invitation meanwhile.
func (w *Worker) coreSaga(request user.DeletionRequest, now time.Time) []sagaStep {
	return []sagaStep{
		{name: user.DeletionStepDisableIdentity, run: w.identity.EnsureDisabled},
		{name: user.DeletionStepLogoutSessions, run: w.identity.EnsureLoggedOut},
		{name: user.DeletionStepEraseContactConsents, withAddresses: func(ctx context.Context, id uuid.UUID, emails []string) error {
			if w.config.ContactConsents == nil {
				return errors.New("contact consent eraser unavailable")
			}
			_, err := w.config.ContactConsents.EraseSubject(ctx, id, emails)
			return err
		}},
		// Core's own like the consents: the pass stops opening the door and
		// Google forgets the name on it before any service holds the saga.
		{name: user.DeletionStepEraseSkyPassWallet, run: func(ctx context.Context, id uuid.UUID) error {
			if w.config.SkyPassWallet == nil {
				return errors.New("skypass wallet eraser unavailable")
			}
			_, err := w.config.SkyPassWallet.EraseSubject(ctx, id)
			return err
		}},
		// Core's own too: the person's choices of which News mail to get
		// go before any service holds the saga. The account is disabled
		// already, so the defaults that come back mail no one.
		{name: user.DeletionStepEraseCommunicationPreferences, run: func(ctx context.Context, id uuid.UUID) error {
			if w.config.CommunicationPreferences == nil {
				return errors.New("communication preference eraser unavailable")
			}
			_, err := w.config.CommunicationPreferences.EraseSubject(ctx, id)
			return err
		}},
		// Core's own too: the person's view settings in every app.
		{name: user.DeletionStepEraseAppPreferences, run: func(ctx context.Context, id uuid.UUID) error {
			if w.config.AppPreferences == nil {
				return errors.New("app preference eraser unavailable")
			}
			_, err := w.config.AppPreferences.EraseSubject(ctx, id)
			return err
		}},
		{services: &w.services},
		// Core's own data: its proof keeps the count of Unticketed
		// respondent rows deleted (docs/form-respondents.md) when the store
		// reports it.
		{name: user.DeletionStepAnonymizeCore, counted: func(ctx context.Context, id uuid.UUID, emails []string) (map[string]int64, error) {
			if counted, ok := w.store.(countedAnonymizer); ok {
				return counted.AnonymizeAccountCounted(ctx, id, now, emails)
			}
			return nil, w.store.AnonymizeAccount(ctx, id, now, emails)
		}},
		{name: user.DeletionStepEraseProfile, run: func(ctx context.Context, _ uuid.UUID) error {
			// The profile picture and the uploads anonymize_core recorded.
			// Each one is tried even when another fails; the error counts the
			// failures and carries the first.
			mediaIDs, err := w.store.MediaForDeletion(ctx, request.ID)
			if err != nil || len(mediaIDs) == 0 {
				return err
			}
			if w.media == nil {
				return fmt.Errorf("profile media eraser unavailable")
			}
			failed := 0
			var first error
			for _, mediaID := range mediaIDs {
				if err := w.media.EnsureErased(ctx, mediaID, now); err != nil {
					failed++
					if first == nil {
						first = err
					}
				}
			}
			if failed == 0 {
				return nil
			}
			err = fmt.Errorf("%d of %d media not erased: %w", failed, len(mediaIDs), first)
			if failed < len(mediaIDs) {
				// The pass erased some (a person with many files meets the
				// step timeout): the attempt is given back.
				return partlyErased{err: err, at: now.Add(30 * time.Second)}
			}
			return err
		}},
		{name: user.DeletionStepEraseUploads, run: func(ctx context.Context, id uuid.UUID) error {
			if w.media == nil {
				return fmt.Errorf("staged upload eraser unavailable")
			}
			return w.media.EnsureSubjectUploadsErased(ctx, id, now)
		}},
		{name: user.DeletionStepDeleteIdentity, run: w.identity.EnsureDeleted},
	}
}

// passAddresses reads the person's addresses the first time a pass needs
// them and hands the same ones to every later step of that pass.
func (w *Worker) passAddresses(ctx context.Context, request user.DeletionRequest, pass *erasurePass, source ErasureAddressSource) ([]string, error) {
	if pass.read {
		return pass.emails, nil
	}
	if source == nil {
		return nil, errors.New("erasure address source unavailable")
	}
	addressCtx, cancel := context.WithTimeout(ctx, w.config.StepTimeout)
	emails, err := source.ErasureAddresses(addressCtx, request.SubjectID)
	cancel()
	if err != nil {
		return nil, err
	}
	pass.emails, pass.read = emails, true
	return emails, nil
}

// retry releases the claim. A permanent failure goes to manual intervention at
// once; a deferred one (RetryAt) refunds the attempt until the horizon, and
// past it too when it made progress (Progressed), since what is left shrinks
// with every such pass; any other failure spends an attempt and goes to
// manual intervention when the budget is spent.
//
// The error it returns is the worker's log line (spec §2.7): the code, which
// names the step, and the request_id. It never carries the subject, and the
// cause carries no address or name.
func (w *Worker) retry(ctx context.Context, request user.DeletionRequest, now time.Time, code string, cause error, permanent bool) error {
	return w.retryWith(ctx, request, now, code, cause, permanent, func(next time.Time, manual, refundAttempt bool) error {
		// updated_at is the moment of this change, read now rather than at the
		// start of the pass; the next attempt's time goes only to next_attempt_at.
		return w.store.RetryDeletionRequest(ctx, request.ID, *request.LeaseToken, w.config.Now(), next, code, manual, refundAttempt)
	})
}

// retryWith is retry with release writing the decision.
func (w *Worker) retryWith(ctx context.Context, request user.DeletionRequest, now time.Time, code string, cause error, permanent bool,
	release func(next time.Time, manual, refundAttempt bool) error) error {
	if request.LeaseToken == nil {
		return fmt.Errorf("account erasure %s request_id=%s: without lease token: %w", code, request.ID, cause)
	}
	next := now.Add(w.config.RetryDelay)
	manual := permanent || request.AttemptCount >= w.config.MaxAttempts
	refundAttempt := false
	var deferred interface{ RetryAt() time.Time }
	var progress interface{ Progressed() bool }
	progressed := errors.As(cause, &progress) && progress.Progressed()
	// A pure wait for a token window (service erasure, ungated service) ends
	// at a known time: it is refunded past the horizon too, and comes back
	// exactly when the window ends.
	var wait interface{ Waiting() bool }
	waiting := errors.As(cause, &wait) && wait.Waiting()
	horizon := request.CreatedAt.Add(w.config.DeferredRetryHorizon)
	withinHorizon := now.Before(horizon)
	if !permanent && errors.As(cause, &deferred) && (withinHorizon || progressed || waiting) {
		if retryAt := deferred.RetryAt(); retryAt.After(next) {
			next = retryAt
		}
		if withinHorizon && !waiting && next.After(horizon) {
			next = horizon
		}
		// A staged upload can legitimately retain its pre-publication lease for
		// the configured grace period and an R2 delete failure adds another
		// durable retry delay. Atomically refund this claim under the lease fence
		// so any later genuine failure still receives the full attempt budget.
		// A deferral that made progress is refunded past the horizon too: a
		// person with many files is not sent to manual intervention because
		// earlier steps spent the horizon waiting for a service.
		manual = false
		refundAttempt = true
	}
	if err := release(next, manual, refundAttempt); err != nil {
		return fmt.Errorf("account erasure %s request_id=%s; checkpoint retry: %w", code, request.ID, err)
	}
	return fmt.Errorf("account erasure %s request_id=%s: %w", code, request.ID, cause)
}

// Maintain runs the worker in the background until ctx is cancelled. The
// returned channel closes once the pass in flight has returned after that;
// shutdown waits on it. A request cut short stays leased until its lease
// runs out (WorkerConfig.Lease), when a task claims it again.
func Maintain(ctx context.Context, worker *Worker, interval time.Duration, onError func(error)) <-chan struct{} {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			worked, err := worker.RunOnce(ctx)
			if err != nil && onError != nil {
				onError(err)
			}
			if worked {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
