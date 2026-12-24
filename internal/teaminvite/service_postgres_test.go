package teaminvite_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teaminvite"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// allowed lets anyone but stranger change any Group's membership.
type allowed struct {
	dir      *identity.Memory
	stranger uuid.UUID
	// principal and add are what PrincipalFor and AddMember fail with;
	// adding runs in the middle of an add.
	principal, add error
	// basis is the decisions'; check is what CheckLeaderAdd answers.
	basis  teamaudit.Basis
	check  error
	adding func()
	adds   atomic.Int32
}

func (a *allowed) PrincipalFor(_ context.Context, id uuid.UUID) (authz.Principal, error) {
	return as(id), a.principal
}

func (a *allowed) AddMember(ctx context.Context, _ authz.Principal, ref string, id uuid.UUID) error {
	a.adds.Add(1)
	if a.adding != nil {
		a.adding()
	}
	if a.add != nil {
		return a.add
	}
	return a.dir.AddMember(ctx, ref, id)
}

func (a *allowed) GroupProtected(ctx context.Context, id string) (bool, error) {
	got, err := a.dir.GroupProtection(ctx, id)
	return got.Protected, err
}

func (a *allowed) CheckLeaderAdd(context.Context, string, uuid.UUID) error { return a.check }

func (a *allowed) MembershipWriteDecision(ctx context.Context, p authz.Principal, ref string) (identity.MembershipDecision, error) {
	if p.ID == a.stranger.String() {
		return identity.MembershipDecision{}, identity.ErrForbidden
	}
	g, err := a.dir.GetGroup(ctx, ref)
	return identity.MembershipDecision{Group: g, Basis: a.basis}, err
}

type names map[uuid.UUID]string

func (n names) DisplayName(_ context.Context, id uuid.UUID) string { return n[id] }

type sentMail struct {
	key, to string
	in      mail.TeamInvitation
}

// postbox takes the mails, or answers err.
type postbox struct {
	sent []sentMail
	err  error
}

func (*postbox) TeamInvitationConfigured() bool { return true }

func (b *postbox) TeamInvitation(_ context.Context, key, to string, in mail.TeamInvitation) error {
	b.sent = append(b.sent, sentMail{key, to, in})
	return b.err
}

