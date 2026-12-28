package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// recordNotificationOn reads RECORD_NOTIFICATION (docs/record-notices.md):
// on, a person is told what others did to their own records; unset or off,
// they are not. It needs SkyNotify's types seeded first.
func recordNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "RECORD_NOTIFICATION")
}

// recordStores are the stores whose writes queue the notices.
type recordStores struct {
	links        *guestlink.Postgres
	audit        *teamaudit.Postgres
	certificates *certificate.PostgresStore
	competitors  *competitor.PostgresStore
}

func (s recordStores) notify(on bool) {
	s.links.NotifyLinks(on)
	s.audit.NotifyAppRoles(on)
	s.certificates.NotifyRevocations(on)
	s.competitors.NotifyEntries(on)
}

// prepareRecordNotices registers the senders of the record notices and lets
// the writes queue them. Off, nothing is queued and what still waits is
// settled unsent. It reports whether they are on.
func prepareRecordNotices(on bool, pool *pgxpool.Pool, stores recordStores, sky *mail.SkyNotify, roles identity.EffectiveRoles,
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) bool {
	var sender recordnotice.Mailer
	if sky != nil {
		sender = sky
	}
	notices, err := recordnotice.New(pool, sender, roles)
	if on && err != nil {
		logf("record notices: OFF, %v", err)
	}
	on = on && err == nil
	for kind, deliverer := range notices.Deliverers() {
		if !on {
			deliverer = noNotices{}
		}
		deliverers[kind] = deliverer
	}
	stores.notify(on)
	if on {
		logf("record notices: on (RECORD_NOTIFICATION)")
	}
	return on
}
