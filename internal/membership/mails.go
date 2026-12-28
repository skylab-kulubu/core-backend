package membership

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

const (
	// MaxMails is how many mails that a record was made it may have: the
	// first one and two more (ResendMail).
	MaxMails = 3
	// MailInterval is the least time between two of them.
	MailInterval = 24 * time.Hour
)

// NotifyMembers sets whether a record and its cancellation queue the mail
// that tells the person (docs/club-membership.md "Mails").
func (s *PostgresStore) NotifyMembers(on bool) { s.tellMembers = on }

// mailRecorded queues the mail that record id was made and counts it.
func (s *PostgresStore) mailRecorded(ctx context.Context, tx pgx.Tx, id uuid.UUID, now time.Time) (Membership, error) {
	queued, err := mailoutbox.Enqueue(ctx, tx, mailoutbox.KindClubMembershipRecorded, id)
	if err != nil {
		return Membership{}, err
	}
	if !queued {
		// The one before is still on its way.
		return Membership{}, ErrMailTooSoon
	}
	if _, err := tx.Exec(ctx, `UPDATE club_memberships SET mail_sends = mail_sends + 1, mail_last_at = $2 WHERE id = $1`, id, now); err != nil {
		return Membership{}, err
	}
	return findMembership(ctx, tx, `m.id = $1`, id)
}

// onePerson are the records m of the person of record $1 in its year, that one
// included: those on the same account, and those marked to repeat one that is
// or was on it.
const onePerson = `
	FROM club_memberships c
	LEFT JOIN club_memberships cd ON cd.id = c.duplicate_of
	JOIN club_memberships m ON m.season_id = c.season_id
	LEFT JOIN club_memberships md ON md.id = m.duplicate_of
	WHERE c.id = $1 AND (m.id = c.id OR COALESCE(m.user_id, md.user_id) = COALESCE(c.user_id, cd.user_id))`

// lockPerson has one cancellation at a time among the records of the person
// of record id, always in the same order: the last of two sees the other.
func lockPerson(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT m.id`+onePerson+` ORDER BY m.id FOR NO KEY UPDATE OF m`, id)
	return err
}

// mailCancelled queues the mail that record id, just cancelled, was a
// mistake, unless the person has another record that stands in the year: they
// are a member still. The mail that id was made, if it waits, finds it
// cancelled and does not go. When the other record's own mail did not go
// either, as a duplicate's does not, it is queued now, so that the person is
// told of their membership once.
func (s *PostgresStore) mailCancelled(ctx context.Context, tx pgx.Tx, id uuid.UUID, now time.Time) error {
	var other uuid.UUID
	var untold bool
	err := tx.QueryRow(ctx, `
		SELECT m.id, EXISTS (SELECT 1 FROM mail_outbox q WHERE q.kind = $2 AND q.ref_id = $1 AND q.done_at IS NULL)
			AND EXISTS (SELECT 1 FROM mail_outbox q WHERE q.kind = $2 AND q.ref_id = m.id AND q.outcome = 'skipped')
			AND NOT EXISTS (SELECT 1 FROM mail_outbox q WHERE q.kind = $2 AND q.ref_id = m.id AND q.outcome IS DISTINCT FROM 'skipped')`+
		onePerson+` AND m.id <> $1 AND `+standing+`
		ORDER BY m.user_id IS NULL, m.recorded_at, m.id LIMIT 1`, id, string(mailoutbox.KindClubMembershipRecorded)).Scan(&other, &untold)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_, err = mailoutbox.Enqueue(ctx, tx, mailoutbox.KindClubMembershipCancelled, id)
		return err
	case err != nil || !untold:
		return err
	}
	_, err = s.mailRecorded(ctx, tx, other, now)
	return err
}

// ResendMail queues the mail of a record without an account again, asked for
// by an active account: at most MaxMails in all, MailInterval apart.
func (s *PostgresStore) ResendMail(ctx context.Context, id, by uuid.UUID) (m Membership, err error) {
	if !s.tellMembers {
		return Membership{}, errors.New("membership: the mails are off")
	}
	err = s.write(ctx, []uuid.UUID{by}, func(tx pgx.Tx) error {
		if err := activeAccounts(ctx, tx, Entry{RecordedBy: by, ReceivedBy: by}); err != nil {
			return err
		}
		// Two at once: the later one waits here and counts the first.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM club_memberships WHERE id = $1 FOR UPDATE`, id); err != nil {
			return err
		}
		if m, err = findMembership(ctx, tx, `m.id = $1`, id); err != nil {
			return err
		}
		now := s.now()
		switch {
		case m.State == StateCancelled:
			return ErrAlreadyCancelled
		case m.State != StateUnlinked || m.Email == "":
			return ErrNotUnlinked
		case m.MailSends >= MaxMails:
			return ErrMailLimit
		case m.MailLastAt != nil && now.Before(m.MailLastAt.Add(MailInterval)):
			return ErrMailTooSoon
		}
		m, err = s.mailRecorded(ctx, tx, id, now)
		return err
	})
	if err != nil {
		return Membership{}, err
	}
	return m, nil
}

