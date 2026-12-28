package competitor

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

var (
	ErrNotFound  = errors.New("competitor: not found")
	ErrForbidden = errors.New("competitor: forbidden")
	ErrInvalid   = errors.New("competitor: invalid")
	ErrConflict  = errors.New("competitor: conflict")

	ErrCreateFieldsRequired = fmt.Errorf("%w: user and event ids required", ErrInvalid)
	ErrCompetitorExists     = fmt.Errorf("%w: competitor exists", ErrConflict)
	ErrAccountNotActive     = fmt.Errorf("%w: account not active", ErrConflict)
	ErrEventArchived        = fmt.Errorf("%w: event archived", ErrConflict)
	// ErrOwnCompetitor is a score or win written on the writer's own
	// competitor: nobody scores themselves, a Leader or Privileged neither
	// (as the Competition ledger's own_entrant). It is an
	// ErrForbidden too.
	ErrOwnCompetitor = fmt.Errorf("%w: own competitor", ErrForbidden)
)

type Store interface {
	List(ctx context.Context) ([]Competitor, error)
	ListLifecycle(ctx context.Context, visibility lifecycle.Visibility) ([]Competitor, error)
	Get(ctx context.Context, id uuid.UUID) (Competitor, error)
	GetIncludingWithdrawn(ctx context.Context, id uuid.UUID) (Competitor, error)
	Create(ctx context.Context, c Competitor) (Competitor, error)
	Update(ctx context.Context, c Competitor) (Competitor, error)
	Withdraw(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	Reinstate(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	ListByEvent(ctx context.Context, eventID uuid.UUID) ([]Competitor, error)
	ListByUser(ctx context.Context, userID uuid.UUID) ([]Competitor, error)
	ListByOwnerTeam(ctx context.Context, ownerTeam string) ([]Competitor, error)
	ExistsUserEvent(ctx context.Context, userID, eventID uuid.UUID) (bool, error)
	Winner(ctx context.Context, eventID uuid.UUID) (Competitor, error)
}
