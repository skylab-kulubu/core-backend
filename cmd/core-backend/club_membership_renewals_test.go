package main

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

func TestClubMembershipRenewalsOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		memberships, renewals string
		want, fails           bool
	}{
		{},
		{memberships: "on"},
		{renewals: "on"},
		{memberships: "on", renewals: "off"},
		{memberships: "on", renewals: "on", want: true},
		{memberships: "on", renewals: "true", fails: true},
		{memberships: "true", renewals: "on", fails: true},
	} {
		got, err := clubMembershipRenewalsOn(func(name string) string {
			return map[string]string{"CLUB_MEMBERSHIP": tc.memberships, "CLUB_MEMBERSHIP_RENEWAL_MAIL": tc.renewals}[name]
		})
		if (err != nil) != tc.fails || err == nil && got != tc.want {
			t.Errorf("%+v: %v, %v", tc, got, err)
		}
	}
}

// Off, or on without what it needs, no route is served and what still waits
// is settled unsent.
func TestPrepareClubMembershipRenewals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		on   bool
		sky  *mail.SkyNotify
		logs int
	}{
		"off":                     {sky: &mail.SkyNotify{}},
		"without SkyNotify":       {on: true, logs: 1},
		"without the preferences": {on: true, sky: &mail.SkyNotify{}, logs: 1},
	} {
		logs := 0
		deliverers := map[mailoutbox.Kind]mailoutbox.Deliverer{}
		served := prepareClubMembershipRenewals(tc.on, membership.NewPostgresStore(nil, nil), nil, nil, nil, tc.sky, deliverers, func(string, ...any) { logs++ })
		if served != nil || logs != tc.logs {
			t.Errorf("%s: serves %v, %d log lines", name, served, logs)
		}
		d := deliverers[mailoutbox.KindClubMembershipRenewal]
		if d == nil || !errors.Is(d.DeliverMail(t.Context(), uuid.New(), "k"), mailoutbox.ErrNothingToSend) {
			t.Errorf("%s: what waits is not settled", name)
		}
	}
}
