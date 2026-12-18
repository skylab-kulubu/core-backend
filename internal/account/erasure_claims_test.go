package account_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type claimStates struct {
	state user.ErasureClaimState
	err   error
	asked []user.DeletionStep
}

func (s *claimStates) ErasureClaimState(_ context.Context, _ uuid.UUID, step user.DeletionStep) (user.ErasureClaimState, error) {
	s.asked = append(s.asked, step)
	return s.state, s.err
}

// askedByEvent: SkyNotify is asked with the erasure event.
var askedByEvent = erasure.Transports{user.DeletionStepEraseSkyNotify: erasure.TransportEvent}

func skyNotifyService(t *testing.T) erasure.Service {
	t.Helper()
	service, ok := erasure.ServiceForClient("skynotify-backend")
	if !ok {
		t.Fatal("skynotify has no client")
	}
	return service
}

// A live request answers whose it is and the person's addresses, read for
// this call; the service's own step is the one asked about.
func TestErasureClaimAnswersTheSubjectAndFreshAddresses(t *testing.T) {
	t.Parallel()

	subject, requestID := uuid.New(), uuid.New()
	states := &claimStates{state: user.ErasureClaimState{SubjectID: subject, Dispatched: true}}
	addresses := &fixedAddresses{emails: erasureTestAddresses}
	claim, err := account.NewErasureClaims(states, addresses, askedByEvent).Claim(context.Background(), requestID, skyNotifyService(t))
	if err != nil {
		t.Fatal(err)
	}
	if claim.RequestID != requestID || claim.SubjectID != subject || !slices.Equal(claim.Emails, erasureTestAddresses) {
		t.Fatalf("claim = %+v", claim)
	}
	if addresses.calls != 1 || !slices.Equal(states.asked, []user.DeletionStep{user.DeletionStepEraseSkyNotify}) {
		t.Fatalf("addresses read %d times, steps asked %v", addresses.calls, states.asked)
	}

	addresses.emails = nil
	if claim, err := account.NewErasureClaims(states, addresses, askedByEvent).Claim(context.Background(), requestID, skyNotifyService(t)); err != nil || claim.Emails == nil || len(claim.Emails) != 0 {
		t.Fatalf("a person without addresses: %+v err=%v", claim, err)
	}
}

// A request that is not dispatched, finished or already checkpointed for the
// service is not live, and its addresses are not read; an unknown one is not
// found.
func TestErasureClaimRefusesARequestThatIsNotLive(t *testing.T) {
	t.Parallel()

	subject := uuid.New()
	for name, state := range map[string]user.ErasureClaimState{
		"not dispatched":    {SubjectID: subject},
		"finished":          {SubjectID: subject, Dispatched: true, Finished: true},
		"step checkpointed": {SubjectID: subject, Dispatched: true, StepCompleted: true},
	} {
		addresses := &fixedAddresses{emails: erasureTestAddresses}
		_, err := account.NewErasureClaims(&claimStates{state: state}, addresses, askedByEvent).Claim(context.Background(), uuid.New(), skyNotifyService(t))
		if !errors.Is(err, account.ErrErasureNotLive) || addresses.calls != 0 {
			t.Fatalf("%s: err=%v, addresses read %d times", name, err, addresses.calls)
		}
	}
	addresses := &fixedAddresses{emails: erasureTestAddresses}
	_, err := account.NewErasureClaims(&claimStates{err: user.ErrNotFound}, addresses, askedByEvent).Claim(context.Background(), uuid.New(), skyNotifyService(t))
	if !errors.Is(err, account.ErrErasureNotFound) || addresses.calls != 0 {
		t.Fatalf("unknown request: err=%v, addresses read %d times", err, addresses.calls)
	}
}

// Addresses that cannot be read now are unavailable, and the error carries
// neither an address nor the subject; a store failure is neither not found
// nor not live.
func TestErasureClaimAddressFailureIsUnavailableWithoutPersonalData(t *testing.T) {
	t.Parallel()

	subject := uuid.New()
	states := &claimStates{state: user.ErasureClaimState{SubjectID: subject, Dispatched: true}}
	addresses := &fixedAddresses{err: errors.New("identity: user address lookup failed with status 503")}
	_, err := account.NewErasureClaims(states, addresses, askedByEvent).Claim(context.Background(), uuid.New(), skyNotifyService(t))
	if !errors.Is(err, account.ErrErasureAddressesUnavailable) {
		t.Fatalf("err = %v", err)
	}
	for _, value := range append([]string{subject.String()}, erasureTestAddresses...) {
		if strings.Contains(err.Error(), value) {
			t.Fatalf("error %q carries personal data", err)
		}
	}
	if _, err := account.NewErasureClaims(states, nil, askedByEvent).Claim(context.Background(), uuid.New(), skyNotifyService(t)); !errors.Is(err, account.ErrErasureAddressesUnavailable) {
		t.Fatalf("no address source: %v", err)
	}

	broken := &claimStates{err: errors.New("connection refused")}
	_, err = account.NewErasureClaims(broken, &fixedAddresses{}, askedByEvent).Claim(context.Background(), uuid.New(), skyNotifyService(t))
	if err == nil || errors.Is(err, account.ErrErasureNotFound) || errors.Is(err, account.ErrErasureNotLive) || errors.Is(err, account.ErrErasureAddressesUnavailable) {
		t.Fatalf("store failure: %v", err)
	}
}
