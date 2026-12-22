package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// Off, or with the team workspace off, the rows left are settled unsent and
// nothing else is registered. No worker, connection or delivery is started.
func TestPrepareTeamTaskNotices(t *testing.T) {
	sky := newSkyNotify("https://auth.example.test", "test", "core", "unused", "https://notify.example.test", time.Second)
	prefs := commpref.NewService(commpref.Config{}, commpref.NewMemoryStore(), nil, nil)
	for _, tc := range []struct {
		name, flag, mode string
		svc              *workspace.Service
		on               bool
		log              string
	}{
		{"default", "", "on", &workspace.Service{}, false, ""},
		{"off", "off", "on", &workspace.Service{}, false, ""},
		{"workspace off", "on", "off", &workspace.Service{}, false, "TEAM_WORKSPACE is off"},
		{"no workspace", "on", "on", nil, false, "OFF"},
		{"ready", "on", "on", &workspace.Service{}, true, "on (team.task.assigned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, err := teamTaskNotificationOn(func(string) string { return tc.flag })
			if err != nil {
				t.Fatal(err)
			}
			config, err := workspace.ConfigFromEnv(func(name string) string { return map[string]string{workspace.ModeEnv: tc.mode}[name] })
			if err != nil {
				t.Fatal(err)
			}
			deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
			var logs lines
			prepareTeamTaskNotices(on, config, workspace.NewPostgresStore(&pgxpool.Pool{}), tc.svc, prefs, sky, deliverers, logs.logf)
			if len(deliverers) != 2 {
				t.Fatalf("%d deliverers", len(deliverers))
			}
			for kind, d := range deliverers {
				_, settles := d.(noTaskNotices)
				if settles == tc.on {
					t.Fatalf("%s: settles %v", kind, settles)
				}
				if settles && !errors.Is(d.DeliverMail(t.Context(), uuid.New(), "k"), mailoutbox.ErrNothingToSend) {
					t.Fatalf("%s left waiting", kind)
				}
			}
			if tc.log == "" && len(logs.text) != 0 || tc.log != "" && (len(logs.text) != 1 || !strings.Contains(logs.text[0], tc.log)) {
				t.Fatalf("log %q", logs.text)
			}
		})
	}
	if _, err := teamTaskNotificationOn(func(string) string { return "yes" }); err == nil {
		t.Fatal("an unknown value was read")
	}
}
