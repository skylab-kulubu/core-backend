package httpx_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/httpx"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// serveMails is serve with the mails on: one store records, cancels and sends
// again, as in cmd/core-backend.
func (e *membershipEnv) serveMails() *fiber.App {
	return e.serveSwitched(true, true)
}

// serveSwitched is serveMails with the memberships and their mails on or off
// (CLUB_MEMBERSHIP, CLUB_MEMBERSHIP_NOTIFICATION).
func (e *membershipEnv) serveSwitched(memberships, mails bool) *fiber.App {
	return e.serveWith(memberships, mails, false)
}

// serveWith is serveSwitched with the renewal mail on or off too
// (CLUB_MEMBERSHIP_RENEWAL_MAIL).
func (e *membershipEnv) serveWith(memberships, mails, renewals bool) *fiber.App {
	policy := authz.DefaultPolicy()
	policy.RoleMode, policy.ClubMembership = authz.RoleModeGroups, memberships
	az := authz.NewAuthorizer(policy)
	store := membership.NewPostgresStore(e.pool, func() time.Time { return e.now })
	store.NotifyMembers(mails)
	deps := memoryDepsDecidedBy(e.dir, identity.Options{TeamAudit: e.audit}, az)
	deps.ParseToken = e.keys.Parse()
	if memberships {
		deps.ClubMembership = &membership.Service{Store: store, Authz: az, Addresses: e.directory, Groups: e.groups, Audit: e.audit,
			PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups}
	}
	if mails {
		deps.ClubMembershipMails = store
	}
	if renewals {
		deps.ClubMembershipRenewals = &membership.Renewals{Store: store, Authz: az, Audit: e.audit, Readers: renewalReaders{e.directory},
			Addresses: e.directory, Logf: e.t.Logf}
	}
	return httpx.New(deps)
}

// membershipPost is SkyNotify: the types it was sent, by whom they went to.
type membershipPost map[string]string

func (p membershipPost) RecordNotice(_ context.Context, typ, _ string, person uuid.UUID, _ map[string]any) error {
	p[person.String()] = typ
	return nil
}

func (p membershipPost) RecordMail(_ context.Context, typ, _, email, _ string, _ map[string]string) error {
	p[email] = typ
	return nil
}

// renewalReaders is the recipient question over the verified addresses, with
// nobody who turned the announcements off.
type renewalReaders struct{ *verifiedBook }

func (r renewalReaders) Accounts(_ context.Context, accounts []uuid.UUID) (map[uuid.UUID]membership.Reader, error) {
	out := map[uuid.UUID]membership.Reader{}
	for _, id := range accounts {
		out[id] = membership.Reader{Account: id, Allowed: true}
	}
	return out, r.err
}

func (r renewalReaders) Addresses(_ context.Context, addresses []string) (map[string]membership.Reader, error) {
	out := map[string]membership.Reader{}
	for _, address := range addresses {
		if id, ok := r.owners[address]; ok {
			out[address] = membership.Reader{Account: id, Allowed: true}
		}
	}
	return out, r.err
}

