package shell

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

type fakeWorkspace struct {
	caps workspace.Capabilities
	err  error
}

func (f fakeWorkspace) CapabilitiesFor(context.Context, authz.Principal) (workspace.Capabilities, error) {
	return f.caps, f.err
}

type fakeNews struct {
	caps news.Capabilities
	err  error
}

func (f fakeNews) CapabilitiesFor(context.Context, authz.Principal) (news.Capabilities, error) {
	return f.caps, f.err
}

// The panel's own rule from the Groups and roles alone, as its sidebar
// draws pages (core-frontend sidebar-nav): Privileged roots anchored, Leader
// groups, any core role, GECEKODU's members who edit its Events.
func TestPanelFromGroupsAndRoles(t *testing.T) {
	t.Parallel()
	policy := authz.DefaultPolicy()
	panel := NewPanel(policy, authz.NewAuthorizer(policy), nil, nil)
	for name, tc := range map[string]struct {
		groups []string
		roles  []string
		want   bool
	}{
		"ADMIN":              {groups: []string{"/ADMIN"}, want: true},
		"YK under UYELER":    {groups: []string{"/UYELER/YK"}, want: true},
		"DK subgroup":        {groups: []string{"/DK/BASKAN"}, want: true},
		"YK of a Team":       {groups: []string{"/UYELER/ARGE/YK"}},
		"Leader":             {groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}, want: true},
		"Coordinator":        {groups: []string{"/UYELER/ARGE/KOORDINATORLER"}, want: true},
		"short links":        {groups: []string{"/UYELER/ARGE/WEBLAB"}, roles: []string{"url:access"}, want: true},
		"certificate issuer": {roles: []string{"certificate:issue"}, want: true},
		"GECEKODU member":    {groups: []string{"/UYELER/ORGANIZASYON/GECEKODU"}, want: true},
		"Team member":        {groups: []string{"/UYELER/ARGE/WEBLAB"}},
		"nobody":             {},
	} {
		got, err := panel.Opens(context.Background(), authz.Principal{ID: uuid.NewString(), Groups: tc.groups, Roles: tc.roles})
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, tc.want)
		}
	}
}

// A Team member has the panel through an open Team workspace or News to
// write; News in pilot opens no page. A failed read with no other rule is
// an error, never "no page".
func TestPanelFromWorkspaceAndNews(t *testing.T) {
	t.Parallel()
	policy := authz.DefaultPolicy()
	member := authz.Principal{ID: uuid.NewString(), Groups: []string{"/UYELER/ARGE/WEBLAB"}}
	open := workspace.Capabilities{Mode: workspace.ModePilot, Teams: []workspace.WorkTeam{{Role: "member"}}}
	writer := news.Capabilities{Mode: news.ModeOn, WritableTeams: []news.WritableTeam{{Basis: news.BasisMember}}}
	down := errors.New("workspace: teams unavailable")
	for name, tc := range map[string]struct {
		ws      WorkspaceSource
		news    NewsSource
		want    bool
		wantErr bool
	}{
		"workspace open":         {ws: fakeWorkspace{caps: open}, want: true},
		"workspace closed":       {ws: fakeWorkspace{caps: workspace.Capabilities{Mode: workspace.ModeOff}}},
		"news writer":            {news: fakeNews{caps: writer}, want: true},
		"news reader of all":     {news: fakeNews{caps: news.Capabilities{Mode: news.ModeOn, CanReadAll: true}}, want: true},
		"news writer, not on":    {news: fakeNews{caps: news.Capabilities{Mode: news.ModeOff, WritableTeams: writer.WritableTeams}}},
		"workspace down":         {ws: fakeWorkspace{err: down}, wantErr: true},
		"workspace down, writer": {ws: fakeWorkspace{err: down}, news: fakeNews{caps: writer}, want: true},
	} {
		got, err := NewPanel(policy, authz.NewAuthorizer(policy), tc.ws, tc.news).Opens(context.Background(), member)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("%s: %v %v, want %v (error %v)", name, got, err, tc.want, tc.wantErr)
		}
	}
}
