package event

import (
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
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

// openNewDoorStaff opens the accounts an update of the Event needs, before
// the update reads the Event: it writes back the whole Event it read, so a
// slow directory in between would undo what someone else saved meanwhile. It
// reads the Event itself, for the people already on the list and for p's
// right: who may not edit it or assign its door staff opens nobody's account,
// and update answers them. Someone taken off the list in between is still
// refused by the database, by name.
func (s *service) openNewDoorStaff(ctx context.Context, p authz.Principal, id uuid.UUID, ids []uuid.UUID) error {
	if s.openAccount == nil || len(ids) == 0 {
		return nil
	}
	e, err := s.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.hidden(p, e) != nil ||
		!s.authz.Allow(p, s.eventResource(e, authz.TypeEvent), authz.Update) ||
		!s.authz.Allow(p, s.eventResource(e, authz.TypeEvent), authz.Assign) {
		return nil
	}
	return s.openDoorStaff(ctx, ids, e.DoorStaffIDs)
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
