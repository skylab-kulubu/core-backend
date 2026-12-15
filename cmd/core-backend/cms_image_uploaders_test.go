package main

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/editablesites"
)

// clientRoles answers the roles on each client; a client it does not name
// cannot be read.
type clientRoles map[string][]string

func (c clientRoles) EffectiveClientRoles(_ context.Context, _ uuid.UUID, client string) ([]string, error) {
	roles, ok := c[client]
	if !ok {
		return nil, errors.New("keycloak is away")
	}
	return roles, nil
}

// A CMS image's uploader edits at least one site: one yes is enough when
// another site cannot be read, and a no needs every site read.
func TestCMSImageUploaders(t *testing.T) {
	t.Parallel()
	if cmsImageUploaders(nil) != nil {
		t.Fatal("no site configured must leave the rule unknown")
	}
	configured := []editablesites.Site{{ClientID: "frontend-main"}, {ClientID: "frontend-arge"}}
	access := []string{editablesites.AccessRole}
	for name, tc := range map[string]struct {
		roles   clientRoles
		editor  bool
		unknown bool
	}{
		"edits one":                  {clientRoles{"frontend-main": access, "frontend-arge": nil}, true, false},
		"edits one, other unread":    {clientRoles{"frontend-main": access}, true, false},
		"only reads":                 {clientRoles{"frontend-main": {"content:read"}, "frontend-arge": nil}, false, false},
		"edits none, another unread": {clientRoles{"frontend-arge": nil}, false, true},
	} {
		sites := editablesites.New(configured, tc.roles, editablesites.Options{})
		got, err := cmsImageUploaders(sites).CMSEditor(context.Background(), authz.Principal{ID: uuid.NewString()})
		if got != tc.editor || (err != nil) != tc.unknown {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
