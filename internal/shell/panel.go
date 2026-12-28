package shell

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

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
// in a Leader group, hold one of the core roles that open a page
// (PageRoles), are let in by core to KVKK başvuruları or Harita bölgeleri
// (PageCapabilities), are in a Team whose members edit its Events (GECEKODU), have
// a Team workspace open (TEAM_WORKSPACE pilot or on), or write, approve,
// manage or read News (NEWS_WORKFLOW on). The one page it does not see is
// Kapı: door staff named on one Event are no part of it and open the panel
// from the Event's link (docs/shell.md).
type Panel struct {
	roots      []string
	leaders    []string
	az         authz.Authorizer
	eventTeams []string
	workspace  WorkspaceSource
	news       NewsSource
}

// PageRoles are the core client roles that open a page of the panel by
// themselves (core-frontend src/lib/auth/groups.ts and sidebar-nav): Kısa
// link (every url:* role, matched by URLRolePrefix), Etkinlikler
// (certificate:issue, certificate:revoke), the certificate templates
// (certificate:template:manage, certificate:binding:manage) and
// Kullanıcılar (users:read). The other roles open nothing there alone.
var PageRoles = []string{"certificate:issue", "certificate:revoke", "certificate:template:manage", "certificate:binding:manage", "users:read"}

// URLRolePrefix starts every short link role, each of which opens Kısa link.
const URLRolePrefix = "url:"

// PageCapabilities are the keys of core's capabilities (`can`) the panel
// draws a page from rather than from a Group (core-frontend
// use-navigation-context.ts): KVKK başvuruları (the subject-request:manage
// write), Harita bölgeleri (the media:manage write) and Üyelik (the
// membership:record or membership:manage read, false while CLUB_MEMBERSHIP is
// off). Core decides them as the capabilities do, in the role mode: with
// AUTHZ_ROLE_MODE roles or both their roles let in a person who is in no
// Privileged root, membership:record in every mode. They are
// read through Authorizer.Capabilities, which leaves the both mode's
// disagreement count (/v1/metrics) alone, as GET /v1/users/me/capabilities
// does.
var PageCapabilities = []string{"subjectRequest.manage", "media.delete", "membership.read"}

// NewPanel decides with policy (its Privileged roots, Leader groups and the
// Teams whose members edit their Events) and az (PageCapabilities); a nil az,
// workspace or news is off.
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
	if authz.IsAnyLeader(principal, p.leaders) || opensAPage(principal.Roles) {
		return true, nil
	}
	for _, team := range p.eventTeams {
		if inTeam(principal.Groups, team) {
			return true, nil
		}
	}
	if p.az != nil {
		can := p.az.Capabilities(principal).Can
		for _, key := range PageCapabilities {
			if can[key] {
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

// opensAPage says whether roles hold one of the roles that open a page.
func opensAPage(roles []string) bool {
	for _, role := range roles {
		if strings.HasPrefix(role, URLRolePrefix) || slices.Contains(PageRoles, role) {
			return true
		}
	}
	return false
}

// inTeam says whether one of groups is the Team's Group or under it, as the
// panel reads a member of an Owner team (core-frontend ownerLevels): a
// segment of the path is the Team's code.
func inTeam(groups []string, team string) bool {
	for _, g := range groups {
		if strings.HasSuffix(g, "/"+team) || strings.Contains(g, "/"+team+"/") {
			return true
		}
	}
	return false
}
