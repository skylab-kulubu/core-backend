package main

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// On, core does not start without what sends the mails, nor with a setting it
// cannot read.
func TestAccessRequestsNeedTheirMail(t *testing.T) {
	t.Parallel()
	on := &mail.SkyNotify{BaseURL: "http://skynotify.invalid", AccessRequestTemplateKey: mail.DefaultAccessRequestTemplateKey}
	for name, tc := range map[string]struct {
		env  map[string]string
		sky  *mail.SkyNotify
		want string
	}{
		"no SkyNotify":            {map[string]string{"ACCESS_REQUESTS": "on"}, nil, "SKYNOTIFY_ACCESS_REQUEST_TEMPLATE_KEY"},
		"no template":             {map[string]string{"ACCESS_REQUESTS": "on"}, &mail.SkyNotify{BaseURL: "http://skynotify.invalid"}, "SKYNOTIFY_ACCESS_REQUEST_TEMPLATE_KEY"},
		"a wrong switch":          {map[string]string{"ACCESS_REQUESTS": "evet"}, on, "ACCESS_REQUESTS"},
		"a panel that is no site": {map[string]string{"ACCESS_REQUESTS": "on", "PANEL_URL": "https://panel.test/my-teams"}, on, "PANEL_URL"},
	} {
		config := accessrequest.Config{Store: accessrequest.NewPostgresStore(nil), Mail: accessrequest.MailConfig{Mailer: tc.sky}, Logf: t.Logf}
		svc, err := startAccessRequests(t.Context(), func(k string) string { return tc.env[k] }, config,
			func(string, <-chan struct{}) { t.Errorf("%s: a worker started", name) })
		if err == nil || svc != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
