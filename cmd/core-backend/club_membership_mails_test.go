package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

func TestClubMembershipMailsOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		memberships, mails string
		want, fails        bool
	}{
		{},
		{memberships: "on"},
		{mails: "on"},
		{memberships: "off", mails: "on"},
		{memberships: "on", mails: "off"},
		{memberships: "on", mails: "on", want: true},
		{memberships: "on", mails: "true", fails: true},
		{memberships: "true", mails: "on", fails: true},
	} {
		got, err := clubMembershipMailsOn(func(name string) string {
			return map[string]string{"CLUB_MEMBERSHIP": tc.memberships, "CLUB_MEMBERSHIP_NOTIFICATION": tc.mails}[name]
		})
		if (err != nil) != tc.fails || err == nil && got != tc.want {
			t.Errorf("%+v: %v, %v", tc, got, err)
		}
	}
}

// Both kinds have a sender whether the mails are on or not: off, and without
// SkyNotify, it settles what still waits.
func TestPrepareClubMembershipMails(t *testing.T) {
	t.Parallel()
	pool := &pgxpool.Pool{}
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
		deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
		on := prepareClubMembershipMails(tc.on, pool, membership.NewPostgresStore(pool, nil), tc.sky, "https://my.example.test", verifiedAddresses{}, deliverers, func(string, ...any) { logs++ })
		if on != tc.sends || logs != tc.logs {
			t.Errorf("%s: on = %v, %d log lines", name, on, logs)
		}
		for _, kind := range []mailoutbox.Kind{mailoutbox.KindClubMembershipRecorded, mailoutbox.KindClubMembershipCancelled} {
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
