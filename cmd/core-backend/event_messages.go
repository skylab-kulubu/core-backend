package main

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/handlers"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// eventMessagePassesPerTick bounds one round of the worker. A round ends
// earlier when nothing more is due.
const eventMessagePassesPerTick = 20

type eventMessageStore interface {
	eventmessage.Store
	eventmessage.Queue
}

func eventMessagesOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "EVENT_MESSAGES")
}

// eventMessageDelivery needs a configured client, including the transport
// used by the redirect-free message sender. The directory and page links
// are checked when building the delivery source.
func eventMessageDelivery(source eventmessage.DeliverySource, prefs *commpref.Service, page ticket.PageConfig, sky *mail.SkyNotify) (eventmessage.Worker, error) {
	if source == nil || !prefs.Enabled() {
		return eventmessage.Worker{}, errors.New("EVENT_MESSAGES needs a delivery source and communication preferences")
	}
	if sky == nil || sky.URLMissing || sky.Tokens == nil || sky.HTTP == nil || sky.HTTP.Transport == nil {
		return eventmessage.Worker{}, errors.New("EVENT_MESSAGES needs a configured SkyNotify client")
	}
	u, err := url.Parse(sky.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return eventmessage.Worker{}, errors.New("EVENT_MESSAGES needs a valid SKYNOTIFY_URL")
	}
	return eventmessage.Worker{Source: source, Preferences: prefs, Page: page, Send: eventmessage.MailSender(sky)}, nil
}

// startEventMessages returns the API only when the same store's delivery
// worker is configured. With delivery off, only expiry continues. Do not
// construct an address directory reader or sender in that case.
func startEventMessages(ctx context.Context, on bool, store eventMessageStore, az authz.Authorizer, audit ticket.EventAuditor,
	delivery func() (eventmessage.Worker, error), logf func(string, ...any)) (handlers.EventMessages, <-chan struct{}, error) {
	if ctx.Err() != nil || store == nil {
		return nil, nil, eventmessage.ErrWorker
	}
	var api handlers.EventMessages
	var w eventmessage.Worker
	if on {
		if az == nil || audit == nil || delivery == nil {
			return nil, nil, eventmessage.ErrWorker
		}
		var err error
		w, err = delivery()
		if err != nil {
			return nil, nil, err
		}
		if w.Source == nil || w.Preferences == nil || w.Send == nil || w.Page.URL == "" {
			return nil, nil, eventmessage.ErrWorker
		}
		// The routes decide who a message reaches with the worker's own source.
		audience, ok := w.Source.(eventmessage.Audience)
		if !ok {
			return nil, nil, eventmessage.ErrWorker
		}
		api = &eventmessage.Service{Store: store, Authz: az, Audit: audit, Audience: audience}
	}
	w.Queue = store
	w.Enabled = func() bool { return on }
	done := make(chan struct{})
	logf("event messages: %s (EVENT_MESSAGES)", onWord(on))
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			w.Drain(ctx, eventMessagePassesPerTick, func(report eventmessage.Report, err error) {
				recordEventMessages(report, logf)
				if err != nil && ctx.Err() == nil {
					logf("event messages: worker pass failed")
				}
			})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return api, done, nil
}

// Count expired messages and permanent refusals per recipient. Other
// failed rows include withdrawn Events, which are no delivery failure.
func recordEventMessages(r eventmessage.Report, logf func(string, ...any)) {
	r.Claimed = false
	if r == (eventmessage.Report{}) {
		return
	}
	outbox.GaveUp(outbox.EventMessages, outbox.Expired, int(r.Expired))
	outbox.GaveUp(outbox.EventMessages, outbox.Refused, r.Rejected)
	logf("event messages: %d expired, %d accepted, %d refused, %d skipped, %d retried, %d failed",
		r.Expired, r.Accepted, r.Rejected, r.Skipped, map[bool]int{true: 1}[r.Retried], map[bool]int{true: 1}[r.Failed])
}
