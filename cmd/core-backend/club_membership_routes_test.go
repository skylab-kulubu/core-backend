package main

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// The routes write through the store they are given, the one that queues the
// mails; without the accounts' addresses they do not start.
func TestClubMemberships(t *testing.T) {
	t.Parallel()
	policy := authz.DefaultPolicy()
	store := membership.NewPostgresStore(&pgxpool.Pool{}, nil)
	if off, err := clubMemberships(policy, store, nil, nil, nil, nil); off != nil || err != nil {
		t.Fatalf("off: %v, %v", off, err)
	}
	policy.ClubMembership = true
	if _, err := clubMemberships(policy, store, nil, nil, nil, nil); err == nil {
		t.Fatal("on without Keycloak")
	}
	on, err := clubMemberships(policy, store, nil, &commpref.Recipients{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if service, ok := on.(*membership.Service); !ok || service.Store != store {
		t.Fatalf("on: %#v", on)
	}
}
