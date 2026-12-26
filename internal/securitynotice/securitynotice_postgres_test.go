package securitynotice

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// realm is Keycloak's accounts as the notices read them.
type realm struct {
	mu       sync.Mutex
	accounts map[uuid.UUID]identity.AccountUser
	err      error
	// paged runs once the page has been read, before it is answered.
	paged func()
}

func (r *realm) AccountUser(_ context.Context, id uuid.UUID) (identity.AccountUser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return identity.AccountUser{}, r.err
	}
	u, ok := r.accounts[id]
	if !ok {
		return identity.AccountUser{}, identity.ErrNotFound
	}
	return u, nil
}

func (r *realm) AddressHoldersPage(_ context.Context, first, max int) (identity.AddressHolderPage, error) {
	r.mu.Lock()
	if r.err != nil {
		defer r.mu.Unlock()
		return identity.AddressHolderPage{}, r.err
	}
	var all []identity.AddressHolder
	for id, u := range r.accounts {
		personal := ""
		if held := u.Attributes["personalEmail"]; len(held) > 0 {
			personal = held[0]
		}
		all = append(all, identity.AddressHolder{ID: id, Enabled: u.Enabled, Email: u.Email, PersonalEmail: personal,
			ServiceAccount: u.ServiceAccount, CreatedAt: u.CreatedAt})
	}
	paged := r.paged
	r.mu.Unlock()
	if paged != nil {
		paged()
	}
	slices.SortFunc(all, func(a, b identity.AddressHolder) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	all = all[min(first, len(all)):min(first+max, len(all))]
	return identity.AddressHolderPage{Holders: all, Rows: len(all)}, nil
}

// request is one post SkyNotify took: a Notification or a single mail.
type request struct {
	path, key, body string
	Type            string            `json:"type"`
	Template        string            `json:"template_key"`
	To              string            `json:"recipient_email"`
	BodyVariables   map[string]string `json:"body_variables"`
	Variables       map[string]string `json:"variables"`
	Recipients      []struct {
		Sub      uuid.UUID `json:"sub"`
		Email    string    `json:"email"`
		Channels []string  `json:"allowed_channels"`
	} `json:"recipients"`
}

type skyNotify struct {
	mu     sync.Mutex
	status int
	sent   []request
}

func (s *skyNotify) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status == http.StatusCreated {
		r := request{path: req.URL.Path, key: req.Header.Get("Idempotency-Key"), body: string(body)}
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		s.sent = append(s.sent, r)
	}
	return &http.Response{StatusCode: s.status, Body: http.NoBody, Header: http.Header{}}, nil
}

type rig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	realm   *realm
	sky     *skyNotify
	notices *Notices
	worker  *mailoutbox.Worker
	store   *mailoutbox.PostgresStore
	logs    []string
	now     time.Time
}

const (
	oldPrimary = "eski@example.test"
	newPrimary = "yeni@example.test"
)

func newRig(t *testing.T) *rig {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, realm: &realm{accounts: map[uuid.UUID]identity.AccountUser{}}, sky: &skyNotify{status: http.StatusCreated},
		store: mailoutbox.NewPostgresStore(pool), now: time.Date(2026, 12, 22, 13, 20, 0, 0, time.UTC)}
	sky := &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test"), HTTP: &http.Client{Transport: r.sky}}
	notices, err := New(pool, r.realm, sky, true, func(format string, args ...any) { r.logs = append(r.logs, fmt.Sprintf(format, args...)) })
	if err != nil {
		t.Fatal(err)
	}
	notices.now = func() time.Time { return r.now }
	r.notices = notices
	r.worker = mailoutbox.NewWorker(r.store, map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindSecurityNotice: notices}, nil)
	t.Cleanup(func() {
		for _, line := range append(r.logs, notices.Prometheus()) {
			if strings.Contains(line, "@") {
				t.Errorf("an address in %q", line)
			}
		}
	})
	return r
}

// person opens an account a year old in Keycloak and core.
func (r *rig) person(primary, personal string) uuid.UUID {
	r.t.Helper()
	id := uuid.New()
	opened := r.now.AddDate(-1, 0, 0)
	r.realm.accounts[id] = identity.AccountUser{ID: id, Email: primary, EmailVerified: true, Enabled: true, CreatedAt: &opened,
		Attributes: map[string][]string{"personalEmail": {personal}}}
	r.exec(`INSERT INTO users (id, email) VALUES ($1, $2)`, id, primary)
	return id
}

func (r *rig) change(id uuid.UUID, change func(*identity.AccountUser)) {
	r.realm.mu.Lock()
	defer r.realm.mu.Unlock()
	u := r.realm.accounts[id]
	change(&u)
	r.realm.accounts[id] = u
}

func (r *rig) setAddresses(id uuid.UUID, primary, personal string) {
	r.change(id, func(u *identity.AccountUser) {
		u.Email, u.Attributes = primary, map[string][]string{"personalEmail": {personal}}
	})
}

