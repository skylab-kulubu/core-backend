package membership_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// renewalDesk is the renewal mail of a club, its SkyNotify and what the
// announcements know: whose the addresses are, who turned them off and which
// address an account has without having verified it.
type renewalDesk struct {
	*club
	*membership.Renewals
	book     *addressBook
	closed   map[uuid.UUID]bool
	unproven map[string]bool
	down     error
	audit    *teamaudit.Memory
	yk       uuid.UUID
	sent     []renewalLetter
	answer   error
}

type renewalLetter struct {
	key  string
	to   mail.NotificationRecipient
	vars map[string]any
}

func (d *renewalDesk) Accounts(_ context.Context, accounts []uuid.UUID) (map[uuid.UUID]membership.Reader, error) {
	out := map[uuid.UUID]membership.Reader{}
	for _, id := range accounts {
		if _, twice := out[id]; twice {
			d.t.Errorf("%s asked twice", id)
		}
		out[id] = d.reader(id)
	}
	return out, d.down
}

func (d *renewalDesk) Addresses(ctx context.Context, addresses []string) (map[string]membership.Reader, error) {
	out := map[string]membership.Reader{}
	for _, address := range addresses {
		if _, twice := out[address]; twice {
			d.t.Errorf("%s asked twice", address)
		}
		out[address] = membership.Reader{Taken: d.unproven[address]}
		if id, ok, _ := d.book.Owner(ctx, address); ok {
			out[address] = d.reader(id)
		}
	}
	return out, d.down
}

func (d *renewalDesk) reader(id uuid.UUID) membership.Reader {
	if d.closed[id] {
		return membership.Reader{Account: id, OptedOut: true}
	}
	return membership.Reader{Account: id, Allowed: true, UnsubscribeURL: "https://api.example.test/u/" + id.String()}
}

func (d *renewalDesk) ClubMembershipRenewal(_ context.Context, key string, to mail.NotificationRecipient, vars map[string]any) error {
	d.sent = append(d.sent, renewalLetter{key, to, maps.Clone(vars)})
	return d.answer
}

func newRenewalDesk(t *testing.T) *renewalDesk {
	t.Helper()
	d := &renewalDesk{club: newClub(t), book: &addressBook{owners: map[string]uuid.UUID{}}, closed: map[uuid.UUID]bool{},
		unproven: map[string]bool{}, audit: teamaudit.NewMemory()}
	policy := authz.DefaultPolicy()
	policy.ClubMembership = true
	d.Renewals = &membership.Renewals{Store: d.store, Authz: authz.NewAuthorizer(policy), Audit: d.audit, Readers: d,
		Addresses: d.book, Mail: d, Logf: t.Logf}
	d.yk = d.person("yk")
	return d
}

func (d *renewalDesk) preview(want membership.Renewal) membership.Renewal {
	d.t.Helper()
	got, err := d.Preview(d.t.Context(), board(d.yk))
	if err != nil {
		d.t.Fatal(err)
	}
	counts := got
	counts.Year, counts.Previous, counts.Last = membership.Year{}, membership.Year{}, nil
	if counts != want {
		d.t.Fatalf("preview %+v, want %+v", counts, want)
	}
	return got
}

func (d *renewalDesk) send(by uuid.UUID, seen *time.Time, key string) (membership.RenewalSent, bool, error) {
	ctx := teamaudit.WithActor(d.t.Context(), teamaudit.Actor{ID: by, Basis: teamaudit.BasisPrivileged})
	return d.Send(ctx, board(by), membership.RenewalRequest{SeenLast: seen, RequestKey: key})
}