type fixture struct {
	t                         *testing.T
	pool                      *pgxpool.Pool
	dir                       *identity.Memory
	svc                       *teaminvite.Service
	gate                      *allowed
	accounts                  *identity.MemoryAccounts
	box                       *postbox
	logs                      *bytes.Buffer
	now                       time.Time
	web, mob                  string
	inviter, second, stranger uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := t.Context()
	f := &fixture{t: t, pool: testpostgres.Start(t), dir: identity.NewMemory(), box: &postbox{}, logs: &bytes.Buffer{},
		now: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), web: uuid.NewString(), mob: uuid.NewString(),
		inviter: uuid.New(), second: uuid.New(), stranger: uuid.New()}
	if err := migrate.Apply(ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	f.gate, f.accounts = &allowed{dir: f.dir, stranger: f.stranger, basis: teamaudit.BasisPrivileged}, identity.NewMemoryAccounts()
	f.dir.PutGroup(identity.Group{ID: f.web, Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB", Attributes: map[string]string{"display_name_tr": "Web Geliştirme"}})
	f.dir.PutGroup(identity.Group{ID: f.mob, Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"})
	users := user.NewPostgresStore(f.pool)
	for id, name := range map[uuid.UUID]string{f.inviter: "Ada", f.second: "Bora", f.stranger: "Can"} {
		if _, _, err := user.NewService(users).Ensure(ctx, id, user.Profile{Email: name + "@club.test", FirstName: name, LastName: "Kişi"}); err != nil {
			t.Fatal(err)
		}
		f.dir.PutUser(identity.Person{ID: id, FirstName: name})
		f.accounts.PutAccount(identity.AccountUser{ID: id, Email: name + "@club.test", EmailVerified: true, Enabled: true})
	}
	settings, err := teaminvite.SettingsFromEnv(func(name string) string {
		return map[string]string{teaminvite.ModeEnv: "on"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	f.svc, err = teaminvite.NewService(teaminvite.Config{
		Settings: settings, Rules: teaminvite.Rules{PrivilegedRoots: []string{"/UYELER/YK"}, LeaderSubgroups: []string{"LIDERLER"}},
		Store: teaminvite.NewPostgresStore(f.pool), Memberships: f.gate, Groups: f.dir,
		People: names{f.inviter: "Ada Kişi"}, Accounts: users, Directory: f.accounts, YTUProvider: "OBS", Mail: f.box, DeclineKey: teaminvite.DeriveDeclineKey([]byte("a test secret")),
		Now: func() time.Time { return f.now }, Logf: log.New(f.logs, "", 0).Printf,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func as(id uuid.UUID) authz.Principal { return authz.Principal{ID: id.String()} }

func (f *fixture) invite(who uuid.UUID, group, address string) (teaminvite.Receipt, error) {
	f.t.Helper()
	return f.svc.Create(f.t.Context(), as(who), group, address)
}

func (f *fixture) mustInvite(who uuid.UUID, group, address string) teaminvite.Receipt {
	f.t.Helper()
	r, err := f.invite(who, group, address)
	if err != nil {
		f.t.Fatalf("invite: %v", err)
	}
	return r
}

func (f *fixture) pass() {
	f.t.Helper()
	if err := f.svc.Pass(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) refused(what string, err error, status int, code string) {
	f.t.Helper()
	var r *teaminvite.RefusalError
	if !errors.As(err, &r) || r.Status != status || r.Code != code {
		f.t.Fatalf("%s: %v, want %d %s", what, err, status, code)
	}
}

// row is an invitation's row: its state, whether it still holds the address
// and the decline key, and whether a mail waits.
func (f *fixture) row(id uuid.UUID) string {
	f.t.Helper()
	var out string
	if err := f.pool.QueryRow(f.t.Context(), `SELECT status || ' address=' || (email IS NOT NULL) || ' key=' || (cardinality(decline_digests) > 0)
		|| ' queued=' || (mail_queued_at IS NOT NULL) FROM team_invitations WHERE id = $1`, id).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) wantRow(what string, id uuid.UUID, want string) {
	f.t.Helper()
	if got := f.row(id); got != want {
		f.t.Fatalf("%s: %s, want %s", what, got, want)
	}
}

func TestInvitationAndItsMail(t *testing.T) {
	f := newFixture(t)
	first := f.mustInvite(f.inviter, f.web, "  Someone@Example.test ")
	end := time.Date(2027, 1, 6, 20, 59, 59, 0, time.UTC)
	if first.Status != teaminvite.StatusPending || !first.ExpiresAt.Equal(end) {
		t.Fatalf("receipt %+v", first)
	}
	f.wantRow("opened", first.ID, "pending address=true key=false queued=true")

	// The same address again, by anyone: the same invitation, no new mail.
	if again := f.mustInvite(f.second, f.web, "someone@example.test"); again != first {
		t.Fatalf("again %+v, first %+v", again, first)
	}
	f.pass()
	f.pass()
	if len(f.box.sent) != 1 {
		t.Fatalf("%d mails", len(f.box.sent))
	}
	got := f.box.sent[0]
	link, key, ok := strings.Cut(got.in.DeclineURL, "#t=")
	if got.to != "someone@example.test" || got.in.InviterName != "Ada Kişi" || got.in.TeamName != "WEBLAB · Web Geliştirme" ||
		got.in.ExpiresAt != "06.01.2027" || got.in.InvitationsURL != "https://my.yildizskylab.com/davetler" || got.in.YTULogin ||
		!ok || link != "https://my.yildizskylab.com/davet/reddet" || len(key) != 43 {
		t.Fatalf("mail to the invited: %+v", got.in)
	}
	var stored [][]byte
	if err := f.pool.QueryRow(t.Context(), `SELECT decline_digests FROM team_invitations WHERE id = $1`, first.ID).Scan(&stored); err != nil ||
		len(stored) != 1 || !bytes.Equal(stored[0], teaminvite.DeclineDigest(key)) {
		t.Fatalf("the key's digest is not kept: %v", err)
	}
	f.wantRow("sent", first.ID, "pending address=true key=true queued=false")

	f.mustInvite(f.inviter, f.web, "ogrenci@std.yildiz.edu.tr")
	f.pass()
	if !f.box.sent[1].in.YTULogin {
		t.Fatal("a YTÜ address without the YTÜ login")
	}

	items, err := f.svc.List(t.Context(), as(f.second), f.web)
	if err != nil || len(items) != 2 {
		t.Fatalf("list %+v %v", items, err)
	}
	for _, item := range items {
		if !strings.Contains(item.Email, "***@") || item.InviterName != "Ada Kişi" || item.Mail != teaminvite.MailSent || item.CanResend {
			t.Fatalf("item %+v", item)
		}
	}
	if items, err := f.svc.List(t.Context(), as(f.second), f.mob); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("another Team's list %+v %v", items, err)
	}

	if err := f.svc.Revoke(t.Context(), as(f.second), first.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Revoke(t.Context(), as(f.inviter), first.ID); err != nil {
		t.Fatalf("taking it back twice: %v", err)
	}
	f.wantRow("revoked", first.ID, "revoked address=false key=false queued=false")
	_, err = f.svc.Resend(t.Context(), as(f.inviter), first.ID)
	f.refused("resending a revoked one", err, 409, teaminvite.CodeClosed)
	if items, err := f.svc.List(t.Context(), as(f.inviter), f.web); err != nil || len(items) != 2 || items[1].Status != teaminvite.StatusRevoked && items[0].Status != teaminvite.StatusRevoked {
		t.Fatalf("the finished one is not listed: %+v %v", items, err)
	}
	f.now = f.now.Add(91 * 24 * time.Hour)
	if items, err := f.svc.List(t.Context(), as(f.inviter), f.web); err != nil || len(items) != 1 || items[0].Status != teaminvite.StatusExpired || items[0].Email != "" {
		t.Fatalf("90 days later: %+v %v", items, err)
	}
	f.noPrivateLogs(key)
}

// noPrivateLogs fails when a line names an address or a decline key.
func (f *fixture) noPrivateLogs(keys ...string) {
	f.t.Helper()
	for _, private := range append(keys, "@", "example", "someone") {
		if strings.Contains(strings.ToLower(f.logs.String()), strings.ToLower(private)) {
			f.t.Fatalf("a log line holds %q:\n%s", private, f.logs)
		}
	}
}

func TestInvitationRefusals(t *testing.T) {
	f := newFixture(t)
	lead, yk := uuid.NewString(), uuid.NewString()
	f.dir.PutGroup(identity.Group{ID: lead, Name: "LIDERLER", Path: "/UYELER/ARGE/WEBLAB/LIDERLER"})
	f.dir.PutGroup(identity.Group{ID: yk, Name: "YK", Path: "/UYELER/YK"})
	for _, group := range []string{lead, yk} {
		_, err := f.invite(f.inviter, group, "someone@example.test")
		f.refused("a Group that is no Team", err, 400, teaminvite.CodeTarget)
	}
	for _, address := range []string{"", "someone", "some one@example.test", "Someone <someone@example.test>", "a@example.test,b@example.test",
		"info@yildizskylab.com", strings.Repeat("a", 250) + "@example.test"} {
		_, err := f.invite(f.inviter, f.web, address)
		f.refused("a bad address", err, 400, teaminvite.CodeEmail)
	}
	if _, err := f.invite(f.stranger, f.web, "someone@example.test"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a stranger: %v", err)
	}
	service := as(f.inviter)
	service.ServiceAccount = true
	if _, err := f.svc.Create(t.Context(), service, f.web, "someone@example.test"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a service account: %v", err)
	}
	if _, err := f.invite(uuid.New(), f.web, "someone@example.test"); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("an inviter without an account: %v", err)
	}
	if err := f.svc.Revoke(t.Context(), as(f.inviter), uuid.New()); !errors.Is(err, teaminvite.ErrNotFound) {
		t.Fatalf("no such invitation: %v", err)
	}
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	if err := f.svc.Revoke(t.Context(), as(f.stranger), sent.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a stranger took it back: %v", err)
	}
	if _, err := f.svc.Resend(t.Context(), as(f.stranger), sent.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a stranger resent it: %v", err)
	}
	metrics := f.svc.Prometheus()
	for _, line := range []string{`skylab_invitations_total{result="created"} 1`, `skylab_invitations_total{result="target_refused"} 2`,
		`skylab_invitations_total{result="denied"} 5`, `skylab_invitation_mails_total{result="sent"} 0`} {
		if !strings.Contains(metrics, line+"\n") {
			t.Errorf("no %q in\n%s", line, metrics)
		}
	}
	if !strings.Contains(f.logs.String(), "team invitations: denied create on group "+f.web+": forbidden") {
		t.Errorf("the refusal is not logged:\n%s", f.logs)
	}
	f.noPrivateLogs()
}

// A protected Team takes no invitation, a Privileged writer's neither; those
// it already has are listed and taken back, not resent.
func TestInvitationToAProtectedTeam(t *testing.T) {
	f := newFixture(t)
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	f.pass()
	f.now = f.now.Add(teaminvite.ResendInterval)
	if err := f.dir.SetGroupClientRoles(t.Context(), f.web, []identity.ClientRole{{ClientID: "realm-management", Role: "view-users"}}); err != nil {
		t.Fatal(err)
	}
	_, err := f.invite(f.inviter, f.web, "other@example.test")
	f.refused("inviting", err, 400, teaminvite.CodeTarget)
	_, err = f.svc.Resend(t.Context(), as(f.inviter), sent.ID)
	f.refused("resending", err, 400, teaminvite.CodeTarget)
	if items, err := f.svc.List(t.Context(), as(f.second), f.web); err != nil || len(items) != 1 {
		t.Fatalf("list %+v %v", items, err)
	}
	if err := f.svc.Revoke(t.Context(), as(f.second), sent.ID); err != nil {
		t.Fatal(err)
	}
	f.noPrivateLogs("other")
}

func TestInvitationLimits(t *testing.T) {
	f := newFixture(t)
	address := func(i int) string { return fmt.Sprintf("guest%d@example.test", i) }
	for i := range teaminvite.InvitesPerDay {
		f.mustInvite(f.inviter, f.web, address(i))
	}
	_, err := f.invite(f.inviter, f.mob, address(100))
	f.refused("the 21st of a day", err, 429, teaminvite.CodeRate)
	// One already waiting is still answered.
	f.mustInvite(f.inviter, f.web, address(0))

	// 50 waiting in the Team, over days and inviters.
	n := teaminvite.InvitesPerDay
	for _, who := range []uuid.UUID{f.second, f.inviter} {
		f.now = f.now.Add(25 * time.Hour)
		for range min(teaminvite.InvitesPerDay, teaminvite.OpenPerTeam-n) {
			f.mustInvite(who, f.web, address(n))
			n++
		}
	}
	_, err = f.invite(f.second, f.web, address(200))
	f.refused("the 51st waiting", err, 409, teaminvite.CodeFull)

	// Three invitations to one address in 30 days, whoever and wherever:
	// taking one back does not give its place back.
	for range teaminvite.PerAddress {
		sent := f.mustInvite(f.second, f.mob, "popular@example.test")
		if err := f.svc.Revoke(t.Context(), as(f.second), sent.ID); err != nil {
			t.Fatal(err)
		}
	}
	// A tag is the same mailbox.
	_, err = f.invite(f.second, f.mob, "Popular+2@example.test")
	f.refused("the 4th to an address, tagged", err, 429, teaminvite.CodeRate)
	_, err = f.invite(f.second, f.mob, "Popular@example.test")
	f.refused("the 4th to an address", err, 429, teaminvite.CodeRate)
	f.now = f.now.Add(29 * 24 * time.Hour)
	_, err = f.invite(f.second, f.mob, "popular@example.test")
	f.refused("the 4th within 30 days", err, 429, teaminvite.CodeRate)
	f.now = f.now.Add(24 * time.Hour)
	f.mustInvite(f.second, f.mob, "popular@example.test")
	f.noPrivateLogs("popular", "guest")
}

// Creations at the same moment do not pass a limit together, and one address
// gets one invitation.
func TestInvitationLimitsHoldConcurrently(t *testing.T) {
	f := newFixture(t)
	at := func(n int, invite func(i int) (teaminvite.Receipt, error)) (ids map[uuid.UUID]int, refused int) {
		t.Helper()
		type answer struct {
			teaminvite.Receipt
			err error
		}
		answers := make(chan answer, n)
		for i := range n {
			go func() {
				r, err := invite(i)
				answers <- answer{r, err}
			}()
		}
		ids = map[uuid.UUID]int{}
		for range n {
			a := <-answers
			var why *teaminvite.RefusalError
			switch {
			case a.err == nil:
				ids[a.ID]++
			case errors.As(a.err, &why) && why.Code == teaminvite.CodeRate:
				refused++
			default:
				t.Errorf("invite: %v", a.err)
			}
		}
		return ids, refused
	}
	create := func(who uuid.UUID, group, address string) (teaminvite.Receipt, error) {
		return f.svc.Create(context.Background(), as(who), group, address)
	}
	if ids, refused := at(8, func(int) (teaminvite.Receipt, error) { return create(f.second, f.web, "same@example.test") }); len(ids) != 1 || refused != 0 {
		t.Fatalf("one address: %d invitations, %d refused", len(ids), refused)
	}
	if ids, refused := at(teaminvite.InvitesPerDay+5, func(i int) (teaminvite.Receipt, error) {
		return create(f.inviter, f.web, fmt.Sprintf("guest%d@example.test", i))
	}); len(ids) != teaminvite.InvitesPerDay || refused != 5 {
		t.Fatalf("one inviter: %d invitations, %d refused", len(ids), refused)
	}
	var teams []string
	for i := range teaminvite.PerAddress + 3 {
		id := uuid.NewString()
		f.dir.PutGroup(identity.Group{ID: id, Name: "T", Path: fmt.Sprintf("/UYELER/ARGE/T%d", i)})
		teams = append(teams, id)
	}
	if ids, refused := at(len(teams), func(i int) (teaminvite.Receipt, error) { return create(f.second, teams[i], "popular@example.test") }); len(ids) != teaminvite.PerAddress || refused != 3 {
		t.Fatalf("one address over Teams: %d invitations, %d refused", len(ids), refused)
	}
}

// SkyNotify answering that the key was used for another body means an
// earlier try went.
func TestInvitationKeyReusedIsSent(t *testing.T) {
	f := newFixture(t)
	f.mustInvite(f.inviter, f.web, "someone@example.test")
	f.box.err = &mail.SendError{Status: 422, Code: "mail_task.idempotency_key_reused"}
	f.pass()
	if items, err := f.svc.List(t.Context(), as(f.inviter), f.web); err != nil || items[0].Mail != teaminvite.MailSent {
		t.Fatalf("list %+v %v", items, err)
	}
}

func TestInvitationResend(t *testing.T) {
	f := newFixture(t)
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	_, err := f.svc.Resend(t.Context(), as(f.inviter), sent.ID)
	f.refused("while the first still waits", err, 429, teaminvite.CodeRate)
	f.pass()
	resend := func() error {
		r, err := f.svc.Resend(t.Context(), as(f.second), sent.ID)
		if err == nil && r != sent {
			t.Fatalf("the last day moved: %+v, was %+v", r, sent)
		}
		return err
	}
	// The first mail counts: a day after it, not at once.
	f.now = f.now.Add(24*time.Hour - time.Second)
	f.refused("within a day of the first mail", resend(), 429, teaminvite.CodeRate)
	f.now = f.now.Add(time.Second)
	if items, err := f.svc.List(t.Context(), as(f.inviter), f.web); err != nil || !items[0].CanResend {
		t.Fatalf("offers no resend after a day: %+v %v", items, err)
	}
	if err := resend(); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if len(f.box.sent) != 2 || f.box.sent[0].in.DeclineURL == f.box.sent[1].in.DeclineURL || f.box.sent[0].key == f.box.sent[1].key {
		t.Fatal("no second mail with keys of its own")
	}
	// Both mails' links still decline.
	for _, m := range f.box.sent {
		_, key, _ := strings.Cut(m.in.DeclineURL, "#t=")
		var kept bool
		if err := f.pool.QueryRow(t.Context(), `SELECT $2 = ANY(decline_digests) FROM team_invitations WHERE id = $1`, sent.ID, teaminvite.DeclineDigest(key)).Scan(&kept); err != nil || !kept {
			t.Fatalf("a mail's key is forgotten: %v", err)
		}
	}
	f.now = f.now.Add(24*time.Hour - time.Second)
	f.refused("twice within a day", resend(), 429, teaminvite.CodeRate)
	f.now = f.now.Add(time.Second)
	if err := resend(); err != nil {
		t.Fatal(err)
	}
	f.pass()
	f.now = f.now.Add(48 * time.Hour)
	f.refused("a third time", resend(), 429, teaminvite.CodeRate)
	if items, err := f.svc.List(t.Context(), as(f.inviter), f.web); err != nil || items[0].CanResend {
		t.Fatalf("offers a third resend: %+v %v", items, err)
	}
}

func TestInvitationExpires(t *testing.T) {
	f := newFixture(t)
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	f.pass()
	expire := func(at time.Time) int {
		t.Helper()
		n, err := teaminvite.NewPostgresStore(f.pool).Expire(t.Context(), at)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	lastMinute := time.Date(2027, 1, 6, 23, 59, 0, 0, time.FixedZone("TRT", 3*3600))
	if n := expire(lastMinute); n != 0 {
		t.Fatal("ended on its last day")
	}
	f.now = lastMinute
	if again := f.mustInvite(f.second, f.web, "someone@example.test"); again != sent {
		t.Fatal("closed on its last day")
	}
	// At midnight it is over, whether or not the job ran: a new one opens.
	f.now = lastMinute.Add(time.Minute)
	_, err := f.svc.Resend(t.Context(), as(f.inviter), sent.ID)
	f.refused("resending after the last day", err, 409, teaminvite.CodeClosed)
	next := f.mustInvite(f.second, f.web, "someone@example.test")
	if next.ID == sent.ID {
		t.Fatal("an ended invitation answered as waiting")
	}
	f.wantRow("ended by the new one", sent.ID, "expired address=false key=false queued=false")
	f.pass()
	if n := expire(next.ExpiresAt.Add(time.Second)); n != 1 {
		t.Fatalf("%d ended", n)
	}
	f.wantRow("ended by the job", next.ID, "expired address=false key=false queued=false")
}

func TestInvitationMailFailures(t *testing.T) {
	f := newFixture(t)
	sent := f.mustInvite(f.inviter, f.web, "someone@example.test")
	f.box.err = &mail.SendError{Status: 503}
	f.pass()
	f.pass()
	if len(f.box.sent) != 1 {
		t.Fatalf("%d tries before the wait was over", len(f.box.sent))
	}
	f.wantRow("waits for the next try", sent.ID, "pending address=true key=true queued=true")
	f.now = f.now.Add(time.Hour)
	f.pass()
	// SkyNotify may have taken the first: the same mail under the same key.
	if len(f.box.sent) != 2 || f.box.sent[0] != f.box.sent[1] || f.box.sent[0].key != "core:team-invitation:"+sent.ID.String()+":0:v1" {
		t.Fatalf("the second try: %+v", f.box.sent)
	}
	f.now = f.now.Add(72 * time.Hour)
	f.pass()
	f.wantRow("given up after 72 hours", sent.ID, "pending address=true key=true queued=false")
	items, err := f.svc.List(t.Context(), as(f.inviter), f.web)
	if err != nil || items[0].Mail != teaminvite.MailNotSent || !items[0].CanResend {
		t.Fatalf("the list hides it: %+v %v", items, err)
	}

	refused := f.mustInvite(f.inviter, f.web, "other@example.test")
	f.box.err = &mail.SendError{Status: 422}
	f.pass()
	f.wantRow("refused for good", refused.ID, "pending address=true key=true queued=false")

	// The Team deleted meanwhile: nothing to join, and no mail.
	gone := uuid.NewString()
	f.dir.PutGroup(identity.Group{ID: gone, Name: "GONE", Path: "/UYELER/ARGE/GONE"})
	lost := f.mustInvite(f.inviter, gone, "third@example.test")
	if err := f.dir.DeleteGroup(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	tries := len(f.box.sent)
	f.pass()
	f.wantRow("one 404 ends nothing", lost.ID, "pending address=true key=false queued=true")
	f.now = f.now.Add(59 * time.Minute)
	f.pass()
	f.wantRow("nor does an hour of them", lost.ID, "pending address=true key=false queued=true")
	f.now = f.now.Add(time.Hour)
	f.pass()
	f.wantRow("its Team is gone", lost.ID, "void address=false key=false queued=false")
	if len(f.box.sent) != tries {
		t.Fatal("a mail for a Team that is gone")
	}
	metrics := f.svc.Prometheus()
	for _, line := range []string{`{result="failed"} 4`, `{result="rejected"} 1`, `{result="expired"} 1`, `{result="skipped_team_gone"} 1`} {
		if !strings.Contains(metrics, "skylab_invitation_mails_total"+line+"\n") {
			t.Errorf("no %s in\n%s", line, metrics)
		}
	}
	f.noPrivateLogs("other", "third")
}
