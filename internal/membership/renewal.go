package membership

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// RenewalMailEvery is the time between two renewal mails of one sending: they
// go one by one, so another mail that is due does not wait behind them.
const RenewalMailEvery = 3 * time.Second

// Reader is whom an announcement reaches: an account, or an address.
type Reader struct {
	// Account is the one asked for, or the one that verified the address;
	// uuid.Nil for an address no account has.
	Account uuid.UUID
	// Taken: an account has the address without having verified it, or two
	// have it. It is nobody's.
	Taken bool
	// Allowed: the account is open and has not turned the announcements off;
	// OptedOut: it has. Neither for an address no account has.
	Allowed, OptedOut bool
	// UnsubscribeURL turns the announcements off for the account, TurnedOnAt
	// is when its person last turned them on themselves.
	UnsubscribeURL string
	TurnedOnAt     time.Time
}

// Readers tell whom the announcements reach (commpref.Recipients). Neither
// takes an account or an address twice.
type Readers interface {
	Accounts(ctx context.Context, accounts []uuid.UUID) (map[uuid.UUID]Reader, error)
	Addresses(ctx context.Context, addresses []string) (map[string]Reader, error)
}

// RenewalMailer posts the renewal mail (mail.SkyNotify).
type RenewalMailer interface {
	ClubMembershipRenewal(ctx context.Context, key string, to mail.NotificationRecipient, vars map[string]any) error
}

// Renewals is the mail that asks last year's members to renew
// (docs/club-membership.md "The renewal mail"). Somebody sends it; nothing
// here starts by itself.
type Renewals struct {
	Store     *PostgresStore
	Authz     authz.Authorizer
	Audit     teamaudit.Writer
	Readers   Readers
	Addresses Addresses
	Mail      RenewalMailer
	// Logf logs what the caller is not told; nil is log.Printf.
	Logf func(string, ...any)
}

func (r *Renewals) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// RenewalSent is the last sending of a year's renewal mail.
type RenewalSent struct {
	At time.Time
	// People is how many it was sent to. Fewer got it: who renewed or turned
	// the announcements off before theirs left is still counted.
	People int
}

// Renewal is the renewal mail as it would be sent now.
type Renewal struct {
	Year, Previous Year
	// Recipients are the people it would go to, WithoutAccount those of them
	// who have no account.
	Recipients, WithoutAccount int
	// Those of last year's members it would not go to: Renewed have a record
	// this year, OptedOut turned the announcements off, the mail of the last
	// sending still waits for Waiting, Unreachable have no address that is
	// theirs, or a closed account.
	Renewed, OptedOut, Waiting, Unreachable int
	// Last is nil until it is sent for this year.
	Last *RenewalSent
}

// renewalFate is what the renewal mail does with a person.
type renewalFate int

const (
	renewalOwed renewalFate = iota
	renewalQueued
	renewalRenewed
	renewalOptedOut
	renewalUnreachable
)

// lapsed is a person who was a member last year, by their records of it.
type lapsed struct {
	reader Reader
	// email and name are those typed for a person without an account.
	email, name string
	// refs are their records, the first recorded first; queued those whose
	// mail waits.
	refs, queued     []uuid.UUID
	renewed, erasing bool
}

func (p lapsed) fate() renewalFate {
	switch {
	case p.renewed:
		return renewalRenewed
	case p.erasing, p.reader.Taken, p.reader.Account == uuid.Nil && p.email == "",
		p.reader.Account != uuid.Nil && !p.reader.Allowed && !p.reader.OptedOut:
		return renewalUnreachable
	case p.reader.OptedOut:
		return renewalOptedOut
	case len(p.queued) > 0:
		return renewalQueued
	}
	return renewalOwed
}

// renewalYears are the current year and the last one before it.
func (s *PostgresStore) renewalYears(ctx context.Context) (current, previous Year, err error) {
	current, ok, err := s.CurrentYear(ctx)
	if err != nil {
		return Year{}, Year{}, err
	}
	if !ok {
		return Year{}, Year{}, ErrRenewalNoYear
	}
	previous, ok, err = scanYear(s.pool.QueryRow(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+`
		WHERE s.archived_at IS NULL AND s.membership_ends_on < $1::date ORDER BY s.membership_ends_on DESC LIMIT 1`, string(current.StartsOn)))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !ok {
		return Year{}, Year{}, ErrRenewalNoPreviousYear
	}
	return current, previous, err
}