func (r *rig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) count(sql string, args ...any) (n int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), sql, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *rig) credential(id uuid.UUID, credential string, removed bool, at time.Time) {
	r.t.Helper()
	if err := pgx.BeginFunc(r.t.Context(), r.pool, func(tx pgx.Tx) error {
		return r.notices.CredentialChanged(r.t.Context(), tx, id, credential, removed, at)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) signInAccount(id uuid.UUID, removed bool, at time.Time) {
	r.t.Helper()
	if err := pgx.BeginFunc(r.t.Context(), r.pool, func(tx pgx.Tx) error {
		return r.notices.SignInAccountChanged(r.t.Context(), tx, id, removed, at)
	}); err != nil {
		r.t.Fatal(err)
	}
}

// sent sends what is due and answers what SkyNotify took, sorted by type.
func (r *rig) sent() []request {
	r.t.Helper()
	if _, err := r.worker.Pass(r.t.Context(), 100); err != nil {
		r.t.Fatal(err)
	}
	out := r.sky.sent
	r.sky.sent = nil
	kind := func(q request) string { return q.Type + q.Template }
	slices.SortStableFunc(out, func(a, b request) int { return cmp.Compare(kind(b), kind(a)) })
	return out
}

func (r *rig) metric(line string) {
	r.t.Helper()
	if text := r.notices.Prometheus(); !strings.Contains(text, line+"\n") {
		r.t.Fatalf("no %q in\n%s", line, text)
	}
}

func (r *rig) nothing(why string) {
	r.t.Helper()
	if got := r.sent(); len(got) != 0 {
		r.t.Fatalf("%s: told %+v", why, got)
	}
}

// waitForLock returns once what (done when it ends) waits for a lock.
func (r *rig) waitForLock(what string, done <-chan struct{}) {
	r.t.Helper()
	for r.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		select {
		case <-done:
			r.t.Fatalf("%s did not wait", what)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// alert checks that q is a security alert to person with title, in the inbox
// and by e-mail to the address SkyNotify reads.
func (r *rig) alert(q request, person uuid.UUID, title string) {
	r.t.Helper()
	if q.path != "/v1/notifications" || q.Type != "account.security-alert" || len(q.Recipients) != 1 || q.Recipients[0].Sub != person ||
		q.Recipients[0].Email != "" || !slices.Equal(q.Recipients[0].Channels, []string{"email", "inbox"}) {
		r.t.Fatalf("not an alert to the person: %s", q.body)
	}
	if q.Variables["EventTitle"] != title || q.Variables["EventDetail"] == "" || q.Variables["OccurredAt"] != "22.12.2026 16:20" || len(q.Variables) != 3 {
		r.t.Fatalf("variables %+v, want the title %q", q.Variables, title)
	}
	if strings.Contains(q.body, "@") {
		r.t.Fatalf("an address in %s", q.body)
	}
}

func TestCredentialEventIsTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.credential(id, "password", false, r.now)
	r.credential(id, "webauthn-passwordless", false, r.now)
	r.credential(id, "otp", true, r.now)
	// Each is its own notice, however close together.
	got := r.sent()
	if len(got) != 3 {
		t.Fatalf("told %d times", len(got))
	}
	titles := []string{"Yeni parola belirlendi", "Geçiş anahtarı eklendi", "Doğrulama uygulaması kaldırıldı"}
	for _, q := range got {
		r.alert(q, id, q.Variables["EventTitle"])
		if !slices.Contains(titles, q.Variables["EventTitle"]) || !strings.HasPrefix(q.key, "core-mail-outbox:security_notice:") {
			t.Fatalf("told %+v", q)
		}
		titles = slices.DeleteFunc(titles, func(title string) bool { return title == q.Variables["EventTitle"] })
	}
	r.metric(`skylab_security_notices_total{type="account.security-alert",result="queued"} 3`)
	r.metric(`skylab_security_notices_total{type="account.security-alert",result="sent"} 3`)
	r.nothing("a second pass")
}

func (r *rig) console(event string, id uuid.UUID, what identity.AccountChange, at time.Time) {
	r.t.Helper()
	if again, err := r.notices.ConsoleChanged(r.t.Context(), event, id, what, at); again || err != nil {
		r.t.Fatalf("again %t, %v", again, err)
	}
}

func TestConsoleChangeIsToldOnce(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	// Two cores read the same event at once, and one of them again after
	// the notice has gone.
	var both sync.WaitGroup
	var first atomic.Int32
	for range 2 {
		both.Go(func() {
			again, err := r.notices.ConsoleChanged(t.Context(), "e1", id, identity.AccountChangePassword, r.now)
			if err != nil {
				t.Error(err)
			}
			if !again {
				first.Add(1)
			}
		})
	}
	both.Wait()
	if n := first.Load(); n != 1 {
		t.Fatalf("%d of two readings were the first", n)
	}
	got := r.sent()
	if len(got) != 1 {
		t.Fatalf("told %d times", len(got))
	}
	r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
	if detail := got[0].Variables["EventDetail"]; detail != "Parolan yönetici tarafından yenilendi." {
		t.Fatalf("told %q", detail)
	}
	r.exec(`DELETE FROM account_security_notices`)
	if again, err := r.notices.ConsoleChanged(t.Context(), "e1", id, identity.AccountChangePassword, r.now); !again || err != nil {
		t.Fatalf("the same event: again %t, %v", again, err)
	}
	r.nothing("the same event")

	r.console("e2", id, identity.AccountChangeCredentialRemoved, r.now)
	got = r.sent()
	if len(got) != 1 || got[0].Variables["EventDetail"] != "Giriş yöntemlerinden biri yönetici tarafından kaldırıldı." {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
}

// An account linked or removed in the console is told once, and not to someone
// signing up or gone.
func TestConsoleSignInAccountIsTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	for what, want := range map[identity.AccountChange]string{
		identity.AccountChangeIdentityLinked:  "Hesabına yönetici tarafından bir giriş hesabı (Microsoft gibi) bağlandı, artık onunla da giriş yapılabilir.",
		identity.AccountChangeIdentityRemoved: "Hesabına bağlı giriş hesaplarından biri yönetici tarafından kaldırıldı.",
	} {
		event := string(what)
		r.console(event, id, what, r.now)
		got := r.sent()
		if len(got) != 1 || got[0].Variables["EventDetail"] != want {
			t.Fatalf("%s: told %+v", what, got)
		}
		r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
		if again, err := r.notices.ConsoleChanged(t.Context(), event, id, what, r.now); !again || err != nil {
			t.Fatalf("%s: the same event: again %t, %v", what, again, err)
		}
	}
	r.console("gone", uuid.New(), identity.AccountChangeIdentityLinked, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="no_account"} 1`)
	opened := r.now.Add(-14 * time.Minute)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.console("sign-up", id, identity.AccountChangeIdentityLinked, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 1`)
	r.nothing("nobody else is told")
}

func TestConsoleChangeNotTold(t *testing.T) {
	r := newRig(t)
	id, erased := r.person(oldPrimary, ""), r.person("silinen@example.test", "")
	r.exec(`UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now() WHERE id = $1`, erased)
	r.console("old", id, identity.AccountChangePassword, r.now.Add(-24*time.Hour-time.Second))
	r.metric(`skylab_security_notices_not_told_total{reason="too_old"} 1`)
	r.console("erased", erased, identity.AccountChangePassword, r.now)
	r.console("gone", uuid.New(), identity.AccountChangePassword, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="no_account"} 2`)
	opened := r.now.Add(-time.Minute)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.console("first password", id, identity.AccountChangePassword, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 1`)
	r.nothing("nobody is told")
}

// Keycloak not answering leaves the event to be read again.
func TestConsoleChangeWaitsForKeycloak(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.realm.err = errors.New("GET /users/" + id.String() + ": 503")
	if _, err := r.notices.ConsoleChanged(t.Context(), "e1", id, identity.AccountChangePassword, r.now); err == nil || strings.Contains(err.Error(), id.String()) {
		t.Fatalf("err = %v", err)
	}
	r.realm.err = nil
	r.console("e1", id, identity.AccountChangePassword, r.now)
	if got := r.sent(); len(got) != 1 {
		t.Fatalf("told %d times", len(got))
	}
}

// Whoever closed the account may have reset the password too: the e-mail
// goes alone.
func TestConsoleChangeOfAClosedAccount(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.console("e1", id, identity.AccountChangePassword, r.now)
	if got := r.sent(); len(got) != 1 || got[0].path != "/v1/mail_tasks/single" || got[0].To != oldPrimary {
		t.Fatalf("told %+v", got)
	}
}

func TestCredentialEventNotTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.credential(id, "other", false, r.now)
	r.credential(id, "password", true, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="other_credential"} 2`)
	r.credential(id, "password", false, r.now.Add(-24*time.Hour-time.Second))
	r.metric(`skylab_security_notices_not_told_total{reason="too_old"} 1`)

	// The sign-up sets the first password itself.
	opened := r.now.Add(-14 * time.Minute)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.credential(id, "password", false, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 1`)

	r.credential(uuid.New(), "password", false, r.now)
	client := r.person("", "")
	r.change(client, func(u *identity.AccountUser) { u.ServiceAccount = true })
	r.credential(client, "password", false, r.now)
	erased := r.person("silinen@example.test", "")
	r.exec(`UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now() WHERE id = $1`, erased)
	r.credential(erased, "password", false, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="no_account"} 3`)
	if n := r.count(`SELECT count(*) FROM mail_outbox`); n != 0 {
		t.Fatalf("%d rows queued", n)
	}
	r.nothing("nobody is told")

	// An account 15 minutes old is past its sign-up.
	opened = r.now.Add(-15 * time.Minute)
	r.credential(id, "password", false, r.now)
	if got := r.sent(); len(got) != 1 {
		t.Fatalf("told %d times", len(got))
	}
}

func TestSignInAccountEventIsTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	for removed, title := range map[bool]string{false: "Giriş hesabı bağlandı", true: "Giriş hesabı kaldırıldı"} {
		r.signInAccount(id, removed, r.now)
		got := r.sent()
		if len(got) != 1 {
			t.Fatalf("%s: told %d times", title, len(got))
		}
		r.alert(got[0], id, title)
	}
	r.nothing("a second pass")

	r.signInAccount(id, false, r.now.Add(-24*time.Hour-time.Second))
	r.metric(`skylab_security_notices_not_told_total{reason="too_old"} 1`)
	// The Microsoft account offered right after a sign-up is a part of it.
	opened := r.now.Add(-14 * time.Minute)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.signInAccount(id, false, r.now)
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 1`)
	r.nothing("an old link and a sign-up's")
}

