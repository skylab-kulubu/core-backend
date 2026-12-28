package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/securitynotice"
)

// securityNotificationOn reads SECURITY_NOTIFICATION
// (docs/account-security-notices.md): on, a person is told when their
// password, a passkey, an authenticator app or an e-mail address changes;
// unset or off, nobody is.
func securityNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "SECURITY_NOTIFICATION")
}

// prepareSecurityNotices answers the account security notices, nil without
// Keycloak or SkyNotify, and whether changes are told. Off, the notices
// already queued are still sent (registerSecurityNotices): only new ones
// stop.
func prepareSecurityNotices(on bool, pool *pgxpool.Pool, directory securitynotice.Directory, sky *mail.SkyNotify, logf func(string, ...any)) (*securitynotice.Notices, bool) {
	notices, err := securitynotice.New(pool, directory, sky, on, logf)
	switch {
	case err != nil && on:
		logf("account security notices: OFF, %v", err)
	case err == nil:
		logf("account security notices: %s (SECURITY_NOTIFICATION)", onOffWord(on))
	}
	return notices, on && err == nil
}

// registerSecurityNotices makes notices the sender of the queue's security
// notices. Register before NewWorker copies the senders.
func registerSecurityNotices(notices *securitynotice.Notices, deliverers map[mailoutbox.Kind]mailoutbox.Deliverer) {
	if notices != nil {
		deliverers[mailoutbox.KindSecurityNotice] = notices
	}
}