// renewalRecord is a record of one of the two years that stands.
type renewalRecord struct {
	id           uuid.UUID
	now          bool
	account      uuid.UUID
	name, email  string
	accounts     []string
	open, queued bool
}

// renewalRecords are the records of the two years that stand, the first
// recorded first.
func (s *PostgresStore) renewalRecords(ctx context.Context, current, previous uuid.UUID) ([]renewalRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.season_id = $1, m.user_id, COALESCE(m.person_name, ''), COALESCE(m.person_email, ''),
			ARRAY(SELECT a FROM unnest(ARRAY[lower(btrim(u.email)), lower(btrim(u.school_email))]) a WHERE a <> ''),
			m.user_id IS NULL OR (`+activeAccount+`),
			EXISTS (SELECT 1 FROM mail_outbox q WHERE q.kind = $3 AND q.ref_id = m.id AND q.done_at IS NULL)
		FROM club_memberships m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.season_id IN ($1, $2) AND `+standing+`
		ORDER BY m.recorded_at, m.id`, current, previous, string(mailoutbox.KindClubMembershipRenewal))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (renewalRecord, error) {
		var m renewalRecord
		var account uuid.NullUUID
		err := row.Scan(&m.id, &m.now, &account, &m.name, &m.email, &m.accounts, &m.open, &m.queued)
		m.account = account.UUID
		return m, err
	})
}

// lapsed are last year's members, each person once: the records of one
// account, those with an address it verified, and those with one address are
// one person's. The announcements' rule says whose an address is and who
// turned them off.
func (r *Renewals) lapsed(ctx context.Context, current, previous Year) ([]lapsed, error) {
	records, err := r.Store.renewalRecords(ctx, current.SeasonID, previous.SeasonID)
	if err != nil {
		return nil, err
	}
	var accounts []uuid.UUID
	var addresses []string
	for _, m := range records {
		switch {
		case m.account != uuid.Nil && !m.now:
			accounts = append(accounts, m.account)
		case m.account == uuid.Nil && m.email != "":
			addresses = append(addresses, m.email)
		}
	}
	slices.Sort(addresses)
	addresses = slices.Compact(addresses)
	byAddress, err := r.Readers.Addresses(ctx, addresses)
	if err != nil {
		return nil, r.unavailable(err)
	}
	byAccount, err := r.Readers.Accounts(ctx, accounts)
	if err != nil {
		return nil, r.unavailable(err)
	}
	// The directory may be older than the account that has the address.
	taken, err := r.Store.AccountAddresses(ctx, addresses)
	if err != nil {
		return nil, err
	}
	reader := func(m renewalRecord) Reader {
		if m.account != uuid.Nil {
			out := byAccount[m.account]
			out.Account = m.account
			return out
		}
		out := byAddress[m.email]
		out.Taken = out.Taken || out.Account == uuid.Nil && taken[m.email]
		return out
	}

	renewed, renewedAddress := map[uuid.UUID]bool{}, map[string]bool{}
	for _, m := range records {
		if m.now {
			renewed[reader(m).Account] = true
			renewedAddress[m.email] = true
		}
	}
	delete(renewed, uuid.Nil)
	delete(renewedAddress, "")

	var people []lapsed
	known, knownAddress := map[uuid.UUID]int{}, map[string]int{}
	for _, m := range records {
		if m.now {
			continue
		}
		who := reader(m)
		i, seen := known[who.Account]
		if who.Account == uuid.Nil {
			i, seen = knownAddress[m.email]
		}
		if !seen {
			i = len(people)
			people = append(people, lapsed{reader: who, email: m.email, name: m.name})
			if who.Account != uuid.Nil {
				known[who.Account] = i
			} else if m.email != "" {
				knownAddress[m.email] = i
			}
		}
		p := &people[i]
		p.refs = append(p.refs, m.id)
		if m.queued {
			p.queued = append(p.queued, m.id)
		}
		p.erasing = p.erasing || !m.open
		p.renewed = p.renewed || renewed[who.Account] || renewedAddress[m.email] ||
			slices.ContainsFunc(m.accounts, func(address string) bool { return renewedAddress[address] })
	}
	return people, nil
}

func (r *Renewals) unavailable(err error) error {
	r.logf("club membership: whom the renewal mail reaches: %v", err)
	return ErrUnavailable
}

func (r *Renewals) may(p authz.Principal) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || !r.Authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, authz.Update) {
		return uuid.Nil, ErrForbidden
	}
	return id, nil
}

// Preview is the mail as Send would send it now, for who manages the
// memberships.
func (r *Renewals) Preview(ctx context.Context, p authz.Principal) (Renewal, error) {
	if _, err := r.may(p); err != nil {
		return Renewal{}, err
	}
	out := Renewal{}
	var err error
	if out.Year, out.Previous, err = r.Store.renewalYears(ctx); err != nil {
		return Renewal{}, err
	}
	// Before the people: a sending in between is refused by Send, not missed.
	if out.Last, _, err = renewalSent(ctx, r.Store.pool, out.Year.SeasonID); err != nil {
		return Renewal{}, err
	}
	people, err := r.lapsed(ctx, out.Year, out.Previous)
	if err != nil {
		return Renewal{}, err
	}
	for _, person := range people {
		switch person.fate() {
		case renewalOwed:
			out.Recipients++
			if person.reader.Account == uuid.Nil {
				out.WithoutAccount++
			}
		case renewalQueued:
			out.Waiting++
		case renewalRenewed:
			out.Renewed++
		case renewalOptedOut:
			out.OptedOut++
		case renewalUnreachable:
			out.Unreachable++
		}
	}
	return out, nil
}

// renewalSent is the last sending for the year, nil for none, and the digest
// of its Idempotency-Key.
func renewalSent(ctx context.Context, q querier, seasonID uuid.UUID) (*RenewalSent, string, error) {
	var at *time.Time
	var people int
	var hash string
	err := q.QueryRow(ctx, `SELECT membership_renewal_sent_at, COALESCE(membership_renewal_sent_count, 0), COALESCE(membership_renewal_request_hash, '')
		FROM seasons WHERE id = $1`, seasonID).Scan(&at, &people, &hash)
	if err != nil || at == nil {
		return nil, "", err
	}
	return &RenewalSent{At: *at, People: people}, hash, nil
}

// RenewalRequest is a sending somebody asks for.
type RenewalRequest struct {
	// SeenLast is the last sending they saw (Renewal.Last); nil for none.
	SeenLast *time.Time
	// RequestKey is the client's Idempotency-Key; "": none.
	RequestKey string
}

// RenewalAlreadySentError is ErrRenewalAlreadySent with the sending the
// caller had not seen.
type RenewalAlreadySentError struct{ Last RenewalSent }

func (e *RenewalAlreadySentError) Error() string { return ErrRenewalAlreadySent.Error() }
func (e *RenewalAlreadySentError) Unwrap() error { return ErrRenewalAlreadySent }

// Send queues the mail for each of last year's members it would go to now, who
// was mailed before among them. The people are read here; whether each still
// gets it is asked again as their mail leaves. The key of the last sending
// answers with it, replayed true. Of two who send at once the second is told
// of the first.
func (r *Renewals) Send(ctx context.Context, p authz.Principal, in RenewalRequest) (sent RenewalSent, replayed bool, err error) {
	by, err := r.may(p)
	if err != nil {
		return RenewalSent{}, false, err
	}
	var hash string
	if in.RequestKey = strings.TrimSpace(in.RequestKey); in.RequestKey != "" {
		if len(in.RequestKey) > maxRequestKey {
			return RenewalSent{}, false, ErrKeyTooLong
		}
		sum := sha256.Sum256([]byte(in.RequestKey))
		hash = hex.EncodeToString(sum[:])
	}
	row := teamaudit.Record{Action: teamaudit.ActionMembershipRenewalMail}
	var known bool
	if row.Actor, known = teamaudit.ActorFrom(ctx); !known {
		return RenewalSent{}, false, teamaudit.ErrUnavailable
	}
	current, previous, err := r.Store.renewalYears(ctx)
	if err != nil {
		return RenewalSent{}, false, err
	}
	people, err := r.lapsed(ctx, current, previous)
	if err != nil {
		return RenewalSent{}, false, err
	}
	var refs []uuid.UUID
	for _, person := range people {
		if person.fate() == renewalOwed {
			refs = append(refs, person.refs[0])
		}
	}
	id := uuid.Nil
	err = r.Store.write(ctx, []uuid.UUID{by}, func(tx pgx.Tx) error {
		if err := activeAccounts(ctx, tx, Entry{RecordedBy: by, ReceivedBy: by}); err != nil {
			return err
		}
		year, set, err := lockYear(ctx, tx, current.SeasonID, `FOR UPDATE`)
		if err != nil {
			return err
		}
		now := r.Store.now().Truncate(time.Microsecond)
		if !set || year.StateOn(DayOf(now)) != YearCurrent {
			return ErrRenewalNoYear
		}
		last, lastHash, err := renewalSent(ctx, tx, current.SeasonID)
		switch {
		case err != nil:
			return err
		case last != nil && hash != "" && hash == lastHash:
			sent, replayed = *last, true
			return nil
		case last != nil && (in.SeenLast == nil || !in.SeenLast.Equal(last.At)):
			return &RenewalAlreadySentError{Last: *last}
		case len(refs) == 0:
			return ErrRenewalNoRecipients
		}
		row.After = &teamaudit.State{RenewalMail: &teamaudit.RenewalMailInfo{SeasonID: current.SeasonID.String(), People: len(refs)}}
		if id, err = r.Audit.Begin(ctx, row); err != nil {
			return err
		}
		dues := make([]time.Time, len(refs))
		for i := range refs {
			dues[i] = now.Add(time.Duration(i) * RenewalMailEvery)
		}
		if _, err := mailoutbox.EnqueueEach(ctx, tx, mailoutbox.KindClubMembershipRenewal, refs, dues); err != nil {
			return err
		}
		sent = RenewalSent{At: now, People: len(refs)}
		_, err = tx.Exec(ctx, `UPDATE seasons SET membership_renewal_sent_at = $2, membership_renewal_sent_count = $3,
			membership_renewal_request_hash = NULLIF($4, '') WHERE id = $1`, current.SeasonID, sent.At, sent.People, hash)
		return err
	})
	if id != uuid.Nil {
		finishAudit(ctx, r.Audit, r.logf, id, err)
	}
	if err != nil {
		return RenewalSent{}, false, err
	}
	return sent, replayed, nil
}

// DeliverMail sends the mail of the person of last year's record ref, unless
// it is not theirs to get any more: they renewed, turned the announcements
// off, or their record was cancelled or erased. While whose the addresses are
// cannot be read it waits. key is the queue row's: a try whose answer was lost
// goes under it again, another sending under its own.
func (r *Renewals) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	current, previous, err := r.Store.renewalYears(ctx)
	if errors.Is(err, ErrRenewalNoYear) || errors.Is(err, ErrRenewalNoPreviousYear) {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return err
	}
	people, err := r.lapsed(ctx, current, previous)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(people, func(p lapsed) bool { return slices.Contains(p.refs, ref) })
	// Two records that turned out to be one person's: the first one's mail.
	if i < 0 || people[i].fate() != renewalQueued || people[i].queued[0] != ref {
		return mailoutbox.ErrNothingToSend
	}
	person := people[i]
	if len(person.refs) > 1 {
		if sent, err := r.Store.renewalSentBeside(ctx, ref, person.refs); err != nil {
			return err
		} else if sent {
			return mailoutbox.ErrNothingToSend
		}
	}
	to := mail.NotificationRecipient{Email: person.email, Name: person.name}
	if account := person.reader.Account; account != uuid.Nil {
		of, err := r.Addresses.Of(ctx, account)
		if err != nil {
			return r.unavailable(err)
		}
		to = mail.NotificationRecipient{Sub: account, UnsubscribeURL: person.reader.UnsubscribeURL,
			AccountAddresses: of[account], TurnedOnAt: person.reader.TurnedOnAt}
	}
	return r.Mail.ClubMembershipRenewal(ctx, key, to, map[string]any{
		"YearLabel": current.Label(), "PreviousYearLabel": previous.Label(), "Amount": amount(current.FeeKurus), "PaymentLines": noteLines(current.PaymentNote),
	})
}

// noteLines are the payment note's lines, none for no note: a mail client may
// join lines that only a style keeps apart.
func noteLines(note string) []string {
	if note == "" {
		return []string{}
	}
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(note), "\n")
}

// renewalSentBeside is whether the sending that queued ref's mail has already
// mailed another of refs, one person's records: the rows of one sending share
// their time. One that was given up counts, SkyNotify may have taken it.
func (s *PostgresStore) renewalSentBeside(ctx context.Context, ref uuid.UUID, refs []uuid.UUID) (sent bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM mail_outbox q JOIN mail_outbox o ON o.kind = q.kind AND o.created_at = q.created_at
		WHERE q.kind = $1 AND q.ref_id = $2 AND q.done_at IS NULL AND o.ref_id = ANY($3::uuid[]) AND o.outcome <> 'skipped')`,
		string(mailoutbox.KindClubMembershipRenewal), ref, refs).Scan(&sent)
	return sent, err
}
