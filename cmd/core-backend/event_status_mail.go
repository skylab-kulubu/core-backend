package main

import (
	"context"

	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/eventstatusmail"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// eventStatusNotificationOn reads EVENT_STATUS_NOTIFICATION
// (docs/event-cancel.md): unset or off is off, on is on.
func eventStatusNotificationOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "EVENT_STATUS_NOTIFICATION")
}

// startEventStatusMail starts the worker that sends the Event status mails
// (docs/event-cancel.md) until ctx is cancelled, and answers a
// channel that closes once it has stopped. Without SkyNotify it is off; the
// cancellation still queues its mail, sent once SkyNotify is configured. A
// mail whose template key is empty is done with unsent.
//
// notify (EVENT_STATUS_NOTIFICATION=on) sends a member's mail as a
// Notification of the template's type, so it lands in their inbox too; it
// waits for SkyNotify's type.
func startEventStatusMail(ctx context.Context, notify bool, events *event.PostgresStore, tickets ticket.Store, users user.Store, sky *mail.SkyNotify, logf func(string, ...any)) <-chan struct{} {
	off := make(chan struct{})
	close(off)
	if sky == nil {
		logf("event status mail: off (SkyNotify is not configured)")
		return off
	}
	sky.EventStatusNotification = notify
	svc, err := eventstatusmail.NewService(eventstatusmail.Config{Queue: events, Events: events, Tickets: tickets, Users: users, Mail: sky})
	if err != nil {
		logf("event status mail: OFF, %v", err)
		return off
	}
	keyOr := func(kind mail.EventStatusKind) string {
		if key := sky.EventStatusTemplateKey(kind); key != "" {
			return key
		}
		return "off"
	}
	members := "by address"
	if notify {
		members = "as a Notification"
	}
	logf("event status mail: on (cancelled %s; reinstated %s; a member's %s)", keyOr(mail.EventStatusCancelled), keyOr(mail.EventStatusReinstated), members)
	return svc.Run(ctx, logf)
}
