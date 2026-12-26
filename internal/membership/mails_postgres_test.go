package membership_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

const registerPage = "https://my.example.test"

type letter struct {
	typ, key    string
	person      uuid.UUID
	email, name string
	vars        map[string]string
}

// post is SkyNotify: it keeps what it is sent, or answers err.
type post struct {
	c         *club
	sent      []letter
	err       error
	addresses membership.Addresses
}

func newPost(c *club) *post {
	c.store.NotifyMembers(true)
	return &post{c: c, addresses: &addressBook{owners: map[string]uuid.UUID{}}}
}

func (p *post) RecordNotice(_ context.Context, typ, key string, person uuid.UUID, vars map[string]any) error {
	l := letter{typ: typ, key: key, person: person, vars: map[string]string{}}
	for name, value := range vars {
		l.vars[name] = value.(string)
	}
	p.sent = append(p.sent, l)
	return p.err
}

func (p *post) RecordMail(_ context.Context, typ, key, email, fullName string, vars map[string]string) error {
	p.sent = append(p.sent, letter{typ: typ, key: key, email: email, name: fullName, vars: maps.Clone(vars)})
	return p.err
}

// pass sends what waits and answers it with how much still does.
func (p *post) pass() ([]letter, int) {
	p.c.t.Helper()
	mails, err := membership.NewMails(p.c.pool, p, registerPage, p.addresses)
	if err != nil {
		p.c.t.Fatal(err)
	}
	p.sent = nil
	p.c.exec(`UPDATE mail_outbox SET next_attempt_at = now(), claimed_until = NULL WHERE done_at IS NULL`)
	if _, err := mailoutbox.NewWorker(mailoutbox.NewPostgresStore(p.c.pool), mails.Deliverers(), func(string, ...any) {}).Pass(p.c.t.Context(), 100); err != nil {
		p.c.t.Fatal(err)
	}
	return p.sent, p.waiting()
}

func (p *post) waiting() int {
	p.c.t.Helper()
	var left int
	if err := p.c.pool.QueryRow(p.c.t.Context(), `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL`).Scan(&left); err != nil {
		p.c.t.Fatal(err)
	}
	return left
}

// told checks that one pass sends want, in any order, and leaves nothing.
func (p *post) told(when string, want ...letter) {
	p.c.t.Helper()
	got, left := p.pass()
	if len(got) != len(want) || left != 0 {
		p.c.t.Fatalf("%s: told %+v and %d wait, want %+v", when, got, left, want)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g.key != "" && g.typ == w.typ && g.person == w.person && g.email == w.email && g.name == w.name && maps.Equal(g.vars, w.vars)
		}
		if !found {
			p.c.t.Fatalf("%s: told %+v, want %+v", when, got, w)
		}
	}
}

