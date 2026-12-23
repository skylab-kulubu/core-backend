package teaminvite

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Store keeps the invitations (PostgresStore).
type Store interface {
	// Create opens inv and queues its mail, within the limits; one already
	// waiting for the same Group and address is answered instead, unchanged
	// (created false).
	Create(ctx context.Context, inv Invitation) (stored Invitation, created bool, err error)
	Get(ctx context.Context, id uuid.UUID) (Invitation, error)
	// List are the Group's waiting invitations and those finished since,
	// newest first.
	List(ctx context.Context, groupID uuid.UUID, since time.Time) ([]Invitation, error)
	// Resend queues the mail again.
	Resend(ctx context.Context, id uuid.UUID, now time.Time) (Invitation, error)
	// Revoke ends a waiting invitation; one already revoked stays as it is.
	Revoke(ctx context.Context, id uuid.UUID, now time.Time) error
	// Expire ends the invitations whose last day has passed.
	Expire(ctx context.Context, now time.Time) (int, error)

	// WaitingFor are the invitations waiting for one of addresses at now,
	// newest first.
	WaitingFor(ctx context.Context, addresses []string, now time.Time) ([]Invitation, error)
	// Settle holds the invitation while decide looks at it as it is now, and
	// writes the Ending decide answers (none when its Status is empty).
	// Whatever else would end it meanwhile waits. ErrUnavailable: it could
	// not be held.
	Settle(ctx context.Context, id uuid.UUID, now time.Time, decide func(ctx context.Context, i Invitation) (Ending, error)) error
	// Decline ends a waiting invitation as declined; ErrNotFound when it
	// ended meanwhile.
	Decline(ctx context.Context, id uuid.UUID, now time.Time) error
	// DeclineByDigest declines the waiting invitation that sent the key
	// digest is of; false when there is none.
	DeclineByDigest(ctx context.Context, digest []byte, now time.Time) (bool, error)

	// ClaimMail leases the next due mail, nil when none is due.
	ClaimMail(ctx context.Context, now time.Time, lease time.Duration) (*Mail, error)
	// AddDeclineKey keeps the SHA-256 of the key m is about to carry beside
	// those of the earlier sends, whose links keep working; false when the invitation ended or the lease was lost meanwhile, and
	// the mail must not go.
	AddDeclineKey(ctx context.Context, m Mail, digest []byte) (bool, error)
	// RetryMail gives m back for a later try, with its GroupMissingAt.
	RetryMail(ctx context.Context, m Mail, at time.Time) error
	// CompleteMail takes m off the queue; sentAt is nil when it did not go.
	CompleteMail(ctx context.Context, m Mail, sentAt *time.Time) error
	// DropMailsBefore takes the mails queued before before off the queue.
	DropMailsBefore(ctx context.Context, before time.Time) (int, error)
	// Void ends a waiting invitation that can no longer be kept.
	Void(ctx context.Context, id uuid.UUID, now time.Time) error
}

// Ending is how Settle ends an invitation; AcceptedBy goes with
// StatusAccepted alone.
type Ending struct {
	Status     Status
	AcceptedBy *uuid.UUID
}

// Mail is an invitation's mail as the worker holds it.
type Mail struct {
	ID        uuid.UUID
	GroupID   uuid.UUID
	Email     string
	InviterID uuid.UUID
	ExpiresAt time.Time
	// Send is how many times the mail was sent again: 0 the first.
	Send     int
	Attempts int
	// GroupMissingAt is since when Keycloak has said the Group is not there;
	// nil while it is.
	GroupMissingAt *time.Time
	// ClaimedAt is the lease: another worker's writes do not match it.
	ClaimedAt time.Time
}
