package httpx_test

import (
	"context"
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
