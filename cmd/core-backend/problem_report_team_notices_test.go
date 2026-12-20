package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/problemreport"
)

type noLeaders struct{}

func (noLeaders) ProblemReportLeaderIDs(context.Context, string, uuid.UUID) ([]uuid.UUID, error) {
	return nil, nil
}

// No worker, connection or delivery is started here.
func TestPrepareProblemReportTeamNotices(t *testing.T) {
	sky := newSkyNotify("https://auth.example.test", "test", "core", "unused", "https://notify.example.test", time.Second)
	ready := problemreport.TeamNoticePanelPath != ""
	for _, tc := range []struct {
		name, flag, panel string
		store             bool
		leaders           problemreport.TeamLeaders
		on                bool
		log               string
	}{
		{"default", "", "https://admin.example.test", true, noLeaders{}, false, ""},
		{"off", "off", "https://admin.example.test", true, noLeaders{}, false, ""},
		{"reports off", "on", "https://admin.example.test", false, noLeaders{}, false, "PROBLEM_REPORTS is not on"},
		{"no panel origin", "on", "", true, noLeaders{}, false, "OFF"},
		{"no directory", "on", "https://admin.example.test", true, nil, false, "OFF"},
		{"ready", "on", "https://admin.example.test", true, noLeaders{}, ready, map[bool]string{true: "on (app.problem-reported", false: "no problem report page"}[ready]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, err := onOff(func(string) string { return tc.flag }, "PROBLEM_REPORT_TEAM_NOTICES")
			if err != nil {
				t.Fatal(err)
			}
			var store *problemreport.PostgresStore
			if tc.store {
				store = problemreport.NewPostgresStore(&pgxpool.Pool{})
			}
			type existing struct{ mailoutbox.Deliverer }
			answer := &existing{}
			deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindProblemAnswered: answer}
			var logs lines
			prepareProblemReportTeamNotices(on, store, []string{"skyapp"}, tc.leaders, sky, tc.panel, deliverers, logs.logf)
			_, registered := deliverers[mailoutbox.KindProblemReported]
			if registered != tc.on || deliverers[mailoutbox.KindProblemAnswered] != answer || len(deliverers) != 1+map[bool]int{true: 1}[tc.on] {
				t.Fatalf("team notice sender registered %v", registered)
			}
			if tc.log == "" && len(logs.text) != 0 || tc.log != "" && (len(logs.text) != 1 || !strings.Contains(logs.text[0], tc.log)) {
				t.Fatalf("log %q", logs.text)
			}
		})
	}
	if on, err := onOff(func(string) string { return "yes" }, "PROBLEM_REPORT_TEAM_NOTICES"); err == nil || on {
		t.Fatal("invalid setting enabled team notices")
	}
}