func TestAPersonIsToldOfTheirMembership(t *testing.T) {
	c := newClub(t)
	yk, member, silent := c.person("yekta"), c.person("ayse"), c.person("sessiz")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)

	// Off, nothing is queued, not even for later.
	quiet := c.record(membership.Entry{SeasonID: year, UserID: silent, RecordedBy: yk})
	if _, err := c.store.Cancel(t.Context(), quiet.ID, yk); err != nil || quiet.MailSends != 0 || quiet.MailLastAt != nil {
		t.Fatalf("off: %+v, %v", quiet, err)
	}
	if _, err := c.store.ResendMail(t.Context(), quiet.ID, yk); err == nil {
		t.Fatal("off: a mail was sent again")
	}
	p := newPost(c)
	p.told("off")

	recorded := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "24.12.2026", "EndedOn": ""}
	invite := maps.Clone(recorded)
	invite["RegisterURL"] = registerPage
	entry := membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk, RequestKey: "bir", Method: membership.MethodCash}
	mine := c.record(entry)
	if again, replayed, err := c.store.Record(t.Context(), entry); err != nil || !replayed || again.MailSends != 1 {
		t.Fatalf("the same key: %+v, %v, %v", again, replayed, err)
	}
	theirs := c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: "Hesapsiz@example.test", RecordedBy: yk})
	if mine.MailSends != 1 || theirs.MailLastAt == nil || !theirs.MailLastAt.Equal(theirs.RecordedAt) {
		t.Fatalf("counted %+v, %+v", mine, theirs)
	}
	p.told("recorded",
		letter{typ: mail.ClubMembershipRecordedType, person: member, vars: recorded},
		letter{typ: mail.ClubMembershipInviteType, email: "hesapsiz@example.test", name: "Hesapsız Üye", vars: invite})
	p.told("nothing twice")
	for _, l := range p.sent {
		for _, value := range l.vars {
			if strings.Contains(value, "@") {
				t.Errorf("an address in %+v", l)
			}
		}
	}

	for _, id := range []uuid.UUID{mine.ID, theirs.ID} {
		if m, err := c.store.Cancel(t.Context(), id, yk); err != nil || m.MailSends != 1 {
			t.Fatalf("cancelled %+v, %v", m, err)
		}
	}
	cancelled := map[string]string{"YearLabel": "2026–2027"}
	p.told("cancelled",
		letter{typ: mail.ClubMembershipCancelledType, person: member, vars: cancelled},
		letter{typ: mail.ClubMembershipCancelledType, email: "hesapsiz@example.test", name: "Hesapsız Üye", vars: cancelled})

	// Cancelled before its mail went: the cancellation alone is told.
	mistaken := c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})
	if _, err := c.store.Cancel(t.Context(), mistaken.ID, yk); err != nil {
		t.Fatal(err)
	}
	p.told("cancelled at once", letter{typ: mail.ClubMembershipCancelledType, person: member, vars: cancelled})

	// A payment entered after the year was over says so.
	c.at("2027-09-02T10:00:00+03:00")
	c.record(membership.Entry{SeasonID: year, UserID: member, ReceivedOn: "2027-08-30", RecordedBy: yk})
	late := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "30.08.2027", "EndedOn": "31.08.2027"}
	p.told("recorded late", letter{typ: mail.ClubMembershipRecordedType, person: member, vars: late})
}

// Whoever is erased, or being erased, is told nothing.
func TestNobodyIsToldOnceTheyLeave(t *testing.T) {
	c := newClub(t)
	yk, leaving, erased := c.person("yekta"), c.person("ayse"), c.person("silinen")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	first := c.record(membership.Entry{SeasonID: year, UserID: leaving, RecordedBy: yk})
	c.record(membership.Entry{SeasonID: year, UserID: erased, RecordedBy: yk})
	waits := c.record(membership.Entry{SeasonID: year, Name: "Silinen Yılmaz", Email: "eski@example.test", RecordedBy: yk})
	if _, err := c.store.Cancel(t.Context(), first.ID, yk); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{leaving, erased} {
		if _, err := c.users.RequestDeletion(t.Context(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.users.AnonymizeAccount(t.Context(), erased, time.Now().UTC(), []string{"eski@example.test"}); err != nil {
		t.Fatal(err)
	}
	p.told("leaving")
	if m, err := c.store.Cancel(t.Context(), waits.ID, yk); err != nil || m.State != membership.StateCancelled {
		t.Fatalf("cancelled %+v, %v", m, err)
	}
	p.told("cancelled after the erasure")
}

// SkyNotify not knowing the template, or not answering, keeps the mail
// waiting under its one key; the record stands meanwhile.
func TestAMailWaitsForSkyNotify(t *testing.T) {
	c := newClub(t)
	yk := c.person("yekta")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	p.err = &mail.SendError{Status: http.StatusNotFound}
	m := c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: "uye@example.test", RecordedBy: yk})
	first, left := p.pass()
	if len(first) != 1 || left != 1 {
		t.Fatalf("no template: %+v and %d wait", first, left)
	}
	if y := c.summary(year); y.Members != 1 {
		t.Fatalf("the year %+v", y)
	}
	// Still on its way: it is not asked for again, however late it is.
	c.at("2026-12-26T12:00:00+03:00")
	if _, err := c.store.ResendMail(t.Context(), m.ID, yk); !errors.Is(err, membership.ErrMailTooSoon) {
		t.Fatalf("sent again while one waits: %v", err)
	}
	p.err = nil
	second, left := p.pass()
	if len(second) != 1 || left != 0 || second[0].key != first[0].key || !maps.Equal(second[0].vars, first[0].vars) {
		t.Fatalf("tried %+v, then %+v, and %d wait", first, second, left)
	}
}

// link does what the linking of a proven address will: the record goes to
// the account of that address.
func (c *club) link(id, account uuid.UUID) {
	c.t.Helper()
	c.exec(`UPDATE club_memberships SET user_id = $2, person_name = NULL, person_email = NULL, duplicate_of = NULL, linked_at = now(), link_source = 'sync' WHERE id = $1`, id, account)
}

// Linked to an account before the mail went, the account is told; after a
// try that may have reached the address, nobody is told again. A record that
// repeats another is not told.
func TestAMailOfARecordLinkedMeanwhile(t *testing.T) {
	c := newClub(t)
	yk, early, late, twice := c.person("yekta"), c.person("erken"), c.person("gec"), c.person("iki")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	record := func(email string) uuid.UUID {
		return c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: email, RecordedBy: yk}).ID
	}
	c.link(record("erken2@example.test"), early)
	vars := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "24.12.2026", "EndedOn": ""}
	p.told("linked first", letter{typ: mail.ClubMembershipRecordedType, person: early, vars: vars})

	id := record("gec2@example.test")
	p.err = errors.New("no answer")
	if sent, left := p.pass(); len(sent) != 1 || left != 1 {
		t.Fatalf("no answer: %+v and %d wait", sent, left)
	}
	p.err = nil
	c.link(id, late)
	p.told("linked after a try")

	c.record(membership.Entry{SeasonID: year, UserID: twice, RecordedBy: yk})
	p.told("the account's own", letter{typ: mail.ClubMembershipRecordedType, person: twice, vars: vars})
	c.exec(`UPDATE club_memberships SET duplicate_of = (SELECT id FROM club_memberships WHERE user_id = $2) WHERE id = $1`, record("iki2@example.test"), twice)
	p.told("a duplicate")
}

