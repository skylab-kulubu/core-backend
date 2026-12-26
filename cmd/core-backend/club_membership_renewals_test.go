package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/user"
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

// Whom the renewal mail reaches is the announcements' own answer: an account
// by itself or by an address it verified, nobody for an address an account has
// not verified or two accounts share, and nobody who turned them off.
func TestTheRenewalMailsReaders(t *testing.T) {
	t.Parallel()
	dir, choices := identity.NewMemory(), commpref.NewMemoryStore()
	dir.PutGroup(identity.Group{ID: "g-uyeler", Name: "UYELER", Path: authz.MembersRoot})
	account := func(address string) uuid.UUID {
		id := uuid.New()
		dir.PutUser(identity.Person{ID: id, Email: address})
		return id
	}
	const proven = "2026-10-01T08:00:00Z"
	open, closed, both, everything := account("acik@example.test"), account("kapali@example.test"), account("iki@example.test"), account("hepsi@example.test")
	dir.SetPersonalEmail(open, "acik.kisisel@example.test", proven)
	dir.SetPersonalEmail(closed, "kanitsiz@example.test", "")
	dir.SetPersonalEmail(both, "ortak@example.test", proven)
	dir.SetPersonalEmail(everything, "ortak@example.test", proven)
	on, off, at := true, false, time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	club := commpref.Club(commpref.KindAnnouncement)
	for id, change := range map[uuid.UUID]commpref.Change{
		open:       {Channel: commpref.ChannelEmail, Category: club, Enabled: &on},
		closed:     {Channel: commpref.ChannelEmail, Category: club, Enabled: &off},
		everything: {Channel: commpref.ChannelEmail, Category: commpref.Master(), Enabled: &off},
	} {
		if err := choices.Apply(t.Context(), id, []commpref.Change{change}, commpref.SourceAccountCenter, at); err != nil {
			t.Fatal(err)
		}
	}
	prefs := commpref.NewService(commpref.TestConfig(bytes.Repeat([]byte{7}, 32), "https://api.example.test"), choices, dir, authz.DefaultPrivilegedRoots())
	readers := announcementReaders{commpref.NewRecipients(prefs, dir, dir, user.NewMemoryStore(), commpref.DefaultYTUIdentityProvider)}

	allowed := membership.Reader{Account: open, Allowed: true, TurnedOnAt: at}
	same := func(what string, got, want membership.Reader) {
		t.Helper()
		if got.Allowed != strings.HasPrefix(got.UnsubscribeURL, "https://api.example.test/") {
			t.Errorf("%s: link %q", what, got.UnsubscribeURL)
		}
		got.UnsubscribeURL = ""
		if !got.TurnedOnAt.Equal(want.TurnedOnAt) {
			t.Errorf("%s: turned on at %v, want %v", what, got.TurnedOnAt, want.TurnedOnAt)
		}
		got.TurnedOnAt, want.TurnedOnAt = time.Time{}, time.Time{}
		if got != want {
			t.Errorf("%s: %+v, want %+v", what, got, want)
		}
	}
	addresses := map[string]membership.Reader{
		"acik@example.test":         allowed,
		"acik.kisisel@example.test": allowed,
		"kapali@example.test":       {Account: closed, OptedOut: true},
		"hepsi@example.test":        {Account: everything, OptedOut: true},
		"kanitsiz@example.test":     {Taken: true},
		"ortak@example.test":        {Taken: true},
		"hesapsiz@example.test":     {},
	}
	var asked []string
	for address := range addresses {
		asked = append(asked, address)
	}
	byAddress, err := readers.Addresses(t.Context(), asked)
	if err != nil || len(byAddress) != len(addresses) {
		t.Fatalf("%+v, %v", byAddress, err)
	}
	for address, want := range addresses {
		same(address, byAddress[address], want)
	}
	byAccount, err := readers.Accounts(t.Context(), []uuid.UUID{open, closed, both, everything})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]membership.Reader{
		open: allowed, closed: addresses["kapali@example.test"], everything: addresses["hepsi@example.test"], both: {Account: both, Allowed: true},
	} {
		same(want.Account.String(), byAccount[id], want)
	}
}
