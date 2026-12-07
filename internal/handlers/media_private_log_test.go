package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// Without a logf of its own (production), private Media's lines carry the
// request's id. Not parallel: it installs the process-wide logger.
func TestPrivateMediaLinesCarryTheRequestsID(t *testing.T) {
	var captured bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	obslog.Install(obs.NewLogHandler(&captured, obs.LogOptions{Service: "core-backend"}))
	defer func() { log.SetOutput(previous); log.SetFlags(flags) }()

	privateLogf(obs.WithRequestID(context.Background(), "req-7"), nil)("private media: %s", "unavailable")

	var line map[string]any
	if err := json.Unmarshal(captured.Bytes(), &line); err != nil {
		t.Fatalf("%q: %v", captured.String(), err)
	}
	if line["request_id"] != "req-7" || line["msg"] != "private media: unavailable" {
		t.Errorf("line = %v", line)
	}

	var own []string
	privateLogf(context.Background(), func(format string, args ...any) { own = append(own, format) })("x")
	if len(own) != 1 {
		t.Errorf("a logf of the handler's own is not used: %v", own)
	}
}