func TestCredentialEventWaitsForKeycloak(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.realm.err = errors.New("GET /users/" + id.String() + ": 503")
	err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		return r.notices.CredentialChanged(t.Context(), tx, id, "password", false, r.now)
	})
	if err == nil || strings.Contains(err.Error(), id.String()) {
		t.Fatalf("err = %v", err)
	}
	r.realm.err = nil
	r.credential(id, "password", false, r.now)
	r.realm.err = errors.New("503")
	r.nothing("Keycloak cannot be read")
	r.metric(`skylab_security_notices_total{type="account.security-alert",result="failed"} 1`)
	r.realm.err = nil
	r.exec(`UPDATE mail_outbox SET next_attempt_at = now()`)
	r.sky.status = http.StatusServiceUnavailable
	r.nothing("SkyNotify is down")
	r.sky.status = http.StatusCreated
	r.exec(`UPDATE mail_outbox SET next_attempt_at = now()`)
	if got := r.sent(); len(got) != 1 {
		t.Fatalf("told %d times", len(got))
	}
}

func TestPrimaryEmailChange(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	r.nothing("the first comparison only records")

	r.setAddresses(id, " "+strings.ToUpper(oldPrimary), "")
	r.notices.TellAddressChanges(t.Context())
	r.nothing("the same address in capitals")

	r.setAddresses(id, newPrimary, "")
	// core's own row has the new address before the comparison (the
	// person's next token put it there): the old one is still told.
	r.exec(`UPDATE users SET email = $2 WHERE id = $1`, id, newPrimary)
	r.notices.TellAddressChanges(t.Context())
	r.notices.TellAddressChanges(t.Context())
	got := r.sent()
	if len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Birincil e-postan değişti")
	old := got[1]
	if old.path != "/v1/notifications" || old.Type != "account.primary-email-changed" || len(old.Recipients) != 1 ||
		old.Recipients[0].Sub != id || old.Recipients[0].Email != oldPrimary || len(old.Variables) != 2 ||
		old.Variables["OldEmail"] != oldPrimary || old.Variables["OccurredAt"] != "22.12.2026 16:20" {
		t.Fatalf("to the old address: %s", old.body)
	}
	if strings.Contains(old.body, newPrimary) {
		t.Fatalf("the old address is told the new one: %s", old.body)
	}
	r.metric(`skylab_security_notices_total{type="account.primary-email-changed",result="sent"} 1`)

	// The notice goes once it is sent, with the address on it.
	if _, _, err := r.store.Purge(t.Context(), mailoutbox.Retention); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM account_security_notices`); n != 0 {
		t.Fatalf("%d notices kept", n)
	}
}

func TestPersonalEmailChange(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	for _, step := range []struct{ primary, personal, title, detail string }{
		{oldPrimary, "kisisel@example.test", "Kişisel e-postan eklendi", ""},
		{oldPrimary, "baska@example.test", "Kişisel e-postan değişti", ""},
		{oldPrimary, "", "Kişisel e-postan kaldırıldı", ""},
		// Both at once is one notice, whose sentence says both.
		{newPrimary, newPrimary, "Birincil e-postan değişti", "eklendi"},
		{"ucuncu@example.test", "ucuncu@example.test", "Birincil e-postan değişti", "Hem birincil hem kişisel"},
		{oldPrimary, "", "Birincil e-postan değişti", "kaldırıldı"},
	} {
		before := r.realm.accounts[id].Email
		r.setAddresses(id, step.primary, step.personal)
		r.notices.TellAddressChanges(t.Context())
		got := r.sent()
		want := 1
		if before != step.primary {
			want = 2
		}
		if len(got) != want {
			t.Fatalf("%s: told %+v", step.title, got)
		}
		r.alert(got[0], id, step.title)
		if !strings.Contains(got[0].Variables["EventDetail"], step.detail) {
			t.Fatalf("%s: %q", step.title, got[0].Variables["EventDetail"])
		}
	}
	// No Personal e-mail is stored, only its digest.
	r.setAddresses(id, oldPrimary, "gizli@example.test")
	r.notices.TellAddressChanges(t.Context())
	if n := r.count(`SELECT count(*) FROM account_security_addresses a WHERE a::text LIKE '%gizli%' OR length(personal_email_digest) <> 64`); n != 0 {
		t.Fatal("the Personal e-mail is stored")
	}
}

func TestPreviousAddressNotTold(t *testing.T) {
	r := newRig(t)
	unknown, club := r.person("", ""), r.person("kisi@yildizskylab.com", "")
	r.notices.TellAddressChanges(t.Context())
	r.setAddresses(unknown, newPrimary, "")
	r.setAddresses(club, "kisi@example.test", "")
	r.notices.TellAddressChanges(t.Context())
	got := r.sent()
	if len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
	for _, q := range got {
		r.alert(q, q.Recipients[0].Sub, "Birincil e-postan değişti")
	}
	r.metric(`skylab_security_notices_not_told_total{reason="previous_address_unknown"} 1`)
	r.metric(`skylab_security_notices_not_told_total{reason="previous_address_shared"} 1`)
}

func TestAddressChangesRecordedNotTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())

	// A day without a whole comparison: SECURITY_NOTIFICATION was off, or
	// core was down.
	r.exec(`UPDATE account_security_comparison SET finished_at = now() - interval '25 hours'`)
	r.setAddresses(id, newPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	r.metric(`skylab_security_notices_not_told_total{reason="too_old"} 1`)

	// A sign-up, its account open or not: neither the person nor the
	// address they first gave.
	opened := r.now.Add(-10 * time.Minute)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.setAddresses(id, newPrimary, "kisisel@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.setAddresses(id, "ucuncu@example.test", "kisisel@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.setAddresses(id, newPrimary, "kisisel@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 3`)
	r.nothing("too long ago, or signing up")
	old := r.now.AddDate(-1, 0, 0)
	r.change(id, func(u *identity.AccountUser) { u.CreatedAt, u.Enabled = &old, true })

	// Keycloak unreadable: nothing is recorded, the next comparison tells.
	r.setAddresses(id, oldPrimary, "")
	r.realm.err = errors.New("503")
	r.notices.TellAddressChanges(t.Context())
	r.nothing("recorded and not told")
	r.realm.err = nil
	r.notices.TellAddressChanges(t.Context())
	if got := r.sent(); len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
}

