package event

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
)

// DoorStaffInactivePerson is the reason of door_staff_invalid: the person
// has no active account (none anywhere, being erased, or erased).
const DoorStaffInactivePerson = "inactive_person"

// AccountOpener opens core's account row for a person who has none yet (they
// never signed in here) from the club directory, as adding a participant does
// (ticket.AccountOpener). ErrNoAccount for a person with no active account; a
// directory that cannot be read is ownerteam.ErrUnavailable.
type AccountOpener func(ctx context.Context, id uuid.UUID) error

// ErrNoAccount is an AccountOpener's answer for a person with no active
// account.
var ErrNoAccount = errors.New("event: person has no active account")

// DoorStaffError is a new door staff who has no active account: the write is
// refused whole, and the refusal says whom to take off the list. A person
// already on the list stays whatever their account became.
type DoorStaffError struct {
	ID uuid.UUID
}

func (e *DoorStaffError) Error() string { return "event: door staff has no active account" }

func (e *DoorStaffError) Unwrap() error { return ErrInvalid }

// openDoorStaff opens the account of each person who is new to the door
// staff: the search a door staff is picked with (assignable-users) also finds
// people of the directory core has no row for, and the database links only an
// active account. kept are the door staff already on the Event.
func (s *service) openDoorStaff(ctx context.Context, ids, kept []uuid.UUID) error {
	if s.openAccount == nil {
		return nil
	}
	for _, id := range addedDoorStaff(ids, kept) {
		if err := s.openAccount(ctx, id); err != nil {
			if errors.Is(err, ErrNoAccount) {
				return &DoorStaffError{ID: id}
			}
			return err
		}
	}
	return nil
}

// addedDoorStaff are the people of ids not in kept, each once; the zero id
// names nobody.
func addedDoorStaff(ids, kept []uuid.UUID) []uuid.UUID {
	var added []uuid.UUID
	for _, id := range ids {
		if id != uuid.Nil && !slices.Contains(kept, id) && !slices.Contains(added, id) {
			added = append(added, id)
		}
	}
	return added
}
