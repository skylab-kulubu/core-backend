package ticket

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// openAccount makes sure core has an account row for the person: theirs, or
// one opened from the directory for who never signed in here. A person in
// neither is ErrNotFound. A nil users or people reads nobody there.
func openAccount(ctx context.Context, users user.Store, people PersonReader, id uuid.UUID) error {
	if users != nil {
		if _, err := users.Get(ctx, id); err == nil {
			return nil
		} else if !errors.Is(err, user.ErrNotFound) {
			return err
		}
	}
	if people == nil {
		return ErrNotFound
	}
	person, err := people.GetUser(ctx, id)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("%w: %w", ownerteam.ErrUnavailable, err)
	}
	if users == nil {
		return nil
	}
	_, _, err = user.NewService(users).Ensure(ctx, id, user.Profile{
		Email:       person.Email,
		FirstName:   person.FirstName,
		LastName:    person.LastName,
		Username:    person.Username,
		SchoolEmail: person.SchoolEmail,
		SkyNumber:   person.SkyNumber,
	})
	return err
}

// AccountOpener opens a new door staff's account as adding a participant
// opens theirs (ApplyForOther).
func AccountOpener(users user.Store, people PersonReader) event.AccountOpener {
	return func(ctx context.Context, id uuid.UUID) error {
		err := openAccount(ctx, users, people, id)
		if errors.Is(err, ErrNotFound) || errors.Is(err, user.ErrAccountBlocked) {
			return event.ErrNoAccount
		}
		return err
	}
}
