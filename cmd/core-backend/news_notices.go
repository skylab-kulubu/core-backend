package main

import (
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/coorganizermail"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/core-backend/internal/newsnotice"
)

// newsNotificationOn reads NEWS_NOTIFICATION (docs/news-workflow.md,
// "Notices"): on, the News workflow's notices go through SkyNotify; unset or
// off, they are logged and closed unsent. It needs SkyNotify's news.* types
// seeded first.
func newsNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "NEWS_NOTIFICATION")
}

// prepareNewsNotices lets svc send its notices, before its scheduler starts.
// configured is whether SkyNotify can be reached at all.
func prepareNewsNotices(on, configured bool, svc *news.Service, sender *newsnotice.Sender, logf func(string, ...any)) {
	switch {
	case !on:
		return
	case !svc.Enabled():
		logf("news notices: OFF, %s is off", news.ModeEnv)
		return
	case !configured:
		logf("news notices: OFF, SkyNotify is not configured")
		return
	}
	sender.PanelURL = strings.TrimSpace(sender.PanelURL)
	if err := coorganizermail.CheckPanelURL(sender.PanelURL); err != nil {
		logf("news notices: without links, %v", err)
		sender.PanelURL = ""
	}
	svc.SendNoticesWith(sender)
	logf("news notices: on (%d types)", len(news.NoticeTemplates))
}
