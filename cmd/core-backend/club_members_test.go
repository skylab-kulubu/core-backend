package main

import (
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Without KEYCLOAK_URL the club membership question is not served (503):
// the in-memory directory would answer everyone "found": false, and SkyMail
// would release every address.
func TestClubMembersNeedKeycloak(t *testing.T) {
	dir, users := identity.NewMemory(), user.NewMemoryStore()
	if got := clubMembersFor(false, dir, users, authz.DefaultPrivilegedRoots()); got != nil || got.Enabled() {
		t.Fatalf("without Keycloak: %v", got)
	}
	if got := clubMembersFor(true, dir, users, authz.DefaultPrivilegedRoots()); !got.Enabled() {
		t.Fatal("with Keycloak the question is off")
	}
}
