package main

import (
	"context"

	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
)

// startAccessRequests reads ACCESS_REQUESTS and starts the job that ends the
// requests whose day has passed (docs/access-requests.md). It runs also with
// the switch off: a justification does not outlive its request.
func startAccessRequests(ctx context.Context, getenv func(string) string, config accessrequest.Config, worker func(string, <-chan struct{})) (*accessrequest.Service, error) {
	var err error
	if config.Enabled, err = accessrequest.EnabledFromEnv(getenv); err != nil {
		return nil, err
	}
	svc, err := accessrequest.NewService(config)
	if err != nil {
		return nil, err
	}
	worker("access request expiry", svc.Maintain(ctx, accessrequest.ExpiryInterval))
	config.Logf("access requests: %s (%s)", map[bool]string{false: "off", true: "on"}[config.Enabled], accessrequest.ModeEnv)
	return svc, nil
}
