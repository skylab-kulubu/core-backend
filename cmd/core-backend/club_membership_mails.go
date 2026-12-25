package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// clubMembershipMailsOn reads CLUB_MEMBERSHIP_NOTIFICATION
// (docs/club-membership.md "Mails"): on, a person is told that their yearly
// membership was recorded or cancelled; unset or off, or while the
// memberships themselves are off (CLUB_MEMBERSHIP), they are not. It needs
// SkyNotify's types seeded first.
func clubMembershipMailsOn(getenv func(string) string) (bool, error) {
	memberships, err := membership.EnabledFromEnv(getenv)
	if err != nil {
		return false, err
	}
	mails, err := onOff(getenv, "CLUB_MEMBERSHIP_NOTIFICATION")
	return memberships && mails, err
}

// prepareClubMembershipMails registers the senders of the mails and lets a
// record and its cancellation queue them. Off, nothing is queued and what
// still waits is settled unsent. register is the page where a person opens an
// account. It reports whether they are on.
func prepareClubMembershipMails(on bool, pool *pgxpool.Pool, store *membership.PostgresStore, sky *mail.SkyNotify, register string,
	addresses membership.Addresses, deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) bool {
	var sender membership.Mailer
	if sky != nil {
		sender = sky
	}
	mails, err := membership.NewMails(pool, sender, register, addresses)
	if on && err != nil {
		logf("club membership mails: OFF, %v", err)
	}
	on = on && err == nil
	for kind, deliverer := range mails.Deliverers() {
		if !on {
			deliverer = noNotices{}
		}
		deliverers[kind] = deliverer
	}
	store.NotifyMembers(on)
	if on {
		logf("club membership mails: on (CLUB_MEMBERSHIP_NOTIFICATION)")
	}
	return on
}