// Mailer posts the mails (mail.SkyNotify): to an account's inbox and e-mail,
// or to an address alone.
type Mailer interface {
	RecordNotice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]any) error
	RecordMail(ctx context.Context, typ, key, email, fullName string, vars map[string]string) error
}

// Mails tells people of their records, from what the records say when a mail
// is sent.
type Mails struct {
	pool      *pgxpool.Pool
	mail      Mailer
	register  string
	addresses Addresses
}

// NewMails sends the mails queued in pool through sender. register is the
// page where a person opens an account: the link of the mail to a member
// without one, the same for everybody. addresses tell which records are one
// person's before the linking has.
func NewMails(pool *pgxpool.Pool, sender Mailer, register string, addresses Addresses) (*Mails, error) {
	if pool == nil || sender == nil || register == "" || addresses == nil {
		return nil, errors.New("club membership mails need the database, SkyNotify, the page to open an account and the verified addresses")
	}
	return &Mails{pool: pool, mail: sender, register: register, addresses: addresses}, nil
}

// Deliverers are the senders, by the kind each one sends.
func (n *Mails) Deliverers() map[mailoutbox.Kind]mailoutbox.Deliverer {
	return map[mailoutbox.Kind]mailoutbox.Deliverer{
		mailoutbox.KindClubMembershipRecorded:  deliver(n.recorded),
		mailoutbox.KindClubMembershipCancelled: deliver(n.cancelled),
	}
}

type deliver func(ctx context.Context, ref uuid.UUID, key string) error

func (d deliver) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	return d(ctx, ref, key)
}

// told is what a mail says of a record and whom it goes to.
type told struct {
	account     *uuid.UUID
	name, email string
	linked      LinkSource
	year        Year
	amountKurus int
	receivedOn  Day
	// askedAt is when the mail was asked for, by the clock that recorded.
	askedAt time.Time
	tries   int
}

// read is record id for its mail of kind, ErrNothingToSend when it is not
// (or no longer) as cancelled says, or has nobody left to tell: an erased
// person, an account being erased, a name and address that went by age.
func (n *Mails) read(ctx context.Context, id uuid.UUID, kind mailoutbox.Kind, cancelled bool) (told, error) {
	var t told
	err := n.pool.QueryRow(ctx, `
		SELECT m.user_id, COALESCE(m.person_name, ''), COALESCE(m.person_email, ''), COALESCE(m.link_source, ''),
			m.season_id, to_char(s.membership_starts_on, 'YYYY-MM-DD'), to_char(s.membership_ends_on, 'YYYY-MM-DD'),
			m.amount_kurus, to_char(m.received_on, 'YYYY-MM-DD'), COALESCE(m.mail_last_at, m.recorded_at),
			COALESCE((SELECT max(q.attempts) FROM mail_outbox q WHERE q.kind = $2 AND q.ref_id = m.id AND q.done_at IS NULL), 0)
		FROM club_memberships m
		JOIN seasons s ON s.id = m.season_id
		LEFT JOIN users u ON u.id = m.user_id
		LEFT JOIN club_memberships d ON d.id = m.duplicate_of AND d.cancelled_at IS NULL AND d.erased_at IS NULL
		WHERE m.id = $1 AND (m.cancelled_at IS NOT NULL) = $3
		  -- Whoever a record repeats has an account and was told of theirs.
		  AND ($3 OR d.id IS NULL)
		  AND (m.person_email IS NOT NULL OR u.account_state = 'active'
			AND NOT EXISTS (SELECT 1 FROM account_deletion_requests r WHERE r.subject_id = u.id))`,
		id, string(kind), cancelled).Scan(&t.account, &t.name, &t.email, &t.linked, &t.year.SeasonID, &t.year.StartsOn, &t.year.EndsOn,
		&t.amountKurus, &t.receivedOn, &t.askedAt, &t.tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return told{}, mailoutbox.ErrNothingToSend
	}
	return t, err
}