// A disabled account's person is not told, but the address its Primary
// e-mail was is: somebody who closes an account and takes its address over
// must not go unseen.
func TestDisabledAccountsOldAddressIsTold(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.setAddresses(id, newPrimary, "kisisel@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.notices.TellAddressChanges(t.Context())
	got := r.sent()
	if len(got) != 1 || got[0].path != "/v1/mail_tasks/single" || got[0].Template != "account.primary-email-changed" || got[0].To != oldPrimary ||
		got[0].BodyVariables["OldEmail"] != oldPrimary || strings.Contains(got[0].body, newPrimary) {
		t.Fatalf("mailed %+v", got)
	}

	r.metric(`skylab_security_notices_not_told_total{reason="disabled"} 1`)

	// The Personal e-mail changed with it is told once the account is open.
	r.change(id, func(u *identity.AccountUser) { u.Enabled = true })
	r.notices.TellAddressChanges(t.Context())
	got = r.sent()
	if len(got) != 1 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Kişisel e-postan eklendi")

	// So is one changed alone.
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.setAddresses(id, newPrimary, "baska@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.nothing("closed")
	r.change(id, func(u *identity.AccountUser) { u.Enabled = true })
	r.notices.TellAddressChanges(t.Context())
	got = r.sent()
	if len(got) != 1 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Kişisel e-postan değişti")
	r.metric(`skylab_security_notices_not_told_total{reason="disabled"} 1`)

	// After a day without a whole comparison nobody is told, then or later.
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.exec(`UPDATE account_security_comparison SET finished_at = now() - interval '25 hours'`)
	r.setAddresses(id, oldPrimary, "kisisel@example.test")
	r.notices.TellAddressChanges(t.Context())
	r.change(id, func(u *identity.AccountUser) { u.Enabled = true })
	r.notices.TellAddressChanges(t.Context())
	r.nothing("too old")
	r.metric(`skylab_security_notices_not_told_total{reason="too_old"} 1`)
}

func TestMassAddressChange(t *testing.T) {
	r := newRig(t)
	var people []uuid.UUID
	for i := range maxTold + 1 {
		people = append(people, r.person(fmt.Sprintf("kisi%d@example.test", i), "kisisel@example.test"))
	}
	r.notices.TellAddressChanges(t.Context())
	// Keycloak answers no Personal e-mail any more. One account is disabled:
	// it counts for its old address, which would be told.
	for i, id := range people {
		r.setAddresses(id, fmt.Sprintf("kisi%d@example.test", i), "")
	}
	r.change(people[0], func(u *identity.AccountUser) { u.Enabled = false })
	r.setAddresses(people[0], newPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	if told := previousOf(r.sent()); !slices.Equal(told, []string{"kisi0@example.test"}) {
		t.Fatalf("told the old addresses %q", told)
	}
	r.metric(`skylab_security_notices_not_told_total{reason="mass_change"} 51`)
	if !slices.ContainsFunc(r.logs, func(line string) bool { return strings.Contains(line, "51 people") }) {
		t.Fatalf("logged %q", r.logs)
	}
	// One fewer is told: the disabled account's Personal e-mail is not.
	r.setAddresses(people[0], newPrimary, "kisisel@example.test")
	for i, id := range people[1:] {
		r.setAddresses(id, fmt.Sprintf("kisi%d@example.test", i+1), "kisisel@example.test")
	}
	r.notices.TellAddressChanges(t.Context())
	if got := r.sent(); len(got) != maxTold {
		t.Fatalf("told %d", len(got))
	}
}

// Many changes at once do not hide one of them: the old addresses are told,
// the oldest accounts' first, up to a bound.
func TestMassAddressChangeTellsTheOldAddresses(t *testing.T) {
	r := newRig(t)
	var people []uuid.UUID
	for i := range maxOldTold + 1 {
		people = append(people, r.person(fmt.Sprintf("kisi%d@example.test", i), ""))
	}
	// One that Keycloak does not date counts as old, one signing up not at
	// all.
	r.change(people[0], func(u *identity.AccountUser) { u.CreatedAt = nil })
	newest := r.now.Add(-time.Hour)
	r.change(people[1], func(u *identity.AccountUser) { u.CreatedAt = &newest })
	signing, opened := r.person("kaydolan@example.test", ""), r.now.Add(-time.Minute)
	r.change(signing, func(u *identity.AccountUser) { u.CreatedAt = &opened })
	r.notices.TellAddressChanges(t.Context())
	r.setAddresses(signing, "kaydolan2@example.test", "")
	for i, id := range people {
		r.setAddresses(id, fmt.Sprintf("yeni%d@example.test", i), "")
	}
	r.notices.TellAddressChanges(t.Context())
	r.metric(fmt.Sprintf(`skylab_security_notices_not_told_total{reason="mass_change"} %d`, maxOldTold+1))
	r.metric(`skylab_security_notices_not_told_total{reason="sign_up"} 1`)
	if n := r.count(`SELECT count(*) FROM account_security_notices WHERE previous_email IS NULL`); n != 0 {
		t.Fatalf("%d people told", n)
	}
	if n := r.count(`SELECT count(DISTINCT previous_email) FROM account_security_notices`); n != maxOldTold {
		t.Fatalf("%d old addresses told", n)
	}
	if n := r.count(`SELECT count(*) FROM account_security_notices WHERE user_id = ANY($1)`, []uuid.UUID{people[1], signing}); n != 0 {
		t.Fatal("the newest account's old address is told before an older one's")
	}
	// Recorded all the same: the next comparison finds nothing.
	r.notices.TellAddressChanges(t.Context())
	if n := r.count(`SELECT count(*) FROM account_security_notices`); n != maxOldTold {
		t.Fatalf("%d notices after a second comparison", n)
	}
}

// An administrator's change through core is told once, as theirs, whenever
// the user sync looks: before the write, during it, or with a page of
// Keycloak's read before it.
func TestAdministratorsAddressChangeIsToldOnce(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, oldPrimary)
	r.notices.TellAddressChanges(t.Context())
	before := identity.AccountAddresses{Primary: oldPrimary, Personal: oldPrimary}
	after := identity.AccountAddresses{Primary: newPrimary, Personal: newPrimary}

	r.realm.paged = func() {
		r.realm.paged = nil
		// The page holds the old addresses; the change happens now.
		r.notices.HoldAddresses(t.Context(), id, before)
		r.setAddresses(id, newPrimary, newPrimary)
		r.notices.TellAddressChanges(t.Context())
		r.notices.AccountChanged(t.Context(), id, identity.AccountChangeBothEmails, &identity.AddressChange{Before: before, After: after})
	}
	r.notices.TellAddressChanges(t.Context())
	r.notices.TellAddressChanges(t.Context())
	got := r.sent()
	if len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
	if got[0].Variables["EventDetail"] != "Kişisel ve birincil e-postan yönetici tarafından değiştirildi." ||
		got[1].Type != "account.primary-email-changed" || got[1].Recipients[0].Email != oldPrimary {
		t.Fatalf("told %+v", got)
	}

	// core stopped between the write and the notice: the hold ends and the
	// comparison tells the change.
	r.notices.HoldAddresses(t.Context(), id, after)
	r.setAddresses(id, oldPrimary, newPrimary)
	r.notices.TellAddressChanges(t.Context())
	r.nothing("held")
	r.exec(`UPDATE account_security_addresses SET held_until = now() - interval '1 second'`)
	r.notices.TellAddressChanges(t.Context())
	if got := r.sent(); len(got) != 2 || got[0].Variables["EventTitle"] != "Birincil e-postan değişti" {
		t.Fatalf("told %+v", got)
	}
}

// The person changed their addresses, and an administrator changed them again
// before the comparison saw it: nothing of the first change is lost.
func TestAdministratorsChangeOverAnUntoldOne(t *testing.T) {
	const between = "ara@example.test"
	for name, c := range map[string]struct {
		own, admin identity.AccountAddresses
		// toOld are the old addresses told at once, and then the title and
		// the old address the comparison tells.
		toOld              []string
		title, comparedOld string
	}{
		"the Primary e-mail": {
			own:   identity.AccountAddresses{Primary: between},
			admin: identity.AccountAddresses{Primary: newPrimary},
			toOld: []string{between, oldPrimary},
		},
		"the Primary e-mail, back to the recorded one": {
			own:   identity.AccountAddresses{Primary: between},
			admin: identity.AccountAddresses{Primary: oldPrimary},
			toOld: []string{between},
		},
		"the Personal e-mail": {
			own:   identity.AccountAddresses{Primary: between},
			admin: identity.AccountAddresses{Primary: between, Personal: "kisisel@example.test"},
			title: "Birincil e-postan değişti", comparedOld: oldPrimary,
		},
		"the Primary e-mail, the Personal one the person's": {
			own:   identity.AccountAddresses{Primary: oldPrimary, Personal: "kisisel@example.test"},
			admin: identity.AccountAddresses{Primary: newPrimary, Personal: "kisisel@example.test"},
			toOld: []string{oldPrimary}, title: "Kişisel e-postan eklendi",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.person(oldPrimary, "")
			r.notices.TellAddressChanges(t.Context())
			r.setAddresses(id, c.own.Primary, c.own.Personal)
			r.notices.HoldAddresses(t.Context(), id, c.own)
			r.setAddresses(id, c.admin.Primary, c.admin.Personal)
			r.notices.AccountChanged(t.Context(), id, identity.AccountChangeBothEmails, &identity.AddressChange{Before: c.own, After: c.admin})
			got := r.sent()
			r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
			if told := previousOf(got[1:]); !slices.Equal(told, c.toOld) {
				t.Fatalf("told the old addresses %q, want %q", told, c.toOld)
			}
			r.notices.TellAddressChanges(t.Context())
			r.notices.TellAddressChanges(t.Context())
			got = r.sent()
			if c.title == "" {
				if len(got) != 0 {
					t.Fatalf("told again %+v", got)
				}
				return
			}
			r.alert(got[0], id, c.title)
			if told := strings.Join(previousOf(got[1:]), " "); told != c.comparedOld {
				t.Fatalf("the comparison told the old addresses %q, want %q", told, c.comparedOld)
			}
		})
	}
}

// previousOf is the old addresses told, sorted.
func previousOf(sent []request) []string {
	var told []string
	for _, q := range sent {
		told = append(told, q.Variables["OldEmail"]+q.BodyVariables["OldEmail"])
	}
	slices.Sort(told)
	return told
}

// Without a record the administrator's change is all there is to tell, and
// the record is what Keycloak now holds.
func TestAdministratorsChangeWithoutARecord(t *testing.T) {
	r := newRig(t)
	r.notices.TellAddressChanges(t.Context())
	id := r.person(newPrimary, "kisisel@example.test")
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangePrimaryEmail, &identity.AddressChange{
		Before: identity.AccountAddresses{Primary: oldPrimary, Personal: "kisisel@example.test"},
		After:  identity.AccountAddresses{Primary: newPrimary, Personal: "kisisel@example.test"}})
	got := r.sent()
	if len(got) != 2 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
	if told := previousOf(got[1:]); !slices.Equal(told, []string{oldPrimary}) {
		t.Fatalf("told the old addresses %q", told)
	}
	r.notices.TellAddressChanges(t.Context())
	r.nothing("the comparison finds the same addresses")
}

