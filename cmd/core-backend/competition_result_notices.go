package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/recordnotice"
)

// competitionResultNotificationOn reads COMPETITION_RESULT_NOTIFICATION
// (docs/competitions.md "Telling the competitors"): on, the people in a
// Competition are told once that its result was published; unset or off, they
// are not. It needs SkyNotify's type seeded first.
func competitionResultNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "COMPETITION_RESULT_NOTIFICATION")
}

// publicResultsSite is the root of the club's site, where the public result
// pages are (NEWS_SURFACE_ROOTS moves it), "" while PUBLIC_COMPETITIONS is off.
func publicResultsSite(on bool, surfaces news.Surfaces) string {
	if !on {
		return ""
	}
	site, _ := surfaces.Get("ana-site")
	return site.URL
}

// prepareCompetitionResultNotices registers the sender of the notices and
// lets a publication queue them. Off, nothing is queued and what still waits
// is settled unsent. site is NewResults'. It reports whether they are on.
func prepareCompetitionResultNotices(on bool, pool *pgxpool.Pool, store *competition.PostgresStore, sky *mail.SkyNotify, site string,
	deliverers map[mailoutbox.Kind]mailoutbox.Deliverer, logf func(string, ...any)) bool {
	var sender recordnotice.Mailer
	if sky != nil {
		sender = sky
	}
	results, err := recordnotice.NewResults(pool, sender, site)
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