// recorded tells the person of record ref that it was made: an account that
// it is a member, anyone else how to open one. Every variable always goes;
// EndedOn is the year's last day when that was over by the time the mail was
// asked for, else empty.
func (n *Mails) recorded(ctx context.Context, ref uuid.UUID, key string) error {
	t, err := n.read(ctx, ref, mailoutbox.KindClubMembershipRecorded, false)
	if err != nil {
		return err
	}
	vars := map[string]string{
		"YearLabel": t.year.Label(), "Amount": amount(t.amountKurus), "ReceivedOn": shown(t.receivedOn), "EndedOn": "",
	}
	if t.year.StateOn(DayOf(t.askedAt)) == YearPast {
		vars["EndedOn"] = shown(t.year.EndsOn)
	}
	if t.account == nil {
		vars["RegisterURL"] = n.register
		return n.mail.RecordMail(ctx, mail.ClubMembershipInviteType, key, t.email, t.name, vars)
	}
	if t.linked == LinkSync && t.tries > 1 {
		// A try before this one may have mailed the address, and SkyNotify
		// knows a key by its route: the account would be told twice.
		return mailoutbox.ErrNothingToSend
	}
	return n.notice(ctx, mail.ClubMembershipRecordedType, key, *t.account, vars)
}

// member reports whether the person of a record has one that stands in its
// year: on their account, or waiting with a verified address of it.
func (n *Mails) member(ctx context.Context, t told) (bool, error) {
	var owner uuid.UUID
	var addresses []string
	if t.account != nil {
		owner = *t.account
	} else {
		id, ok, err := n.addresses.Owner(ctx, t.email)
		if err != nil {
			return false, err
		}
		if ok {
			owner = id
		}
		addresses = append(addresses, t.email)
	}
	if owner != uuid.Nil {
		of, err := n.addresses.Of(ctx, owner)
		if err != nil {
			return false, err
		}
		addresses = append(addresses, of[owner]...)
	}
	_, err := NewPostgresStore(n.pool, nil).Standing(ctx, t.year.SeasonID, owner, addresses)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// cancelled tells the person of record ref that it was entered by mistake,
// unless they are a member by another record when the mail goes: recorded
// again meanwhile, or recorded twice and not linked yet. While the verified
// addresses cannot be read the mail waits.
func (n *Mails) cancelled(ctx context.Context, ref uuid.UUID, key string) error {
	t, err := n.read(ctx, ref, mailoutbox.KindClubMembershipCancelled, true)
	if err != nil {
		return err
	}
	member, err := n.member(ctx, t)
	if err != nil {
		return err
	}
	if member {
		return mailoutbox.ErrNothingToSend
	}
	vars := map[string]string{"YearLabel": t.year.Label()}
	if t.account == nil {
		return n.mail.RecordMail(ctx, mail.ClubMembershipCancelledType, key, t.email, t.name, vars)
	}
	return n.notice(ctx, mail.ClubMembershipCancelledType, key, *t.account, vars)
}

func (n *Mails) notice(ctx context.Context, typ, key string, person uuid.UUID, vars map[string]string) error {
	variables := make(map[string]any, len(vars))
	for name, value := range vars {
		variables[name] = value
	}
	return n.mail.RecordNotice(ctx, typ, key, person, variables)
}

// shown is a day as a mail writes it, "31.08.2027".
func shown(d Day) string {
	t, err := time.Parse(time.DateOnly, string(d))
	if err != nil {
		return string(d)
	}
	return t.Format("02.01.2006")
}

// amount is a sum as a mail writes it: "20 TL", "1.250,50 TL".
func amount(kurus int) string {
	lira := strconv.Itoa(kurus / 100)
	for i := len(lira) - 3; i > 0; i -= 3 {
		lira = lira[:i] + "." + lira[i:]
	}
	if rest := kurus % 100; rest != 0 {
		lira += fmt.Sprintf(",%02d", rest)
	}
	return lira + " TL"
}
