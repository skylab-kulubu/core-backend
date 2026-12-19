package event_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

func TestEventMessageViewerAndTeamDecisions(t *testing.T) {
	id := uuid.New()
	owner := "/UYELER/ARGE/WEBLAB/LIDERLER"
	ev := event.Event{ID: uuid.New(), Status: event.StatusPublished, OwnerTeam: "WEBLAB", DoorStaffIDs: []uuid.UUID{id}}
	for _, mode := range []authz.RoleMode{authz.RoleModeGroups, authz.RoleModeBoth, authz.RoleModeRoles} {
		for _, on := range []bool{false, true} {
			policy := authz.DefaultPolicy()
			policy.RoleMode, policy.EventMessages = mode, on
			az := authz.NewAuthorizer(policy)
			svc := event.NewService(event.NewMemoryStore(), az)
			for _, tc := range []struct {
				name             string
				groups, roles    []string
				service, allowed bool
			}{
				{"leader", []string{owner}, nil, false, true},
				{"service", []string{owner}, authz.PermissionRoles(), true, false},
				{"door", nil, nil, false, false},
				{"member", []string{"/UYELER/ARGE/WEBLAB"}, nil, false, false},
				{"DK editor", []string{owner, "/UYELER/DK"}, authz.PermissionRoles(), false, false},
				{"DK without roles", []string{owner, "/UYELER/DK"}, nil, false, false},
				{"YK", []string{"/UYELER/YK"}, authz.PermissionRoles(), false, true},
				{"read role and leader", []string{owner}, []string{authz.RoleGlobalRead}, false, mode == authz.RoleModeGroups},
			} {
				p := authz.Principal{ID: id.String(), Groups: tc.groups, Roles: tc.roles, ServiceAccount: tc.service}
				c := az.Capabilities(p)
				scope := c.OtherTeams.Can
				for _, team := range c.Teams {
					if team.Team == ev.OwnerTeam {
						scope = team.Can
					}
				}
				can, ok := scope["event.message"]
				view := svc.ProjectFor(&p, ev).Viewer.Can["event.message"]
				if !ok || can != (on && tc.allowed) || view != can {
					t.Errorf("%s on=%t %s team=%t viewer=%t", mode, on, tc.name, can, view)
				}
			}
			co := ev
			co.CoOrganizerIDs = []uuid.UUID{id}
			p := authz.Principal{ID: id.String()}
			if svc.ProjectFor(&p, co).Viewer.Can["event.message"] != on {
				t.Fatal("personal co-organizer")
			}
			now := time.Now()
			co.ArchivedAt = &now
			if svc.ProjectFor(&p, co).Viewer.Can["event.message"] {
				t.Fatal("archived Event")
			}
		}
	}
}
