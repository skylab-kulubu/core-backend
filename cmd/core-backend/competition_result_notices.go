package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
)

// competitionResultNotificationOn reads COMPETITION_RESULT_NOTIFICATION
// (docs/competitions.md "Telling the competitors"): on, the people in a
// Competition are told once that its result was published; unset or off, they
// are not. It needs SkyNotify's type seeded first.
func competitionResultNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "COMPETITION_RESULT_NOTIFICATION")
}

// prepareCompetitionResultNotices registers the sender of the notices and
// lets a publication queue them. Off, nothing is queued and what still waits
// is settled unsent. It reports whether they are on.
func prepareCompetitionResultNotices(on bool, pool *pgxpool.Pool, store *competition.PostgresStore, sky *mail.SkyNotify,
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) bool {
	var sender recordnotice.Mailer
	if sky != nil {
		sender = sky
	}
	results, err := recordnotice.NewResults(pool, sender)
	if on && err != nil {
		logf("competition result notices: OFF, %v", err)
	}
	on = on && err == nil
	deliverers[mailoutbox.KindCompetitionResultPublished] = noNotices{}
	if on {
		deliverers[mailoutbox.KindCompetitionResultPublished] = results
		logf("competition result notices: on (COMPETITION_RESULT_NOTIFICATION)")
	}
	store.NotifyResults(on)
	return on
}
