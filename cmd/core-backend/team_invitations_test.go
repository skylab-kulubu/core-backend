package main

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// On, core does not start without what sends the mail, nor with a setting it
// cannot read.
func TestTeamInvitationsNeedTheirMail(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env  map[string]string
		sky  *mail.SkyNotify
		want string
	}{
		"no SkyNotify":    {map[string]string{"TEAM_INVITATIONS": "on"}, nil, "TEAM_INVITATIONS"},
		"no template":     {map[string]string{"TEAM_INVITATIONS": "on"}, &mail.SkyNotify{BaseURL: "http://skynotify.invalid"}, "TEAM_INVITATIONS"},
		"a wrong switch":  {map[string]string{"TEAM_INVITATIONS": "evet"}, nil, "TEAM_INVITATIONS"},
		"a wrong waiting": {map[string]string{"TEAM_INVITATION_TTL": "14 days"}, nil, "TEAM_INVITATION_TTL"},
	} {
		deps := teamInvitationsDeps{sky: tc.sky}
		svc, err := startTeamInvitations(t.Context(), func(k string) string { return tc.env[k] }, deps,
			func(string, <-chan struct{}) { t.Errorf("%s: a worker started", name) }, t.Logf)
		if err == nil || svc != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
