package ticket_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type peopleDown struct{}

func (peopleDown) GetUser(context.Context, uuid.UUID) (identity.Person, error) {
	return identity.Person{}, errors.New("keycloak: 503")
}

// The account a new door staff needs: opened with the directory's name and
// e-mail for who never signed in; a person in neither place has none, and a
// directory that cannot be read is no answer about the person.
func TestAccountOpener(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	users := user.NewMemoryStore()
	dir := identity.NewMemory()
	id := uuid.New()
	dir.PutUser(identity.Person{ID: id, Email: "elif@example.com", FirstName: "Elif", LastName: "Kaya"})
	open := ticket.AccountOpener(users, dir)
	for range 2 {
		if err := open(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if u, err := users.Get(ctx, id); err != nil || u.Email != "elif@example.com" || u.FirstName != "Elif" {
		t.Fatalf("%+v %v", u, err)
	}
	if err := open(ctx, uuid.New()); !errors.Is(err, event.ErrNoAccount) {
		t.Fatalf("nobody: %v", err)
	}
	down := ticket.AccountOpener(users, peopleDown{})
	if err := down(ctx, id); err != nil {
		t.Fatalf("an account core has needs no directory: %v", err)
	}
	if err := down(ctx, uuid.New()); !errors.Is(err, ownerteam.ErrUnavailable) || errors.Is(err, event.ErrNoAccount) {
		t.Fatalf("the directory down: %v", err)
	}
}
