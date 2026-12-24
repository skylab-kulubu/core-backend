package identity_test

import (
	"context"
	"testing"
	"unsafe"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// A Team's id read from a route parameter is kept by its own bytes: Fiber
// reuses a request's bytes for the next one, so a key that shared them
// would turn into the next request's id and, when the map's hash tags
// match (1 in 128), answer that id with the first Team. The workspace then
// refused a Leader their own Team's meeting (403).
func TestWorkspaceGroupKeepsNoRequestBytes(t *testing.T) {
	ctx := context.Background()
	policy := authz.DefaultPolicy()
	policy.TeamDelegation, policy.TeamWorkspace = true, true
	for i := 0; i < 2000; i++ {
		dir := identity.NewMemory()
		ids := map[string]string{}
		for _, g := range []identity.Group{
			{Name: "UYELER", Path: "/UYELER"},
			{Name: "ARGE", Path: "/UYELER/ARGE"},
			{Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB"},
			{Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		} {
			g.ID = uuid.NewString()
			ids[g.Path] = g.ID
			dir.PutGroup(g)
		}
		d := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
		// The request's bytes: AIRLAB's id, then the next request's WEBLAB.
		request := []byte(ids["/UYELER/ARGE/AIRLAB"])
		if _, err := d.WorkspaceGroup(ctx, unsafe.String(&request[0], len(request))); err != nil {
			t.Fatal(err)
		}
		copy(request, ids["/UYELER/ARGE/WEBLAB"])
		g, err := d.WorkspaceGroup(ctx, ids["/UYELER/ARGE/WEBLAB"])
		if err != nil {
			t.Fatal(err)
		}
		if g.Path != "/UYELER/ARGE/WEBLAB" {
			t.Fatalf("round %d: WEBLAB's id answers %s", i, g.Path)
		}
	}
}

// A Team without its own public_listing takes the nearest Team above's; one
// without any is hidden. An area's is no Team's.
func TestWorkspaceGroupListed(t *testing.T) {
	policy := authz.DefaultPolicy()
	policy.TeamDelegation = true
	dir := identity.NewMemory()
	want := map[string]bool{"AIRLAB": true, "CV": true, "NLP": false, "BERT": false, "WEBLAB": false}
	ids := map[string]string{}
	for _, g := range []identity.Group{
		{Name: "UYELER", Path: "/UYELER"},
		{Name: "ARGE", Path: "/UYELER/ARGE", Attributes: map[string]string{"public_listing": "true"}},
		{Name: "AIRLAB", Path: "/UYELER/ARGE/AIRLAB", Attributes: map[string]string{"public_listing": "true"}},
		{Name: "CV", Path: "/UYELER/ARGE/AIRLAB/CV"},
		{Name: "NLP", Path: "/UYELER/ARGE/AIRLAB/NLP", Attributes: map[string]string{"public_listing": "false"}},
		{Name: "BERT", Path: "/UYELER/ARGE/AIRLAB/NLP/BERT"},
		{Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
	} {
		g.ID = uuid.NewString()
		ids[g.Name] = g.ID
		dir.PutGroup(g)
	}
	d := identity.NewTeamDelegation(policy, dir, dir, identity.TeamDelegationOptions{})
	for code, listed := range want {
		if g, err := d.WorkspaceGroup(context.Background(), ids[code]); err != nil || g.Listed != listed {
			t.Errorf("%s: listed %v, %v", code, g.Listed, err)
		}
	}
}