// The renewal mail is looked at and sent by who manages the memberships, by
// nobody else, and is not there while it is off. membership.renewalMail says
// the same.
func TestTheRenewalMailRoutes(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	const path = "/v1/memberships/renewal-mail"
	yk := e.as("yk", authz.RoleModeGroups)
	e.recorded(yk, "", e.payment(e.thisYear, "ayse"), 201)
	e.recorded(yk, "", e.payment(e.thisYear, "hesapsiz"), 201)
	off := e.app
	wantStatus(t, "off, looked at", e.send(yk, fiber.MethodGet, path, ""), 404, "")
	wantStatus(t, "off, sent", e.send(yk, fiber.MethodPost, path, "{}"), 404, "")
	on := e.serveWith(true, false, true)
	for name, may := range map[string]bool{"yk": true, "admin": true, "dk": false, "granted": false, "ayse": false} {
		token := e.as(name, authz.RoleModeGroups)
		if can, there := e.capability(off, token)["membership.renewalMail"]; !there || can {
			t.Errorf("%s, off: %v (there: %v)", name, can, there)
		}
		if can := e.capability(on, token)["membership.renewalMail"]; can != may {
			t.Errorf("%s: %v, want %v", name, can, may)
		}
	}
	e.app = on
	for _, name := range []string{"dk", "granted", "ayse"} {
		token := e.as(name, authz.RoleModeGroups)
		wantStatus(t, name+" looks", e.send(token, fiber.MethodGet, path, ""), 403, "forbidden")
		wantStatus(t, name+" sends", e.send(token, fiber.MethodPost, path, "{}"), 403, "forbidden")
	}
	wantStatus(t, "without a year before", e.send(yk, fiber.MethodGet, path, ""), 422, "membership_renewal_no_previous_year")

	e.at("2027-10-01T00:00:00+03:00")
	wantStatus(t, "no body", e.send(yk, fiber.MethodPost, path, ""), 400, "invalid_body")
	type sent struct {
		SentAt string
		People int
	}
	type preview struct {
		Year, PreviousYear         struct{ Label, PaymentNote string }
		Type                       string
		Recipients, WithoutAccount int
		Skipped                    struct{ Renewed, OptedOut, Waiting, Unreachable int }
		LastSent                   *sent
	}
	look := func() (out preview) {
		t.Helper()
		got := e.send(yk, fiber.MethodGet, path, "")
		wantStatus(t, "looked at", got, 200, "")
		if strings.Contains(string(got.body), "@") {
			t.Errorf("an address in %s", got.body)
		}
		got.decode(t, &out)
		return out
	}
	if got := look(); got.Recipients != 2 || got.WithoutAccount != 1 || got.LastSent != nil || got.Type != mail.ClubMembershipRenewalType ||
		got.Year.Label != "2027–2028" || got.PreviousYear.Label != "2026–2027" {
		t.Fatalf("preview %+v", got)
	}
	first := e.send(yk, fiber.MethodPost, path, `{"lastSentAt":null}`)
	wantStatus(t, "sent", first, 202, "")
	after := look()
	if after.Recipients != 0 || after.Skipped.Waiting != 2 || after.LastSent == nil || after.LastSent.People != 2 {
		t.Fatalf("after it %+v", after)
	}
	again := e.send(e.as("admin", authz.RoleModeGroups), fiber.MethodPost, path, `{}`)
	wantStatus(t, "by another at once", again, 409, "membership_renewal_already_sent")
	if last, _ := again.problem()["lastSent"].(map[string]any); last["sentAt"] != after.LastSent.SentAt || last["people"] != 2.0 {
		t.Errorf("told %s", again.body)
	}
	seen := `{"lastSentAt":"` + after.LastSent.SentAt + `"}`
	wantStatus(t, "while they all wait", e.send(yk, fiber.MethodPost, path, seen), 422, "membership_renewal_no_recipients")
	if _, err := e.pool.Exec(t.Context(), `UPDATE mail_outbox SET outcome = 'sent', done_at = now()`); err != nil {
		t.Fatal(err)
	}
	if got := look(); got.Recipients != 2 || got.LastSent == nil || got.LastSent.SentAt != after.LastSent.SentAt || got.LastSent.People != 2 {
		t.Fatalf("once they went %+v", got)
	}
	e.at("2027-10-20T00:00:00+03:00")
	wantStatus(t, "again, knowing of the first", e.send(yk, fiber.MethodPost, path, seen), 202, "")
	e.directory.err = errors.New("Keycloak does not answer")
	wantStatus(t, "without the addresses", e.send(yk, fiber.MethodGet, path, ""), 503, "membership_unavailable")
}

// queued are the kinds of the mails that wait for the record.
func (e *membershipEnv) queued(id string) (kinds []string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.t.Context(), `SELECT ARRAY(SELECT kind FROM mail_outbox WHERE ref_id = $1 AND done_at IS NULL ORDER BY kind)`, id).Scan(&kinds); err != nil {
		e.t.Fatal(err)
	}
	return kinds
}

