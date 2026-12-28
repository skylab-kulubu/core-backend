package season

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

var (
	ErrNotFound  = errors.New("season: not found")
	ErrForbidden = errors.New("season: forbidden")
	ErrInvalid   = errors.New("season: invalid")
	// ErrHasMemberships: club memberships are recorded in the Season, so it
	// is not archived (docs/club-membership.md).
	ErrHasMemberships = errors.New("season: has club memberships")
	// ErrMembershipOverlap: the Season's membership year shares a day with
	// another's, so it does not come back from the archive.
	ErrMembershipOverlap = errors.New("season: membership year overlaps")
)

// InvalidError is an ErrInvalid that says why.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return "season: invalid: " + e.Reason }
func (e *InvalidError) Unwrap() error { return ErrInvalid }

// The reasons a Season is refused.
const (
	ReasonNameRequired = "name_required"
	ReasonActiveNull   = "active_null"
)

type Season struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	StartDate  *time.Time `json:"startDate,omitempty"`
	EndDate    *time.Time `json:"endDate,omitempty"`
	Active     bool       `json:"active"`
	ArchivedAt *time.Time `json:"archivedAt,omitempty"`
	ArchivedBy *uuid.UUID `json:"archivedBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

type Store interface {
	List(ctx context.Context, activeOnly bool) ([]Season, error)
	ListLifecycle(ctx context.Context, visibility lifecycle.Visibility) ([]Season, error)
	Get(ctx context.Context, id uuid.UUID) (Season, error)
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (Season, error)
	Create(ctx context.Context, s Season) (Season, error)
	Update(ctx context.Context, s Season) (Season, error)
	Archive(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error
	Restore(ctx context.Context, id uuid.UUID) error
}

type Service interface {
	List(ctx context.Context, activeOnly bool) ([]Season, error)
	ListLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]Season, error)
	Get(ctx context.Context, id uuid.UUID) (Season, error)
	Create(ctx context.Context, p authz.Principal, in Season) (Season, error)
	// Update overwrites the Season's fields with in's.
	Update(ctx context.Context, p authz.Principal, id uuid.UUID, in Season) (Season, error)
	// Patch writes the fields patch sent and keeps every other (PUT and
	// PATCH /v1/seasons/{id}).
	Patch(ctx context.Context, p authz.Principal, id uuid.UUID, patch Patch) (Season, error)
	Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error
	Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Season, error)
}

type service struct {
	store Store
	authz authz.Authorizer
}

func NewService(store Store, az authz.Authorizer) Service {
	return &service{store: store, authz: az}
}

func (s *service) List(ctx context.Context, activeOnly bool) ([]Season, error) {
	return s.store.List(ctx, activeOnly)
}

func (s *service) ListLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]Season, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeSeason}, authz.Delete) {
		return nil, ErrForbidden
	}
	return s.store.ListLifecycle(ctx, visibility)
}

func (s *service) Get(ctx context.Context, id uuid.UUID) (Season, error) {
	return s.store.Get(ctx, id)
}

func (s *service) Create(ctx context.Context, p authz.Principal, in Season) (Season, error) {
	if in.Name == "" {
		return Season{}, &InvalidError{Reason: ReasonNameRequired}
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeSeason}, authz.Create) {
		return Season{}, ErrForbidden
	}
	return s.store.Create(ctx, in)
}

func (s *service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, in Season) (Season, error) {
	if _, err := s.store.Get(ctx, id); err != nil {
		return Season{}, err
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeSeason}, authz.Update) {
		return Season{}, ErrForbidden
	}
	if in.Name == "" {
		return Season{}, &InvalidError{Reason: ReasonNameRequired}
	}
	in.ID = id
	return s.store.Update(ctx, in)
}

func (s *service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	if _, err := s.store.GetIncludingArchived(ctx, id); err != nil {
		return err
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeSeason}, authz.Delete) {
		return ErrForbidden
	}
	return s.store.Archive(ctx, id, lifecycle.ActorID(p.ID))
}

func (s *service) Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (Season, error) {
	if _, err := s.store.GetIncludingArchived(ctx, id); err != nil {
		return Season{}, err
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeSeason}, authz.Delete) {
		return Season{}, ErrForbidden
	}
	if err := s.store.Restore(ctx, id); err != nil {
		return Season{}, err
	}
	return s.store.Get(ctx, id)
}
