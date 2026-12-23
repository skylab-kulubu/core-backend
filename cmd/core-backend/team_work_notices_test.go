package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// Each stream has a switch of its own, off when unset: a stream that is off
// has its rows settled unsent, and with none on, or the workspace off, no job
// runs.
func TestPrepareTeamWorkNotices(t *testing.T) {
	sky := newSkyNotify("https://auth.example.test", "test", "core", "unused", "https://notify.example.test", time.Second)
	prefs := commpref.NewService(commpref.Config{}, commpref.NewMemoryStore(), nil, nil)
	for _, tc := range []struct {
		name string
		on   []string
		mode string
		svc  *workspace.Service
		// sends are the kinds that are sent.
		sends []mailoutbox.Kind
		log   string
	}{
		{"default", nil, "on", &workspace.Service{}, nil, ""},
		{"the tasks' own switch", []string{"TEAM_TASK_NOTIFICATION"}, "on", &workspace.Service{}, nil, ""},
		{"workspace off", []string{"TEAM_POLL_NOTIFICATION"}, "off", &workspace.Service{}, nil, "TEAM_WORKSPACE is off"},
		{"no workspace", []string{"TEAM_POLL_NOTIFICATION"}, "on", nil, nil, "OFF"},
		{"meetings", []string{"TEAM_MEETING_NOTIFICATION"}, "on", &workspace.Service{}, []mailoutbox.Kind{mailoutbox.KindTeamMeetingReminder}, "on (TEAM_MEETING_NOTIFICATION)"},
		{"minutes", []string{"TEAM_MINUTES_NOTIFICATION"}, "on", &workspace.Service{}, []mailoutbox.Kind{mailoutbox.KindTeamMinutesPublished}, "on ("},
		{"dues", []string{"TEAM_TASK_DUE_NOTIFICATION"}, "on", &workspace.Service{}, []mailoutbox.Kind{mailoutbox.KindTeamTaskDueSoon, mailoutbox.KindTeamTaskChanged}, "on ("},
		{"polls", []string{"TEAM_POLL_NOTIFICATION"}, "on", &workspace.Service{}, []mailoutbox.Kind{mailoutbox.KindTeamPollOpened, mailoutbox.KindTeamPollClosing}, "on ("},
		{"the leaders'", []string{"TEAM_DIGEST_NOTIFICATION", "TEAM_STATUS_NOTIFICATION"}, "on", &workspace.Service{},
			[]mailoutbox.Kind{mailoutbox.KindTeamWeeklyDigest, mailoutbox.KindTeamStatusReminder}, "on (TEAM_DIGEST_NOTIFICATION, TEAM_STATUS_NOTIFICATION)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, err := teamWorkNotificationsOn(func(name string) string {
				if slices.Contains(tc.on, name) {
					return "on"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			config, err := workspace.ConfigFromEnv(func(name string) string { return map[string]string{workspace.ModeEnv: tc.mode}[name] })
			if err != nil {
				t.Fatal(err)
			}
			deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
			var logs lines
			job := prepareTeamWorkNotices(on, config, workspace.NewPostgresStore(&pgxpool.Pool{}), tc.svc, prefs, sky, deliverers, logs.logf)
			if (job != nil) != (len(tc.sends) > 0) || len(deliverers) != len(mailoutbox.TeamWorkKinds) {
				t.Fatalf("job %v, %d deliverers", job != nil, len(deliverers))
			}
			for kind, d := range deliverers {
				_, settles := d.(noNotices)
				if settles == slices.Contains(tc.sends, kind) {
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
	for _, s := range teamWorkSwitches {
		if _, err := teamWorkNotificationsOn(func(name string) string { return map[string]string{s.name: "yes"}[name] }); err == nil {
			t.Fatalf("%s: an unknown value was read", s.name)
		}
	}
	// A notice's stream says that the notices themselves are off.
	var logs lines
	prepareTeamWorkNotices(workspace.NoticeStreams{Notices: true}, workspace.Config{Mode: workspace.ModeOn}, workspace.NewPostgresStore(&pgxpool.Pool{}),
		&workspace.Service{}, prefs, sky, map[mailoutbox.Kind]mailoutbox.Deliverer{}, logs.logf)
	if len(logs.text) != 2 || !strings.Contains(logs.text[0], "TEAM_NOTICES is off") {
		t.Fatalf("log %q", logs.text)
	}
}
