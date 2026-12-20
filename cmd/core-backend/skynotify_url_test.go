package main

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// An unset SKYNOTIFY_URL leaves core running with mail off; a set one is used
// as it is.
func TestNewSkyNotifyWithoutURLKeepsCoreRunning(t *testing.T) {
	sky := newSkyNotify("https://auth.example.test", "e-skylab", "core", "secret", "  ", time.Second)
	if sky == nil || !sky.URLMissing || sky.BaseURL != "" {
		t.Fatalf("missing: %+v", sky)
	}
	set := newSkyNotify("https://auth.example.test", "e-skylab", "core", "secret", "http://skynotify:3000/", time.Second)
	if set.URLMissing || set.BaseURL != "http://skynotify:3000" {
		t.Fatalf("set: %+v", set)
	}
}

func TestPrepareProblemReports(t *testing.T) {
	// Construct the gateway as at startup, with no Welcome or certificate
	// template. No worker, connection or delivery is started here.
	ready := func() *mail.SkyNotify {
		return newSkyNotify("https://auth.example.test", "test", "core", "unused", "https://notify.example.test", time.Second)
	}
	missing, incomplete := ready(), ready()
	missing.URLMissing = true
	incomplete.HTTP.Transport = nil
	named := []string{"skyapp"}
	for _, tc := range []struct {
		name, flag     string
		sky            *mail.SkyNotify
		apps           []string
		serve, deliver bool
	}{
		{"default", "", ready(), named, false, false},
		{"off", "off", ready(), named, false, false},
		{"no credentials", "on", nil, named, true, false},
		{"missing URL", "on", missing, named, true, false},
		{"no transport", "on", incomplete, named, true, false},
		{"unnamed app", "on", ready(), []string{"skyapp", "unnamed"}, true, false},
		{"ready", "on", ready(), named, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enabled, err := onOff(func(string) string { return tc.flag }, "PROBLEM_REPORTS")
			if err != nil {
				t.Fatal(err)
			}
			type existing struct{ mailoutbox.Deliverer }
			consent, certificate := &existing{}, &existing{}
			deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{
				mailoutbox.KindConsentConfirmation:      consent,
				mailoutbox.KindCertificateAutoFinalized: certificate,
			}
			var logs lines
			store := prepareProblemReports(enabled, &pgxpool.Pool{}, tc.sky, tc.apps, deliverers, logs.logf)
			if tc.serve {
				want := "problem reports: on (answer delivery off)"
				if tc.deliver {
					want = "problem reports: on (answer delivery on)"
				}
				if tc.name == "unnamed app" {
					want = `problem reports: on (answer delivery OFF, app "unnamed" has no name for its notices (problemreport.appNames))`
				}
				if len(logs.text) != 1 || logs.text[0] != want {
					t.Fatalf("expected only the delivery state %q", want)
				}
			} else if len(logs.text) != 0 {
				t.Fatal("reports are off but a delivery state was logged")
			}
			sender, present := deliverers[mailoutbox.KindProblemAnswered]
			if (store != nil) != tc.serve || present != tc.deliver || (sender != nil) != tc.deliver {
				t.Fatalf("store %v, answer sender registered %v, ready %v", store != nil, present, sender != nil)
			}
			if deliverers[mailoutbox.KindConsentConfirmation] != consent || deliverers[mailoutbox.KindCertificateAutoFinalized] != certificate {
				t.Fatal("changed the existing outbox senders")
			}
		})
	}
	if on, err := onOff(func(string) string { return "true" }, "PROBLEM_REPORTS"); err == nil || on {
		t.Fatal("invalid setting enabled reports")
	}
}