// mark does what the linking does to a record of an account that has another
// one in the year.
func (c *club) mark(id, of uuid.UUID) {
	c.t.Helper()
	c.exec(`UPDATE club_memberships SET duplicate_of = $2 WHERE id = $1`, id, of)
}

// A person recorded twice in a year is a member while one of the two stands:
// the cancellation of the other is not told, the last one's is.
func TestACancelledRecordOfAPersonWithAnother(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member, other := c.person("yekta"), c.person("ayse"), c.person("elif")
	c.at("2026-05-01T12:00:00+03:00")
	before := c.year("2025-2026", "2025-09-01", "2026-08-31", yk)
	c.record(membership.Entry{SeasonID: before, UserID: member, RecordedBy: yk})
	c.at("2026-12-24T12:00:00+03:00")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	desk := 0
	// twice are two records of the account in the year: its own, and one with
	// an address that repeats it.
	twice := func(account uuid.UUID) (own, repeats uuid.UUID) {
		t.Helper()
		desk++
		address := fmt.Sprintf("adres%d@example.test", desk)
		own = c.record(membership.Entry{SeasonID: year, UserID: account, RecordedBy: yk}).ID
		repeats = c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: address, RecordedBy: yk}).ID
		c.mark(repeats, own)
		return own, repeats
	}
	cancel := func(id uuid.UUID) {
		t.Helper()
		if _, err := c.store.Cancel(ctx, id, yk); err != nil {
			t.Fatal(err)
		}
	}
	sends := func(id uuid.UUID) (n int) {
		t.Helper()
		if err := c.pool.QueryRow(ctx, `SELECT mail_sends FROM club_memberships WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	vars := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "24.12.2026", "EndedOn": ""}
	recorded := func(account uuid.UUID) letter {
		return letter{typ: mail.ClubMembershipRecordedType, person: account, vars: vars}
	}
	cancelled := letter{typ: mail.ClubMembershipCancelledType, person: member, vars: map[string]string{"YearLabel": "2026–2027"}}

	// The one that repeats, before any mail went: the account's own is told.
	own, repeats := twice(member)
	cancel(repeats)
	p.told("the repeating one, at once", recorded(member))
	cancel(own)
	p.told("then the account's own", cancelled)

	// The account's own, told already. The one left is linked to the account,
	// and is the last.
	own, repeats = twice(member)
	p.told("recorded", recorded(member))
	cancel(own)
	p.told("the account's own")
	if n := sends(repeats); n != 1 {
		t.Fatalf("%d mails of the one left", n)
	}
	c.link(repeats, member)
	cancel(repeats)
	p.told("the last one", cancelled)

	// The account's own, before its mail went: the one left waits too, and
	// tells the person once.
	own, repeats = twice(member)
	cancel(own)
	c.link(repeats, member)
	p.told("the account's own, at once", recorded(member))
	if n := sends(repeats); n != 1 {
		t.Fatalf("%d mails of the one left", n)
	}
	cancel(repeats)
	p.told("the last one again", cancelled)

	// The same, once the one left was passed over as a duplicate: its mail
	// goes after all.
	own, repeats = twice(member)
	p.err = errors.New("no answer")
	if sent, left := p.pass(); len(sent) != 1 || left != 1 {
		t.Fatalf("no answer: %+v and %d wait", sent, left)
	}
	p.err = nil
	cancel(own)
	c.link(repeats, member)
	p.told("the one passed over", recorded(member))
	if n := sends(repeats); n != 2 {
		t.Fatalf("%d mails of the one passed over", n)
	}
	cancel(repeats)
	p.told("the last one once more", cancelled)

	// Both at once, by two people: one of the two is the last.
	for range 10 {
		own, repeats = twice(member)
		p.told("two to cancel", recorded(member))
		answers := make(chan error, 2)
		for by, id := range map[uuid.UUID]uuid.UUID{yk: own, other: repeats} {
			go func() {
				_, err := c.store.Cancel(ctx, id, by)
				answers <- err
			}()
		}
		for range 2 {
			if err := <-answers; err != nil {
				t.Fatal(err)
			}
		}
		if sent, left := p.pass(); len(sent) != 1 || left != 0 || sent[0].typ != mail.ClubMembershipCancelledType {
			t.Fatalf("both at once: told %+v and %d wait", sent, left)
		}
	}

	// The record of the year before, and another person's, keep nobody a member.
	c.record(membership.Entry{SeasonID: year, UserID: other, RecordedBy: yk})
	own = c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk}).ID
	if sent, left := p.pass(); len(sent) != 2 || left != 0 {
		t.Fatalf("two people: told %+v and %d wait", sent, left)
	}
	cancel(own)
	p.told("the only one of the year", cancelled)
}

// unreadable are the verified addresses while Keycloak does not answer.
type unreadable struct{}

func (unreadable) Owner(context.Context, string) (uuid.UUID, bool, error) {
	return uuid.Nil, false, errors.New("no directory")
}

func (unreadable) Of(context.Context, ...uuid.UUID) (map[uuid.UUID][]string, error) {
	return nil, errors.New("no directory")
}

// Whether a cancellation is told is asked again at every try: a person who is
// a member by then hears of the record that stands alone.
func TestACancellationOfWhoeverIsAMemberWhenItGoes(t *testing.T) {
	c := newClub(t)
	yk, member := c.person("yekta"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	book := &addressBook{owners: map[string]uuid.UUID{}}
	p.addresses = book
	onAccount := membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk}
	at := func(address string) membership.Entry {
		return membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: address, RecordedBy: yk}
	}
	cancel := func(id uuid.UUID) {
		t.Helper()
		if _, err := c.store.Cancel(t.Context(), id, yk); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"YearLabel": "2026–2027", "Amount": "20 TL", "ReceivedOn": "24.12.2026", "EndedOn": ""}
	invite := maps.Clone(vars)
	invite["RegisterURL"] = registerPage
	recorded := letter{typ: mail.ClubMembershipRecordedType, person: member, vars: vars}
	invited := func(address string) letter {
		return letter{typ: mail.ClubMembershipInviteType, email: address, name: "Hesapsız Üye", vars: invite}
	}
	yearOnly := map[string]string{"YearLabel": "2026–2027"}
	cancelled := letter{typ: mail.ClubMembershipCancelledType, person: member, vars: yearOnly}
	// unanswered is a try SkyNotify does not take: the mail waits.
	unanswered := func() {
		t.Helper()
		p.err = errors.New("no answer")
		if sent, left := p.pass(); len(sent) != 1 || sent[0].typ != mail.ClubMembershipCancelledType || left != 1 {
			t.Fatalf("no answer: %+v and %d wait", sent, left)
		}
		p.err = nil
	}

	// Recorded again while the cancellation waits, on the account and with an
	// address.
	first := c.record(onAccount).ID
	p.told("recorded", recorded)
	cancel(first)
	unanswered()
	second := c.record(onAccount).ID
	p.told("recorded again", recorded)
	cancel(second)
	p.told("the last one", cancelled)

	first = c.record(at("uye@example.test")).ID
	p.told("an address", invited("uye@example.test"))
	cancel(first)
	unanswered()
	second = c.record(at("uye@example.test")).ID
	p.told("the address again", invited("uye@example.test"))
	cancel(second)
	p.told("the last one of the address", letter{typ: mail.ClubMembershipCancelledType, email: "uye@example.test", name: "Hesapsız Üye", vars: yearOnly})

	// Two records of one person that no linking has met yet, either one
	// cancelled.
	own, other := c.record(onAccount).ID, c.record(at("ayse2@example.test")).ID
	p.told("both", recorded, invited("ayse2@example.test"))
	book.verify("ayse2@example.test", member)
	cancel(own)
	p.told("the account's, its address has one")
	own = c.record(onAccount).ID
	p.told("the account's again", recorded)
	cancel(other)
	p.told("the address's, its account has one")

	// Without the addresses it is not known, and the mail waits.
	p.addresses = unreadable{}
	cancel(own)
	if sent, left := p.pass(); len(sent) != 0 || left != 1 {
		t.Fatalf("no directory: %+v and %d wait", sent, left)
	}
	p.addresses = book
	p.told("the addresses are back", cancelled)
}

func TestResendMail(t *testing.T) {
	c := newClub(t)
	ctx := t.Context()
	yk, member := c.person("yekta"), c.person("ayse")
	year := c.year("2026-2027", "2026-09-01", "2027-08-31", yk)
	p := newPost(c)
	m := c.record(membership.Entry{SeasonID: year, Name: "Hesapsız Üye", Email: "uye@example.test", RecordedBy: yk})
	linked := c.record(membership.Entry{SeasonID: year, UserID: member, RecordedBy: yk})
	if _, left := p.pass(); left != 0 {
		t.Fatalf("%d wait", left)
	}
	refused := func(what string, id, by uuid.UUID, want error) {
		t.Helper()
		if got, err := c.store.ResendMail(ctx, id, by); !errors.Is(err, want) {
			t.Fatalf("%s: %+v, %v, want %v", what, got, err, want)
		}
	}
	refused("no record", uuid.New(), yk, membership.ErrNotFound)
	refused("nobody asks", m.ID, uuid.New(), membership.ErrForbidden)
	refused("an account's", linked.ID, yk, membership.ErrNotUnlinked)
	refused("at once", m.ID, yk, membership.ErrMailTooSoon)
	c.at("2026-12-25T11:59:59+03:00")
	refused("a second early", m.ID, yk, membership.ErrMailTooSoon)
	for i, moment := range []string{"2026-12-25T12:00:00+03:00", "2026-12-26T12:00:00+03:00"} {
		c.at(moment)
		// Two at once: one mail.
		answers := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := c.store.ResendMail(ctx, m.ID, yk)
				answers <- err
			}()
		}
		one, two := <-answers, <-answers
		if one != nil {
			one, two = two, one
		}
		if one != nil || !(errors.Is(two, membership.ErrMailTooSoon) || errors.Is(two, membership.ErrMailLimit)) {
			t.Fatalf("again %d: %v, %v", i+1, one, two)
		}
		if sent, left := p.pass(); len(sent) != 1 || left != 0 || sent[0].typ != mail.ClubMembershipInviteType || sent[0].email != "uye@example.test" {
			t.Fatalf("again %d: %+v and %d wait", i+1, sent, left)
		}
	}
	c.at("2027-01-26T12:00:00+03:00")
	refused("a third time", m.ID, yk, membership.ErrMailLimit)
	if _, err := c.store.Cancel(ctx, m.ID, yk); err != nil {
		t.Fatal(err)
	}
	refused("a cancelled one", m.ID, yk, membership.ErrAlreadyCancelled)
}