// The comparison is telling the person's own change while the administrator's
// is written: the old address is told once.
func TestAdministratorsChangeWaitsForTheComparison(t *testing.T) {
	const between = "ara@example.test"
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	comparison, err := r.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = comparison.Rollback(context.Background()) }()
	if _, err := comparison.Exec(t.Context(), `UPDATE account_security_addresses SET primary_email = $2 WHERE user_id = $1`, id, between); err != nil {
		t.Fatal(err)
	}
	r.setAddresses(id, newPrimary, "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.notices.AccountChanged(t.Context(), id, identity.AccountChangePrimaryEmail, &identity.AddressChange{
			Before: identity.AccountAddresses{Primary: between}, After: identity.AccountAddresses{Primary: newPrimary}})
	}()
	r.waitForLock("an administrator's change", done)
	if err := comparison.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	got := r.sent()
	if told := previousOf(got[1:]); !slices.Equal(told, []string{between}) {
		t.Fatalf("told the old addresses %q", told)
	}
}

func TestAdministratorsChanges(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangePassword, nil)
	got := r.sent()
	if len(got) != 1 {
		t.Fatalf("told %+v", got)
	}
	r.alert(got[0], id, "Bir yönetici hesabını değiştirdi")
	if got[0].Variables["EventDetail"] != "Parolan yönetici tarafından yenilendi." {
		t.Fatalf("told %+v", got[0].Variables)
	}

	// The request ended: the change is made, so it is still told.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	r.notices.AccountChanged(ended, id, identity.AccountChangePasskeyRemoved, nil)
	if got := r.sent(); len(got) != 1 {
		t.Fatalf("told %+v", got)
	}

	// The queue cannot be written: counted, with no error to the caller.
	r.exec(`ALTER TABLE account_security_notices RENAME TO away`)
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangePassword, nil)
	r.exec(`ALTER TABLE away RENAME TO account_security_notices`)
	r.metric(`skylab_security_notices_not_told_total{reason="not_queued"} 1`)
	r.nothing("not queued")
	if n := r.count(`SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`); n != 0 {
		t.Fatalf("%d rows without a notice", n)
	}
}

