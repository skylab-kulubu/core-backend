package main

import (
	"context"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/coorganizermail"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
)

// startAccessRequests reads ACCESS_REQUESTS and the addresses the mails link,
// and starts the mail worker and the job that ends the requests whose day has
// passed (docs/access-requests.md). The job runs also with the switch off: a
// justification does not outlive its request.
func startAccessRequests(ctx context.Context, getenv func(string) string, config accessrequest.Config, worker func(string, <-chan struct{})) (*accessrequest.Service, error) {
	var err error
	if config.Enabled, err = accessrequest.EnabledFromEnv(getenv); err != nil {
		return nil, err
	}
	if config.Mail.PanelURL = strings.TrimRight(strings.TrimSpace(getenv("PANEL_URL")), "/"); config.Enabled {
		if err := coorganizermail.CheckPanelURL(config.Mail.PanelURL); err != nil {
			return nil, err
		}
	}
	if config.Mail.AccountCenterURL, err = teaminvite.AccountCenterURL(getenv); err != nil {
		return nil, err
	}
	svc, err := accessrequest.NewService(config)
	if err != nil {
		return nil, err
	}
	worker("access request expiry", svc.Maintain(ctx, accessrequest.ExpiryInterval))
	worker("access request mail", svc.Work(ctx))
	config.Logf("access requests: %s (%s)", map[bool]string{false: "off", true: "on"}[config.Enabled], accessrequest.ModeEnv)
	return svc, nil
}
