package shell

import (
	"context"
	"errors"
	"sort"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// WorkspaceSource answers a person's Team workspaces
// (workspace.Service.CapabilitiesFor).
type WorkspaceSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (workspace.Capabilities, error)
}

// NewsSource answers what a person does with News
// (news.Service.CapabilitiesFor).
type NewsSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (news.Capabilities, error)
}

// Panel is the admin panel's rule (core-frontend's sidebar, every page it may
// draw): a person has a page when they are in a Privileged root or under one,
// in a Leader group, hold any of core's client roles, edit the Events of a
// Team whose members edit them (GECEKODU), have a Team workspace open
// (TEAM_WORKSPACE pilot or on), or write, approve, manage or read News
// (NEWS_WORKFLOW on). The one page it does not see is Kapı: door staff named
// on one Event are no part of it and open the panel from the Event's link
// (docs/shell.md).
type Panel struct {
	roots      []string
	leaders    []string
	az         authz.Authorizer
	eventTeams []string
	workspace  WorkspaceSource
	news       NewsSource
}

// NewPanel decides with policy (its Privileged roots, Leader groups and the
// Teams whose members edit their Events) and az, which decides those Events;
// a nil workspace or news is off.
func NewPanel(policy authz.Policy, az authz.Authorizer, ws WorkspaceSource, newsSource NewsSource) *Panel {
	p := &Panel{roots: policy.PrivilegedRoots, leaders: policy.LeaderSubgroups, az: az, workspace: ws, news: newsSource}
	for team := range policy.EventPermissions {
		if team != "_default" && policy.MembersUpdate(team) {
			p.eventTeams = append(p.eventTeams, team)
		}
	}
	sort.Strings(p.eventTeams)
	return p
}

// Opens says whether p has a page in the panel. The rules that need no read
// come first; a workspace or News read that fails, with no other rule
// letting the person in, is an error.
func (p *Panel) Opens(ctx context.Context, principal authz.Principal) (bool, error) {
	for _, group := range principal.Groups {
		if authz.PrivilegedRoot(p.roots, group) != "" {
			return true, nil
		}
	}
	if authz.IsAnyLeader(principal, p.leaders) || len(principal.Roles) > 0 {
		return true, nil
	}
	if p.az != nil {
		for _, team := range p.eventTeams {
			if p.az.Allow(principal, authz.Resource{Type: authz.TypeEvent, OwnerTeam: team}, authz.Update) {
				return true, nil
			}
		}
	}
	var failures []error
	if p.workspace != nil {
		caps, err := p.workspace.CapabilitiesFor(ctx, principal)
		if len(caps.Teams) > 0 {
			return true, nil
		}
		failures = append(failures, err)
	}
	if p.news != nil {
		caps, err := p.news.CapabilitiesFor(ctx, principal)
		if caps.Mode == news.ModeOn && (len(caps.WritableTeams) > 0 || caps.CanApprove || caps.CanManage || caps.CanReadAll) {
			return true, nil
		}
		failures = append(failures, err)
	}
	return false, errors.Join(failures...)
}