// SkyNotify sends a disabled person no Notification: they get the e-mail
// alone.
func TestClosedAccountGetsTheMailAlone(t *testing.T) {
	r := newRig(t)
	id := r.person(oldPrimary, "")
	r.change(id, func(u *identity.AccountUser) { u.Enabled = false })
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangeClosed, nil)
	got := r.sent()
	if len(got) != 1 {
		t.Fatalf("told %+v", got)
	}
	q := got[0]
	if q.path != "/v1/mail_tasks/single" || q.Template != "account.security-alert" || q.To != oldPrimary ||
		!strings.HasPrefix(q.key, "core-mail-outbox:security_notice:") ||
		q.BodyVariables["EventTitle"] != "Bir yönetici hesabını değiştirdi" || q.BodyVariables["EventDetail"] != "Hesabın yönetici tarafından kapatıldı." {
		t.Fatalf("mailed %s", q.body)
	}

	// The old address too.
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangePrimaryEmail, &identity.AddressChange{
		Before: identity.AccountAddresses{Primary: oldPrimary}, After: identity.AccountAddresses{Primary: newPrimary}})
	r.setAddresses(id, newPrimary, "")
	got = r.sent()
	if len(got) != 2 || got[0].To != newPrimary || got[1].To != oldPrimary || got[1].Template != "account.primary-email-changed" ||
		got[1].path != "/v1/mail_tasks/single" || strings.Contains(got[1].body, newPrimary) {
		t.Fatalf("mailed %+v", got)
	}

	// An address nobody proved gets none, as with SkyNotify's Notifications.
	r.change(id, func(u *identity.AccountUser) { u.EmailVerified = false })
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangeClosed, nil)
	r.nothing("an unproven address")
	r.metric(`skylab_security_notices_total{type="account.security-alert",result="skipped"} 1`)

	r.change(id, func(u *identity.AccountUser) { u.Enabled = true })
	r.notices.AccountChanged(t.Context(), id, identity.AccountChangeOpened, nil)
	if got := r.sent(); len(got) != 1 || got[0].path != "/v1/notifications" {
		t.Fatalf("told %+v", got)
	}
}

