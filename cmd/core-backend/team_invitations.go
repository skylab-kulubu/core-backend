package main

import (
	"context"
	"crypto/ecdsa"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// teamInvitationsDeps are what the team invitations read and write
// (docs/team-invitations.md).
type teamInvitationsDeps struct {
	pool        *pgxpool.Pool
	dir         identity.Directory
	users       user.Store
	accounts    identity.AccountDirectory
	memberships identity.Service
	sky         *mail.SkyNotify
	rules       teaminvite.Rules
	ytuProvider string
	// passKey is the SkyPass signing key the decline links' secret is
	// derived from, as the door QR's is (doorQRGate).
	passKey *ecdsa.PrivateKey
}

// startTeamInvitations reads TEAM_INVITATIONS and its settings and starts
// the mail worker until ctx is cancelled. The job that ends the invitations
// whose day has passed always runs: an address does not outlive its
// invitation because the switch went off.
func startTeamInvitations(ctx context.Context, getenv func(string) string, deps teamInvitationsDeps, worker func(string, <-chan struct{}), logf func(string, ...any)) (*teaminvite.Service, error) {
	settings, err := teaminvite.SettingsFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	var declineKey []byte
	if deps.passKey != nil {
		declineKey = teaminvite.DeriveDeclineKey(deps.passKey.D.FillBytes(make([]byte, 32)))
	}
	svc, err := teaminvite.NewService(teaminvite.Config{
		Settings: settings, Rules: deps.rules, Store: teaminvite.NewPostgresStore(deps.pool), Memberships: deps.memberships,
		Groups: deps.dir, People: teammail.DirectoryPeople{Directory: deps.dir, Accounts: deps.users}, Accounts: deps.users, Directory: deps.accounts, YTUProvider: deps.ytuProvider,
		Mail: deps.sky, Logf: logf, DeclineKey: declineKey,
	})
	if err != nil {
		return nil, err
	}
	worker("team invitation expiry", svc.Maintain(ctx, teaminvite.ExpiryInterval))
	worker("team invitation mail", svc.Work(ctx))
	if svc.Enabled() {
		logf("team invitations: on (%s), %s each; mail %s", teaminvite.ModeEnv, settings.TTL, deps.sky.TeamInvitationTemplateKey)
	} else {
		logf("team invitations: off (%s)", teaminvite.ModeEnv)
	}
	return svc, nil
}