// pass sends what waits, whenever it is due, and answers with it and how much
// still waits.
func (d *renewalDesk) pass() ([]renewalLetter, int) {
	d.t.Helper()
	d.sent = nil
	d.exec(`UPDATE mail_outbox SET next_attempt_at = now(), claimed_until = NULL WHERE done_at IS NULL`)
	worker := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(d.pool), map[mailoutbox.Kind]mailoutbox.Deliverer{mailoutbox.KindClubMembershipRenewal: d.Renewals}, d.t.Logf)
	if _, err := worker.Pass(d.t.Context(), 100); err != nil {
		d.t.Fatal(err)
	}
	var left int
	if err := d.pool.QueryRow(d.t.Context(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`).Scan(&left); err != nil {
		d.t.Fatal(err)
	}
	return d.sent, left
}

// mailed checks that a pass mails exactly these accounts and addresses.
func (d *renewalDesk) mailed(when string, want ...string) []renewalLetter {
	d.t.Helper()
	letters, left := d.pass()
	var got []string
	for _, l := range letters {
		if l.to.Sub != uuid.Nil {
			got = append(got, l.to.Sub.String())
		} else {
			got = append(got, l.to.Email)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || left != 0 {
		d.t.Fatalf("%s: mailed %v and %d wait, want %v", when, got, left, want)
	}
	return letters
}

// paid records a payment of the year, on an account or an address.
func (d *renewalDesk) paid(year uuid.UUID, who any) membership.Membership {
	d.t.Helper()
	e := membership.Entry{SeasonID: year, RecordedBy: d.yk}
	switch who := who.(type) {
	case uuid.UUID:
		e.UserID = who
	case string:
		e.Name, e.Email = "Üye Kişi", who+"@posta.test"
	}
	return d.record(e)
}

func TestWhoIsAskedToRenew(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)

	stays, renews, closed, cancelled, erased, later := d.person("kalan"), d.person("yenileyen"), d.person("kapatan"), d.person("iptal"), d.person("silinen"), d.person("sonradan")
	elsewhere, leaving, twice := d.person("adresle"), d.person("ayrilan"), d.person("ikikez")
	for _, id := range []uuid.UUID{stays, renews, closed, erased, elsewhere, leaving, twice} {
		d.paid(last, id)
	}
	if _, err := d.store.Cancel(t.Context(), d.paid(last, cancelled).ID, d.yk); err != nil {
		t.Fatal(err)
	}
	d.exec(`UPDATE club_memberships SET user_id = NULL, linked_at = NULL, link_source = NULL, erased_at = now() WHERE user_id = $1`, erased)
	d.closed[closed] = true
	// Without an account: one that stays so, one that renews, one whose
	// address an account has not verified, and one whose address became an
	// account's.
	for _, address := range []string{"hesapsiz", "hesapsizyenileyen", "kaniti-yok", "sonradan", "ikikez"} {
		d.paid(last, address)
	}
	d.unproven["kaniti-yok@posta.test"] = true
	d.book.verify("sonradan@posta.test", later)
	d.book.verify("ikikez@posta.test", twice)
	d.book.verify("adresle@posta.test", elsewhere)

	next := d.season("2027")
	if _, _, err := d.store.SetYear(t.Context(), next, membership.YearSettings{StartsOn: "2027-10-01", EndsOn: "2028-09-30", FeeKurus: 2500, PaymentNote: "Kulüp odasında\r\nIBAN: TR00"}, d.yk); err != nil {
		t.Fatal(err)
	}

	// To its last second the year is this one, and there is none before it.
	d.at("2027-09-30T23:59:59+03:00")
	if _, err := d.Preview(t.Context(), board(d.yk)); !errors.Is(err, membership.ErrRenewalNoPreviousYear) {
		t.Fatalf("on the last day: %v", err)
	}
	if _, _, err := d.send(d.yk, nil, ""); !errors.Is(err, membership.ErrRenewalNoPreviousYear) {
		t.Fatalf("sent on the last day: %v", err)
	}
	d.at("2027-10-01T00:00:00+03:00")
	d.paid(next, renews)
	d.paid(next, "hesapsizyenileyen")
	d.paid(next, "adresle")
	d.paid(next, d.person("yeni"))
	d.exec(`INSERT INTO account_deletion_requests (id, subject_id) VALUES ($1, $2)`, uuid.New(), leaving)

	// kalan, sonradan, ikikez and hesapsiz.
	want := membership.Renewal{Recipients: 4, WithoutAccount: 1, Renewed: 3, OptedOut: 1, Unreachable: 2}
	got := d.preview(want)
	if got.Year.SeasonID != next || got.Previous.SeasonID != last || got.Last != nil {
		t.Fatalf("preview %+v", got)
	}
	// The year, its first day and looking at it send nothing.
	d.mailed("before anybody sends it")

	sent, replayed, err := d.send(d.yk, nil, "bir")
	if err != nil || replayed || sent.People != 4 {
		t.Fatalf("sent %+v, %v, %v", sent, replayed, err)
	}
	// One by one.
	var apart time.Duration
	if err := d.pool.QueryRow(t.Context(), `SELECT max(next_attempt_at) - min(next_attempt_at) FROM mail_outbox`).Scan(&apart); err != nil || apart != 3*membership.RenewalMailEvery {
		t.Fatalf("%v between the first and the last, %v", apart, err)
	}
	if got := d.preview(membership.Renewal{Waiting: 4, Renewed: 3, OptedOut: 1, Unreachable: 2}); got.Last == nil || !got.Last.At.Equal(sent.At) || got.Last.People != 4 {
		t.Fatalf("last sent %+v", got.Last)
	}
	letters := d.mailed("sent", stays.String(), later.String(), twice.String(), "hesapsiz@posta.test")
	for _, l := range letters {
		if want := map[string]any{"YearLabel": "2027–2028", "PreviousYearLabel": "2026–2027", "Amount": "25 TL", "PaymentLines": []string{"Kulüp odasında", "IBAN: TR00"}}; !reflect.DeepEqual(l.vars, want) {
			t.Errorf("says %v, want %v", l.vars, want)
		}
		switch l.to.Sub {
		case uuid.Nil:
			if l.to.UnsubscribeURL != "" || l.to.Name != "Üye Kişi" {
				t.Errorf("without an account %+v", l.to)
			}
		case later:
			if !slices.Equal(l.to.AccountAddresses, []string{"sonradan@posta.test"}) || l.to.Email != "" || l.to.Name != "" {
				t.Errorf("the address of an account %+v", l.to)
			}
			fallthrough
		default:
			if !strings.HasSuffix(l.to.UnsubscribeURL, l.to.Sub.String()) {
				t.Errorf("no way out: %+v", l.to)
			}
		}
	}
	rows := d.audit.Rows()
	if len(rows) != 1 || rows[0].Action != teamaudit.ActionMembershipRenewalMail || rows[0].Actor.ID != d.yk || rows[0].Outcome != teamaudit.OutcomeOK ||
		*rows[0].After.RenewalMail != (teamaudit.RenewalMailInfo{SeasonID: next.String(), People: 4}) {
		t.Fatalf("audit %+v", rows)
	}
}

// Each sending goes once to everybody who has not renewed by then: again to
// who was mailed before, never twice for one sending.
func TestTheRenewalMailIsSentAgain(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)
	next := d.year("2027", "2027-10-01", "2028-09-30", d.yk)
	ayse, mert, elif, can := d.person("ayse"), d.person("mert"), d.person("elif"), d.person("can")
	for _, id := range []uuid.UUID{ayse, mert, elif} {
		d.paid(last, id)
	}
	wrong := d.paid(last, "yanlis")
	d.at("2027-10-03T10:00:00+03:00")

	for name, p := range map[string]authz.Principal{
		"DK":        {ID: can.String(), Groups: []string{"/DK"}},
		"a member":  {ID: can.String()},
		"a service": {ID: can.String(), Groups: []string{"/YK"}, ServiceAccount: true},
	} {
		if _, err := d.Preview(t.Context(), p); !errors.Is(err, membership.ErrForbidden) {
			t.Errorf("%s looks: %v", name, err)
		}
		if _, _, err := d.Send(t.Context(), p, membership.RenewalRequest{}); !errors.Is(err, membership.ErrForbidden) {
			t.Errorf("%s sends: %v", name, err)
		}
	}

	first, _, err := d.send(d.yk, nil, "bir")
	if err != nil || first.People != 4 {
		t.Fatalf("sent %+v, %v", first, err)
	}
	if again, replayed, err := d.send(d.yk, nil, "bir"); err != nil || !replayed || !again.At.Equal(first.At) || again.People != 4 {
		t.Fatalf("the same key: %+v, %v, %v", again, replayed, err)
	}
	var already *membership.RenewalAlreadySentError
	if _, _, err := d.send(ayse, nil, "iki"); !errors.As(err, &already) || !already.Last.At.Equal(first.At) {
		t.Fatalf("another who had not seen it: %v", err)
	}

	// Between the press and the mail: one renews, one turns the
	// announcements off, one's record is cancelled.
	d.paid(next, mert)
	d.closed[elif] = true
	if _, err := d.store.Cancel(t.Context(), wrong.ID, d.yk); err != nil {
		t.Fatal(err)
	}
	letters := d.mailed("after they changed", ayse.String())

	// Weeks later: whoever has not renewed gets it again, and a payment of
	// last year entered since counts. Who sends sees the sending before.
	d.at("2027-10-20T10:00:00+03:00")
	d.record(membership.Entry{SeasonID: last, UserID: can, RecordedBy: d.yk, ReceivedOn: "2027-09-29"})
	if got := d.preview(membership.Renewal{Recipients: 2, Renewed: 1, OptedOut: 1}); got.Last == nil || !got.Last.At.Equal(first.At) || got.Last.People != 4 {
		t.Fatalf("last sent %+v", got.Last)
	}
	if _, _, err := d.send(d.yk, nil, "uc"); !errors.Is(err, membership.ErrRenewalAlreadySent) {
		t.Fatalf("again without having seen the first: %v", err)
	}
	second, replayed, err := d.send(d.yk, &first.At, "uc")
	if err != nil || replayed || second.People != 2 {
		t.Fatalf("the second sending: %+v, %v, %v", second, replayed, err)
	}
	// While its mail waits a person is not queued a second time.
	if _, _, err := d.send(d.yk, &second.At, "dort"); !errors.Is(err, membership.ErrRenewalNoRecipients) {
		t.Fatalf("with everybody's waiting: %v", err)
	}
	again := d.mailed("the second", ayse.String(), can.String())
	for _, l := range again {
		if l.to.Sub == ayse && l.key == letters[0].key {
			t.Errorf("the second sending goes under the first one's key %q", l.key)
		}
	}
}

// Two who send at once: one sending, and the other is told of it.
func TestTwoSendTheRenewalMailAtOnce(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)
	d.year("2027", "2027-10-01", "2028-09-30", d.yk)
	member, other := d.person("uye"), d.person("oteki")
	d.paid(last, member)
	d.at("2027-10-03T10:00:00+03:00")
	errs := make(chan error, 2)
	for _, by := range []uuid.UUID{d.yk, other} {
		go func() {
			_, _, err := d.send(by, nil, by.String())
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), membership.ErrRenewalAlreadySent) {
		t.Fatalf("%v and %v", a, b)
	}
	d.mailed("both", member.String())
}

// A mail waits for SkyNotify and for the addresses. A try whose answer or
// mark was lost goes under the same key, and so does a later sending.
func TestTheRenewalMailWaits(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)
	d.year("2027", "2027-10-01", "2028-09-30", d.yk)
	member := d.person("uye")
	d.paid(last, member)
	d.at("2027-10-03T10:00:00+03:00")
	sent, _, err := d.send(d.yk, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	d.down = errors.New("Keycloak does not answer")
	if letters, left := d.pass(); len(letters) != 0 || left != 1 {
		t.Fatalf("without the addresses: %+v, %d wait", letters, left)
	}
	if _, err := d.Preview(t.Context(), board(d.yk)); !errors.Is(err, membership.ErrUnavailable) {
		t.Fatalf("a preview without the addresses: %v", err)
	}
	d.down, d.answer = nil, &mail.SendError{Status: http.StatusBadGateway}
	letters, left := d.pass()
	if len(letters) != 1 || left != 1 {
		t.Fatalf("no answer: %+v, %d wait", letters, left)
	}
	key := letters[0].key

	// SkyNotify had it all the same.
	d.answer = &mail.SendError{Status: http.StatusUnprocessableEntity, Code: "notification.idempotency_key_reused"}
	if again := d.mailed("tried again", member.String()); again[0].key != key {
		t.Fatalf("key %q, then %q", key, again[0].key)
	}
	d.answer = nil
	if _, _, err := d.send(d.yk, &sent.At, ""); err != nil {
		t.Fatal(err)
	}
	if next := d.mailed("sent again", member.String()); next[0].key == key {
		t.Fatalf("another sending goes under the same key %q", key)
	}
}

// Two records that turn out to be one person's while their mails wait are one
// mail.
func TestTwoRecordsOfOnePersonAreOneRenewalMail(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)
	d.year("2027", "2027-10-01", "2028-09-30", d.yk)
	member := d.person("uye")
	d.paid(last, member)
	d.paid(last, "oteki-adresi")
	d.at("2027-10-03T10:00:00+03:00")
	if sent, _, err := d.send(d.yk, nil, ""); err != nil || sent.People != 2 {
		t.Fatalf("%+v, %v", sent, err)
	}
	d.book.verify("oteki-adresi@posta.test", member)
	d.mailed("one person's", member.String())
	d.preview(membership.Renewal{Recipients: 1})
}

// So are they when the first one's mail had gone by then; the next sending
// goes to the person again, once.
func TestTheSecondRecordsMailIsNotSentAfterTheFirsts(t *testing.T) {
	t.Parallel()
	d := newRenewalDesk(t)
	last := d.year("2026", "2026-10-01", "2027-09-30", d.yk)
	d.year("2027", "2027-10-01", "2028-09-30", d.yk)
	member := d.person("uye")
	own := d.paid(last, member)
	d.paid(last, "oteki-adresi")
	d.at("2027-10-03T10:00:00+03:00")
	sent, _, err := d.send(d.yk, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.DeliverMail(t.Context(), own.ID, "first"); err != nil {
		t.Fatal(err)
	}
	d.exec(`UPDATE mail_outbox SET outcome = 'sent', done_at = now() WHERE ref_id = $1`, own.ID)
	d.book.verify("oteki-adresi@posta.test", member)
	d.mailed("after the first record's")
	if again, _, err := d.send(d.yk, &sent.At, ""); err != nil || again.People != 1 {
		t.Fatalf("%+v, %v", again, err)
	}
	d.mailed("sent again", member.String())
}