// A person erased, or gone from Keycloak, before the notice went is not
// told; a notice that waited two days is given up.
func TestNoticesThatNoLongerGo(t *testing.T) {
	r := newRig(t)
	erased, gone, late := r.person("silinen@example.test", ""), r.person("giden@example.test", ""), r.person("bekleyen@example.test", "")
	for _, id := range []uuid.UUID{erased, gone} {
		r.credential(id, "password", false, r.now)
	}
	r.exec(`UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now() WHERE id = $1`, erased)
	delete(r.realm.accounts, gone)
	r.nothing("nobody to tell")
	r.metric(`skylab_security_notices_total{type="account.security-alert",result="skipped"} 2`)

	r.credential(late, "password", false, r.now)
	r.exec(`UPDATE mail_outbox SET created_at = now() - interval '49 hours' WHERE done_at IS NULL`)
	r.credential(late, "otp", false, r.now)
	r.exec(`DELETE FROM account_security_notices WHERE change = 'authenticator_added'`)
	expired, _, err := r.store.Purge(t.Context(), mailoutbox.Retention)
	if err != nil || expired != 1 {
		t.Fatalf("%d expired: %v", expired, err)
	}
	if n := r.count(`SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`) + r.count(`SELECT count(*) FROM account_security_notices`); n != 0 {
		t.Fatalf("%d left waiting", n)
	}
}

