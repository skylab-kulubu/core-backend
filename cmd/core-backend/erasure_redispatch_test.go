package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestErasureRedispatchExitCodes(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	for name, tc := range map[string]struct {
		err  error
		code int
	}{
		"asked for":          {nil, 0},
		"no such request":    {user.ErrNotFound, 3},
		"waits on no reply":  {user.ErrOperatorStepRefused, 3},
		"the database fails": {errors.New("connection refused"), 1},
	} {
		var out, errOut bytes.Buffer
		code := erasureRedispatchCommand(context.Background(), &out, &errOut, time.Now(), id, func(_ context.Context, got uuid.UUID, _ time.Time) error {
			if got != id {
				t.Fatalf("%s: request %s", name, got)
			}
			return tc.err
		})
		if code != tc.code || (code == 0) != strings.Contains(out.String(), id.String()) {
			t.Fatalf("%s: exit %d, out %q, err %q", name, code, out.String(), errOut.String())
		}
	}
	var out, errOut bytes.Buffer
	for _, args := range [][]string{{}, {"--request", "not-an-id"}, {"--request", id.String(), "more"}, {"--request", id.String()}} {
		if code := runErasureRedispatch(args, func(string) string { return "" }, &out, &errOut); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
}

// A service asked with the event needs the broker both ways: without it core
// does not start, rather than leave a step waiting for a reply that was never
// asked for.
func TestErasureEventsNeedTheBroker(t *testing.T) {
	t.Parallel()
	asked := erasure.Config{Transports: erasure.Transports{user.DeletionStepEraseSkyMail: erasure.TransportBoth}}
	back := erasure.Config{Transports: erasure.Transports{user.DeletionStepEraseSkyMail: erasure.TransportHTTP}}
	on := eventsSettings{Enabled: true, Publish: true}
	for name, tc := range map[string]struct {
		worker bool
		config erasure.Config
		broker eventsSettings
		reads  bool
		fails  bool
	}{
		"unset":                       {worker: true, broker: on},
		"worker off":                  {config: asked, broker: eventsSettings{}},
		"events":                      {worker: true, config: asked, broker: on, reads: true},
		"events without the broker":   {worker: true, config: asked, fails: true},
		"events without publishing":   {worker: true, config: asked, broker: eventsSettings{Enabled: true}, fails: true},
		"every service back on HTTP":  {worker: true, config: back, broker: on, reads: true},
		"back on HTTP, no publishing": {worker: true, config: back, broker: eventsSettings{Enabled: true}, reads: true},
	} {
		replies, err := erasureRepliesFor(tc.worker, tc.config, tc.broker)
		if (err != nil) != tc.fails || (replies != nil) != tc.reads {
			t.Fatalf("%s: reads %v, err %v", name, replies != nil, err)
		}
	}
}
