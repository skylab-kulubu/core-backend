package ticket

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// DoorStaffMember is a door staff of an Event as who may assign them sees
// them (GET /v1/events/{eventId}/door-staff): the name, the e-mail that tells
// two people of one name apart, and the profile picture, nothing else of the
// account. The door staff's own reads (door-staff/stats, the entries) never
// carry the e-mail.
type DoorStaffMember struct {
	ID uuid.UUID `json:"id"`
	// Name is the account's first and last name; "Silinmiş kullanıcı" for
	// an account being erased or erased, "" for an id core has no row of.
	Name string `json:"name"`
	// Email is an active account's e-mail; none otherwise.
	Email string `json:"email,omitempty"`
	// Status is the account's read status (active, deletion_pending,
	// deleted), as the Ticket owners carry it; none without a row.
	Status user.ReadStatus `json:"status,omitempty"`
	// ProfilePictureURL is the picture's address; none without one. The
	// service answers the object key, the handler the address.
	ProfilePictureURL string `json:"profilePictureUrl,omitempty"`
}

// ListDoorStaff answers the Event's door staff in the order of its
// doorStaffIds (the store's, by id), to who may assign them (event.assignDoorStaff: the Owner team's
// Leaders, ADMIN, YK): who already reads their ids in the Event's answer
// (doorStaffIds). A draft p may not see is ErrNotFound; anyone else
// ErrForbidden.
func (s *service) ListDoorStaff(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]DoorStaffMember, error) {
	ev, err := s.events.Get(ctx, eventID)
	if err != nil {
		if errors.Is(err, event.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := s.seen(&p, ev); err != nil {
		return nil, err
	}
	if !s.authz.Allow(p, eventResource(ev, authz.TypeEvent), authz.Assign) {
		return nil, ErrForbidden
	}
	out := make([]DoorStaffMember, 0, len(ev.DoorStaffIDs))
	for _, id := range ev.DoorStaffIDs {
		member := DoorStaffMember{ID: id}
		if s.users != nil {
			u, err := s.users.Get(ctx, id)
			switch {
			case err == nil && u.AccountState != user.AccountActive:
				member.Name, member.Status = user.DeletedDisplayName, u.AccountState.ReadStatus()
			case err == nil:
				member.Name = strings.TrimSpace(u.FirstName + " " + u.LastName)
				member.Email = u.Email
				member.Status = user.ReadStatusActive
				member.ProfilePictureURL = u.ProfilePictureURL
			case !errors.Is(err, user.ErrNotFound):
				return nil, err
			}
		}
		out = append(out, member)
	}
	return out, nil
}
