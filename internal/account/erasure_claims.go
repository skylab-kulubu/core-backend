package account

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// ErasureClaimRole is the application permission (a core client role) of the
// claim check: SkyNotify's and Forms' service accounts hold it.
const ErasureClaimRole = "account-erasures:read"

var (
	// ErrErasureNotFound: core holds no deletion request with that id.
	ErrErasureNotFound = errors.New("account erasure: request not found")
	// ErrErasureNotLive: the request is finished, the service's step is
	// checkpointed, or core has not published the erasure event for it. The
	// service has nothing to do.
	ErrErasureNotLive = errors.New("account erasure: request not live")
	// ErrErasureAddressesUnavailable: the addresses could not be read now; a
	// later call may succeed.
	ErrErasureAddressesUnavailable = errors.New("account erasure: addresses unavailable")
)

// ErasureClaimStore reads a request's claim check state (user.PostgresStore).
type ErasureClaimStore interface {
	ErasureClaimState(ctx context.Context, requestID uuid.UUID, step user.DeletionStep) (user.ErasureClaimState, error)
}

// ErasureClaim is the claim check's answer: whose request it is and the
// person's addresses, read afresh for this call. Nothing keeps it.
type ErasureClaim struct {
	RequestID uuid.UUID
	SubjectID uuid.UUID
	Emails    []string
}

// ErasureClaims answers a service's claim check
// (docs/account-erasure-command.md §12): the erasure event carries no
// address, so a service that keeps data under them reads them back here.
type ErasureClaims struct {
	store     ErasureClaimStore
	addresses ErasureAddressSource
}

// NewErasureClaims answers from store, with the addresses read from addresses
// (NewErasureAddresses, the saga's own source).
func NewErasureClaims(store ErasureClaimStore, addresses ErasureAddressSource) *ErasureClaims {
	return &ErasureClaims{store: store, addresses: addresses}
}

// Claim answers the service's claim check of the request. The request is
// live while core has published the erasure event for it, it is not
// finished and the service's step is not checkpointed; otherwise
// ErrErasureNotLive, and the addresses are not read. No error it returns
// carries an address or the subject.
func (c *ErasureClaims) Claim(ctx context.Context, requestID uuid.UUID, service erasure.Service) (ErasureClaim, error) {
	if c == nil || c.store == nil {
		return ErasureClaim{}, fmt.Errorf("%w: claim check not configured", ErrErasureAddressesUnavailable)
	}
	state, err := c.store.ErasureClaimState(ctx, requestID, service.Step)
	if errors.Is(err, user.ErrNotFound) {
		return ErasureClaim{}, ErrErasureNotFound
	}
	if err != nil {
		return ErasureClaim{}, errors.New("account erasure: request could not be read")
	}
	if state.Finished || !state.Dispatched || state.StepCompleted {
		return ErasureClaim{}, ErrErasureNotLive
	}
	if c.addresses == nil {
		return ErasureClaim{}, fmt.Errorf("%w: address source not configured", ErrErasureAddressesUnavailable)
	}
	emails, err := c.addresses.ErasureAddresses(ctx, state.SubjectID)
	if err != nil {
		// The address source's errors name neither the subject nor an
		// address (ErasureAddressSource).
		return ErasureClaim{}, fmt.Errorf("%w: %v", ErrErasureAddressesUnavailable, err)
	}
	if emails == nil {
		emails = []string{}
	}
	return ErasureClaim{RequestID: requestID, SubjectID: state.SubjectID, Emails: emails}, nil
}
