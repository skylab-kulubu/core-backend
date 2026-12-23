package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// accessReviewsDeps are what the access reviews read and write
// (docs/access-reviews.md).
type accessReviewsDeps struct {
	pool    *pgxpool.Pool
	dir     identity.Directory
	seasons season.Store
	users   user.Store
	teams   *identity.TeamDelegation
	audit   *teamaudit.Postgres
	az      authz.Authorizer
	rules   accessreview.Rules
	apps    []authz.App
}

// startAccessReviews reads ACCESS_REVIEWS_MODE and starts the job until ctx
// is cancelled (none while off). The service always exists: off, it serves
// no route and its metrics say off.
func startAccessReviews(ctx context.Context, getenv func(string) string, deps accessReviewsDeps, worker func(string, <-chan struct{}), logf func(string, ...any)) (*accessreview.Service, error) {
	mode, err := accessreview.ModeFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	reviews, err := accessreview.NewService(accessreview.Config{
		Mode: mode, Rules: deps.rules, Apps: deps.apps,
		Store: accessreview.NewPostgresStore(deps.pool), Directory: deps.dir, Seasons: deps.seasons, Accounts: deps.users,
		Teams: deps.teams, Rosters: teammail.DirectoryRosters{Directory: deps.dir}, History: deps.audit, Authz: deps.az, Logf: logf,
	})
	if err != nil {
		return nil, err
	}
	worker("access reviews", reviews.Maintain(ctx, accessreview.CheckInterval))
	switch mode {
	case accessreview.ModeOff:
		logf("access reviews: off (%s is not dry-run or apply)", accessreview.ModeEnv)
	case accessreview.ModeApply:
		logf("access reviews: apply (%s); WARN this version sends no mail and takes nobody out: a closed review's answers wait in closing", accessreview.ModeEnv)
	default:
		logf("access reviews: %s (%s)", mode, accessreview.ModeEnv)
	}
	return reviews, nil
}
