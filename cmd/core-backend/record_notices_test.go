package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/guestlink"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

func TestRecordNotificationOn(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := recordNotificationOn(func(name string) string { return map[string]string{"RECORD_NOTIFICATION": raw}[name] })
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v", raw, got, err)
		}
	}
	if _, err := recordNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

// Every kind has a sender whether the notices are on or not: off, and
// without SkyNotify or Keycloak, it settles what still waits.
func TestPrepareRecordNotices(t *testing.T) {
	t.Parallel()
	pool, keycloak := &pgxpool.Pool{}, identity.NewMemory()
	for name, tc := range map[string]struct {
		on, sends bool
		sky       *mail.SkyNotify
		roles     identity.EffectiveRoles
		logs      int
	}{
		"off":               {sky: &mail.SkyNotify{}, roles: keycloak},
		"on":                {on: true, sends: true, sky: &mail.SkyNotify{}, roles: keycloak, logs: 1},
		"without SkyNotify": {on: true, roles: keycloak, logs: 1},
		"without Keycloak":  {on: true, sky: &mail.SkyNotify{}, logs: 1},
	} {
		logs := 0
		deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
		stores := recordStores{links: guestlink.NewPostgres(pool), audit: teamaudit.NewPostgres(pool), certificates: certificate.NewPostgresStore(pool), competitors: competitor.NewPostgresStore(pool)}
		on := prepareRecordNotices(tc.on, pool, stores, tc.sky, tc.roles, deliverers, func(string, ...any) { logs++ })
		if on != tc.sends {
			t.Errorf("%s: on = %v", name, on)
		}
		if logs != tc.logs {
			t.Errorf("%s: %d log lines", name, logs)
		}
		for _, kind := range []mailoutbox.Kind{mailoutbox.KindGuestItemsLinked, mailoutbox.KindAppRoleChanged, mailoutbox.KindCertificateRevoked, mailoutbox.KindCompetitionEntryAdded, mailoutbox.KindCompetitionEntryRemoved} {
			d := deliverers[kind]
			if d == nil {
				t.Fatalf("%s: no sender of %s", name, kind)
			}
			if _, settles := d.(noNotices); settles == tc.sends {
				t.Errorf("%s: %s settles unsent: %v", name, kind, settles)
			} else if settles && !errors.Is(d.DeliverMail(t.Context(), uuid.New(), "k"), mailoutbox.ErrNothingToSend) {
				t.Errorf("%s: %s is not settled", name, kind)
			}
		}
	}
}
