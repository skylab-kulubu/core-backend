package main

import (
	"time"

	"github.com/skylab-kulubu/core-backend/internal/news"
)

// newsMailTimeout bounds one request of a News e-mail: SkyNotify answers only
// once it has read the record and queued every recipient.
const newsMailTimeout = time.Minute

// newsMailOn reads the News e-mails' switches (docs/news-workflow.md,
// "E-mail"). NEWS_MAIL on, a News may ask to be e-mailed; it needs SkyNotify's
// approved News sends open to core first. NEWS_MAIL_SUMMARY on, the sites have
// the News pages a summary is read on at; it goes with SkyNotify's
// SKYNOTIFY_NEWS_READ_MORE=pages.
func newsMailOn(getenv func(string) string) (on, summary bool, err error) {
	if on, err = onOff(getenv, "NEWS_MAIL"); err != nil {
		return false, false, err
	}
	summary, err = onOff(getenv, "NEWS_MAIL_SUMMARY")
	return on, summary, err
}

// prepareNewsMail turns svc's e-mails on, before its workers start. configured
// is whether SkyNotify can be reached at all.
func prepareNewsMail(on, configured bool, svc *news.Service, m news.Mail, logf func(string, ...any)) {
	switch {
	case !on:
		return
	case !svc.Enabled():
		logf("news mail: OFF, %s is off", news.ModeEnv)
		return
	case !svc.PublisherOn():
		logf("news mail: OFF, nothing publishes the News (NEWS_INSCRIBED_URL)")
		return
	case !configured:
		logf("news mail: OFF, SkyNotify is not configured")
		return
	}
	svc.SendMailWith(m)
	logf("news mail: on (summaries: %t)", m.Summary)
}
