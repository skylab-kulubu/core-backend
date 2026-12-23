package ticketpage_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/skypass"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticketpage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
)

func (f *fixture) withAuthz() *fixture {
	// Groups and roles both count, as while core moves from one to the other.
	policy := authz.DefaultPolicy()
	policy.RoleMode = authz.RoleModeBoth
	f.svc.Authz = authz.NewAuthorizer(policy)
	return f
}

// The preview is the Event's own PDF with a sample holder, code and QR, and
// nobody's Ticket in it. It writes no Ticket.
func TestPreviewShowsTheSample(t *testing.T) {
	t.Parallel()
	f := newFixture(t).withAuthz()
	f.guest("elif@example.com")
	name, pdf, err := f.svc.Preview(t.Context(), lead, f.ev.ID)
	if err != nil || !strings.HasPrefix(string(pdf), "%PDF") || name != "ornek-bilet-yapay-zeka-kampi.pdf" {
		t.Fatalf("%q %.20s %v", name, pdf, err)
	}
	sample, err := qr.PlainSVG(ticketpage.SampleQR)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Yapay Zeka Kampı", "YTÜ Davutpaşa", "Ad Soyad", "XXXX-XXXX", base64.StdEncoding.EncodeToString(sample)} {
		if !strings.Contains(f.render.html, want) {
			t.Fatalf("the preview has no %.40q", want)
		}
	}
	if !strings.Contains(f.render.header, "XXXX-XXXX") {
		t.Fatal("the page head has no sample code")
	}
	if strings.Contains(f.render.html, "Elif") {
		t.Fatal("the preview names a holder")
	}
	rows, err := f.store.ListByEvent(t.Context(), f.ev.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d Tickets after the preview, %v", len(rows), err)
	}
}

// Whoever may edit the Event previews its ticket; a Privileged reader, a
// member and another team's Leader may not, and a draft does not exist for
// those who may not see it.
func TestPreviewIsForTheEventsEditors(t *testing.T) {
	t.Parallel()
	f := newFixture(t).withAuthz()
	draft, err := f.events.Create(t.Context(), event.Event{Name: "Taslak", Location: "YTÜ", OwnerTeam: "AILAB", Status: event.StatusDraft})
	if err != nil {
		t.Fatal(err)
	}
	person := func(groups ...string) authz.Principal {
		return authz.Principal{ID: uuid.NewString(), Groups: groups}
	}
	for _, tc := range []struct {
		who              string
		p                authz.Principal
		published, draft error
	}{
		{"the team's Leader", lead, nil, nil},
		{"the Board", person("/UYELER/YK"), nil, nil},
		{"event:manage", authz.Principal{ID: uuid.NewString(), Roles: []string{authz.RoleEventManage}}, nil, nil},
		{"a Privileged reader", person("/UYELER/DK"), event.ErrForbidden, event.ErrForbidden},
		{"the team's member", person("/UYELER/ARGE/AILAB"), event.ErrForbidden, event.ErrNotFound},
		{"another team's Leader", person("/UYELER/ARGE/GAMELAB/LIDERLER"), event.ErrForbidden, event.ErrNotFound},
		{"nobody's Group", person(), event.ErrForbidden, event.ErrNotFound},
	} {
		f.render.html = ""
		if _, _, err := f.svc.Preview(t.Context(), tc.p, f.ev.ID); !errors.Is(err, tc.published) {
			t.Errorf("%s: %v, want %v", tc.who, err, tc.published)
		}
		if tc.published != nil && f.render.html != "" {
			t.Errorf("%s: a refused preview was drawn", tc.who)
		}
		if _, _, err := f.svc.Preview(t.Context(), tc.p, draft.ID); !errors.Is(err, tc.draft) {
			t.Errorf("%s, a draft: %v, want %v", tc.who, err, tc.draft)
		}
	}
	if _, _, err := f.svc.Preview(t.Context(), lead, uuid.New()); !errors.Is(err, event.ErrNotFound) {
		t.Errorf("no such Event: %v", err)
	}
	// A service nobody gave its rules to refuses everybody.
	f.svc.Authz = nil
	if _, _, err := f.svc.Preview(t.Context(), lead, f.ev.ID); !errors.Is(err, event.ErrForbidden) {
		t.Errorf("no Authz: %v", err)
	}
}

// A cancelled Event's real tickets have no PDF; its preview still draws.
func TestPreviewOfACancelledEvent(t *testing.T) {
	t.Parallel()
	f := newFixture(t).withAuthz()
	if _, err := f.events.Cancel(t.Context(), f.ev.ID, nil, "", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Preview(t.Context(), lead, f.ev.ID); err != nil {
		t.Fatal(err)
	}
}

// No renderer, or a failing one: ErrUnavailable, after the rights.
func TestPreviewWithoutARenderer(t *testing.T) {
	t.Parallel()
	f := newFixture(t).withAuthz()
	f.render.err = errors.New("gotenberg is down")
	if _, _, err := f.svc.Preview(t.Context(), lead, f.ev.ID); !errors.Is(err, ticketpage.ErrUnavailable) {
		t.Fatalf("a failing renderer: %v", err)
	}
	none := ticketpage.New(f.store, f.events, f.users, f.signer, nil, nil, ticketpage.Config{})
	none.Authz = f.svc.Authz
	if _, _, err := none.Preview(t.Context(), lead, f.ev.ID); !errors.Is(err, ticketpage.ErrUnavailable) {
		t.Fatalf("no renderer: %v", err)
	}
	if _, _, err := none.Preview(t.Context(), authz.Principal{ID: "x"}, f.ev.ID); !errors.Is(err, event.ErrForbidden) {
		t.Fatalf("no renderer, no right: %v", err)
	}
}

// The sample QR is none of what a door or a ticket page reads: not a Ticket
// QR, not a Google Wallet code, not an access key, not a code.
func TestSampleQRIsNoCredential(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if ticketqr.IsTicketQR(ticketpage.SampleQR) {
		t.Error("read as a Ticket QR")
	}
	if _, err := f.signer.Verify(ticketpage.SampleQR); err == nil {
		t.Error("verified as a Ticket QR")
	}
	if skypass.IsWalletCode(ticketpage.SampleQR) {
		t.Error("read as a Google Wallet code")
	}
	if ticket.ValidAccessKey(ticketpage.SampleQR) {
		t.Error("read as an access key")
	}
	if _, ok := ticket.NormalizeCode(ticketpage.SampleQR); ok {
		t.Error("read as a Ticket's code")
	}
}