// A core of before these tables erases a person and leaves their addresses:
// the clean-up of the next one deletes them, on or off.
func TestNoAddressOfAnErasedPersonIsKept(t *testing.T) {
	r := newRig(t)
	active, pending, erased := r.person("acik@example.test", ""), r.person("bekleyen@example.test", ""), r.person("silinen@example.test", "")
	r.notices.TellAddressChanges(t.Context())
	r.exec(`UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now() WHERE id IN ($1, $2)`, pending, erased)
	r.exec(`UPDATE users SET account_state = 'anonymized', anonymized_at = now() WHERE id = $1`, erased)
	if _, _, err := r.store.Purge(t.Context(), mailoutbox.Retention); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM account_security_addresses WHERE user_id = ANY($1)`, []uuid.UUID{pending, erased}); n != 0 {
		t.Fatalf("%d erased people's addresses kept", n)
	}
	if n := r.count(`SELECT count(*) FROM account_security_addresses WHERE user_id = $1`, active); n != 1 {
		t.Fatal("an active person's addresses are gone")
	}
}

// The comparison standing still shows, whatever stops it.
func TestComparisonMetrics(t *testing.T) {
	r := newRig(t)
	r.metric(`skylab_security_notices_enabled 1`)
	r.metric(`skylab_security_notices_last_comparison_timestamp_seconds 0`)
	r.metric(`skylab_security_notices_comparison_failures_total 0`)
	r.person(oldPrimary, "")
	r.notices.TellAddressChanges(t.Context())
	r.metric(fmt.Sprintf(`skylab_security_notices_last_comparison_timestamp_seconds %d`, r.count(`SELECT floor(extract(epoch FROM finished_at))::bigint FROM account_security_comparison`)))

	// The time is the database's, so it is known however long ago the last
	// one was and whichever core ended it, also while Keycloak cannot be read.
	r.exec(`UPDATE account_security_comparison SET finished_at = to_timestamp(1766409600)`)
	r.realm.err = errors.New("503")
	r.notices.TellAddressChanges(t.Context())
	r.metric(`skylab_security_notices_last_comparison_timestamp_seconds 1766409600`)
	r.metric(`skylab_security_notices_comparison_failures_total 1`)
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "were not compared") {
		t.Fatalf("logged %q", r.logs)
	}

	// Core stopping is no failure.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	r.notices.TellAddressChanges(stopped)
	r.metric(`skylab_security_notices_comparison_failures_total 1`)
}

func TestNewNeedsKeycloakAndSkyNotify(t *testing.T) {
	pool := &pgxpool.Pool{}
	sky := &mail.SkyNotify{BaseURL: "https://notify.invalid", Tokens: mail.StaticToken("test")}
	for name, make := range map[string]func() (*Notices, error){
		"no Keycloak":  func() (*Notices, error) { return New(pool, nil, sky, true, nil) },
		"no SkyNotify": func() (*Notices, error) { return New(pool, &realm{}, nil, true, nil) },
		"no address":   func() (*Notices, error) { return New(pool, &realm{}, &mail.SkyNotify{URLMissing: true}, true, nil) },
	} {
		if n, err := make(); err == nil || n != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var off *Notices
	if off.Prometheus() != "" {
		t.Error("metrics without notices")
	}
}

// An address written while the person's account is being erased waits for the
// erasure and is then not written, whether core had a record of it or not. It
// waits for the account's row before it takes the record's, as the erasure
// does, so the two never wait for each other.
func TestNoAddressOutlivesAnErasure(t *testing.T) {
	r := newRig(t)
	r.notices.TellAddressChanges(t.Context())
	addresses := identity.AccountAddresses{Primary: oldPrimary}
	for name, write := range map[string]func(uuid.UUID){
		"an administrator's hold": func(id uuid.UUID) { r.notices.HoldAddresses(t.Context(), id, addresses) },
		"an administrator's change": func(id uuid.UUID) {
			r.notices.AccountChanged(t.Context(), id, identity.AccountChangePrimaryEmail, &identity.AddressChange{Before: addresses, After: identity.AccountAddresses{Primary: newPrimary}})
		},
		"the comparison": func(uuid.UUID) { r.notices.TellAddressChanges(t.Context()) },
	} {
		for _, recorded := range []bool{false, true} {
			id := r.person(uuid.NewString()+"@example.test", "")
			if recorded {
				r.notices.TellAddressChanges(t.Context())
				r.setAddresses(id, uuid.NewString()+"@example.test", "")
			}
			erasure, err := r.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = erasure.Rollback(context.Background()) }()
			if _, err := erasure.Exec(t.Context(), `UPDATE users SET account_state = 'deletion_pending', deletion_requested_at = now() WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				write(id)
			}()
			r.waitForLock(name, done)
			if _, err := erasure.Exec(t.Context(), `SET LOCAL lock_timeout = '200ms'`); err != nil {
				t.Fatal(err)
			}
			if _, err := erasure.Exec(t.Context(), `DELETE FROM account_security_addresses WHERE user_id = $1`, id); err != nil {
				t.Fatalf("%s, recorded %v: holds the record while it waits for the account: %v", name, recorded, err)
			}
			if err := erasure.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			<-done
			if n := r.count(`SELECT (SELECT count(*) FROM account_security_addresses WHERE user_id = $1) + (SELECT count(*) FROM account_security_notices WHERE user_id = $1)`, id); n != 0 {
				t.Fatalf("%s, recorded %v: left %d rows of the erased person", name, recorded, n)
			}
		}
	}
}
