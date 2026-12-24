package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

func TestCompetitionResultNotificationOn(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := competitionResultNotificationOn(func(name string) string {
			return map[string]string{"COMPETITION_RESULT_NOTIFICATION": raw}[name]
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v", raw, got, err)
		}
	}
	if _, err := competitionResultNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

// Off, and without SkyNotify, what still waits is settled unsent.
func TestPrepareCompetitionResultNotices(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		on, sends bool
		sky       *mail.SkyNotify
		logs      int
	}{
		"off":               {sky: &mail.SkyNotify{}},
		"on":                {on: true, sends: true, sky: &mail.SkyNotify{}, logs: 1},
		"without SkyNotify": {on: true, logs: 1},
	} {
		logs := 0
		pool := &pgxpool.Pool{}
		deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
		on := prepareCompetitionResultNotices(tc.on, pool, competition.NewPostgresStore(pool), tc.sky, "", deliverers, func(string, ...any) { logs++ })
		if on != tc.sends || logs != tc.logs {
			t.Errorf("%s: on = %v, %d log lines", name, on, logs)
		}
		d := deliverers[mailoutbox.KindCompetitionResultPublished]
		if d == nil {
			t.Fatalf("%s: no sender", name)
		}
		if _, settles := d.(noNotices); settles == tc.sends {
			t.Errorf("%s: settles unsent: %v", name, settles)
		} else if settles && !errors.Is(d.DeliverMail(t.Context(), uuid.New(), "k"), mailoutbox.ErrNothingToSend) {
			t.Errorf("%s: not settled", name)
		}
	}
}

// The club's site is the register's, moved as the News pages are, and none
// while the public pages are off.
func TestPublicResultsSite(t *testing.T) {
	t.Parallel()
	surfaces, err := news.LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	if got := publicResultsSite(true, surfaces); got != "https://yildizskylab.com" {
		t.Errorf("on: %q", got)
	}
	if got := publicResultsSite(false, surfaces); got != "" {
		t.Errorf("off: %q", got)
	}
	if surfaces, err = surfaces.WithRoots("ana-site=https://sandbox.example.test"); err != nil {
		t.Fatal(err)
	}
	if got := publicResultsSite(true, surfaces); got != "https://sandbox.example.test" {
		t.Errorf("moved: %q", got)
	}
}