// A payment recorded over the route tells its person: the mail waits once the
// answer is there and goes with the next pass. So does the cancellation's.
func TestARecordedMembershipIsMailed(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	e.app = e.serveMails()
	desk, yk := e.as("granted", authz.RoleModeGroups), e.as("yk", authz.RoleModeGroups)
	ayse := e.people["ayse"].String()
	pass := func(want membershipPost) {
		t.Helper()
		got := membershipPost{}
		mails, err := membership.NewMails(e.pool, got, "https://my.example.test", e.directory)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(e.pool), mails.Deliverers(), t.Logf).Pass(t.Context(), 100); err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("mailed %v, want %v", got, want)
		}
		for to, typ := range want {
			if got[to] != typ {
				t.Fatalf("mailed %v, want %v", got, want)
			}
		}
	}
	waits := func(what, id string, want ...string) {
		t.Helper()
		got := e.queued(id)
		if len(got) != len(want) || len(want) == 1 && got[0] != want[0] {
			t.Fatalf("%s: %v wait, want %v", what, got, want)
		}
	}
	recorded, cancelled := string(mailoutbox.KindClubMembershipRecorded), string(mailoutbox.KindClubMembershipCancelled)

	member := e.recorded(desk, "stant-1", e.payment(e.thisYear, "ayse"), 201).Membership
	waits("recorded", member.ID, recorded)
	guest := e.recorded(desk, "stant-2", e.payment(e.thisYear, "hesapsiz"), 201).Membership
	waits("recorded without an account", guest.ID, recorded)
	pass(membershipPost{ayse: mail.ClubMembershipRecordedType, "hesapsiz@posta.test": mail.ClubMembershipInviteType})

	// Neither the same key nor a refused second record is a mail.
	if again := e.recorded(desk, "stant-1", e.payment(e.thisYear, "ayse"), 200); !again.Replayed {
		t.Fatalf("the same key %+v", again)
	}
	wantStatus(t, "a second time", e.post(desk, "stant-3", e.payment(e.thisYear, "ayse")), 409, "membership_exists")
	pass(membershipPost{})

	// Sent again by who records, and by nobody else.
	resend := "/v1/memberships/" + guest.ID + "/resend-mail"
	wantStatus(t, "a reader sends again", e.send(e.as("dk", authz.RoleModeGroups), fiber.MethodPost, resend, ""), 403, "forbidden")
	wantStatus(t, "sent again at once", e.send(desk, fiber.MethodPost, resend, ""), 429, "membership_mail_too_soon")
	wantStatus(t, "an account's sent again", e.send(desk, fiber.MethodPost, "/v1/memberships/"+member.ID+"/resend-mail", ""), 409, "membership_not_unlinked")
	e.at("2026-12-25T12:00:00+03:00")
	wantStatus(t, "sent again a day later", e.send(desk, fiber.MethodPost, resend, ""), 202, "")
	waits("sent again", guest.ID, recorded)
	pass(membershipPost{"hesapsiz@posta.test": mail.ClubMembershipInviteType})

	wantStatus(t, "cancelled", e.send(yk, fiber.MethodPost, "/v1/memberships/"+member.ID+"/cancel", ""), 200, "")
	waits("cancelled", member.ID, cancelled)
	pass(membershipPost{ayse: mail.ClubMembershipCancelledType})
}

// membership.mail is true only with both switches on and for whom the route
// itself lets in, and there for everyone else, false.
func TestWhoMaySendAMembershipMailAgain(t *testing.T) {
	t.Parallel()
	e := newMembershipEnv(t)
	resend := "/v1/memberships/" + uuid.NewString() + "/resend-mail"
	for _, memberships := range []bool{true, false} {
		for _, mails := range []bool{true, false} {
			app := e.serveSwitched(memberships, mails)
			for name, may := range map[string]bool{"granted": true, "yk": true, "admin": true, "dk": false, "ayse": false} {
				token := e.as(name, authz.RoleModeGroups)
				can, there := e.capability(app, token)["membership.mail"]
				if want := memberships && mails && may; !there || can != want {
					t.Errorf("memberships %v, mails %v: %s: %v (there: %v), want %v", memberships, mails, name, can, there, want)
				}
				// No such record: 404 is past the route's own check.
				if status := e.send(token, fiber.MethodPost, resend, "").status; mails && can != (status == fiber.StatusNotFound) {
					t.Errorf("memberships %v, mails %v: %s: the capability is %v, the route answers %d", memberships, mails, name, can, status)
				}
			}
		}
	}
}
