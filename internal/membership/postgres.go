package membership

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

// yearOverlapConstraint keeps two years from sharing a day.
const yearOverlapConstraint = "seasons_membership_year_excl"

// PostgresStore keeps the years on seasons and the records in
// club_memberships.
type PostgresStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
	// tellMembers: a record and its cancellation queue their mail
	// (NotifyMembers).
	tellMembers bool
}

// NewPostgresStore reads the time from now; nil is the system clock.
func NewPostgresStore(pool *pgxpool.Pool, now func() time.Time) *PostgresStore {
	if now == nil {
		now = time.Now
	}
	return &PostgresStore{pool: pool, now: now}
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// write runs do in one transaction. An account's erasure and another write
// about the same people wait for it, or it for them: their subject locks
// first, in one order, then the table's, which the erasure takes before any
// row. So no record lands for a person whose erasure has read the table.
func (s *PostgresStore) write(ctx context.Context, people []uuid.UUID, do func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := subjectlock.LockMany(ctx, tx, people...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE club_memberships IN ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// yearColumns are a Season s's membership columns, with who changed them as
// yu (yearJoin).
const (
	yearColumns = `s.id, to_char(s.membership_starts_on, 'YYYY-MM-DD'), to_char(s.membership_ends_on, 'YYYY-MM-DD'),
	COALESCE(s.membership_fee_kurus, 0), COALESCE(s.membership_payment_note, ''),
	s.membership_updated_by, btrim(COALESCE(yu.first_name, '') || ' ' || COALESCE(yu.last_name, '')), s.membership_updated_at`
	yearJoin = ` LEFT JOIN users yu ON yu.id = s.membership_updated_by`
)

// scanYear reads yearColumns; set is false for a Season without a membership
// year.
func scanYear(row pgx.Row) (y Year, set bool, err error) {
	var startsOn, endsOn *string
	var by actorColumns
	if err := row.Scan(&y.SeasonID, &startsOn, &endsOn, &y.FeeKurus, &y.PaymentNote, &by.id, &by.name, &y.UpdatedAt); err != nil {
		return Year{}, false, err
	}
	if startsOn == nil || endsOn == nil {
		return y, false, nil
	}
	y.StartsOn, y.EndsOn, y.UpdatedBy = Day(*startsOn), Day(*endsOn), by.actor()
	return y, true, nil
}

type actorColumns struct {
	id   *uuid.UUID
	name string
}

func (c actorColumns) actor() *Actor {
	if c.id == nil {
		return nil
	}
	return &Actor{ID: *c.id, Name: c.name}
}

// lockYear reads a Season's year and holds the row: FOR SHARE for a record,
// FOR UPDATE for a change of the year, so a record never copies a fee or a
// day that is being changed.
func lockYear(ctx context.Context, tx pgx.Tx, seasonID uuid.UUID, strength string) (Year, bool, error) {
	y, set, err := scanYear(tx.QueryRow(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+`
		WHERE s.id = $1 AND s.archived_at IS NULL `+strength+` OF s`, seasonID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Year{}, false, ErrNotFound
	}
	return y, set, err
}

// SetYear writes a Season's membership year and returns the one before, nil
// for a first one. A year that is over takes no change, and no year is set to
// be over; one with records never begins later than it did.
func (s *PostgresStore) SetYear(ctx context.Context, seasonID uuid.UUID, in YearSettings, by uuid.UUID) (before *Year, after Year, err error) {
	return s.setYear(ctx, seasonID, in, by, func(*Year) error { return nil })
}

// setYear is SetYear that first tells changing the year before, read under
// the Season's lock: nobody changes it between the two. Its error is the
// answer, and nothing is written. A Season that is not there is not told of.
func (s *PostgresStore) setYear(ctx context.Context, seasonID uuid.UUID, in YearSettings, by uuid.UUID, changing func(before *Year) error) (before *Year, after Year, err error) {
	if in, err = in.checked(); err != nil {
		return nil, Year{}, err
	}
	err = s.write(ctx, []uuid.UUID{by}, func(tx pgx.Tx) error {
		old, set, err := lockYear(ctx, tx, seasonID, `FOR UPDATE`)
		if err != nil {
			return err
		}
		if set {
			before = &old
		}
		if err := changing(before); err != nil {
			return err
		}
		now := s.now()
		today := DayOf(now)
		if in.EndsOn < today || (set && old.EndsOn < today) {
			return ErrYearClosed
		}
		if set {
			if in.StartsOn > old.StartsOn {
				var recorded bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM club_memberships WHERE season_id = $1)`, seasonID).Scan(&recorded); err != nil {
					return err
				}
				if recorded {
					return ErrYearHasPayments
				}
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE seasons
			SET membership_starts_on = $2::date, membership_ends_on = $3::date, membership_fee_kurus = $4,
				membership_payment_note = NULLIF($5, ''), membership_updated_by = $6, membership_updated_at = $7
			WHERE id = $1`,
			seasonID, string(in.StartsOn), string(in.EndsOn), in.FeeKurus, in.PaymentNote, by, now); err != nil {
			switch {
			case subjectlock.IsInactiveAccountReference(err):
				return ErrForbidden
			case isYearOverlap(err):
				return ErrYearOverlap
			}
			return err
		}
		after, _, err = scanYear(tx.QueryRow(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+` WHERE s.id = $1`, seasonID))
		return err
	})
	if err != nil {
		return nil, Year{}, err
	}
	return before, after, nil
}

// isYearOverlap reports whether err is the database refusing two years that
// share a day.
func isYearOverlap(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.ConstraintName == yearOverlapConstraint
}

// Year is a Season's membership year; ErrNotFound when it has none, or is
// archived.
func (s *PostgresStore) Year(ctx context.Context, seasonID uuid.UUID) (Year, error) {
	y, set, err := scanYear(s.pool.QueryRow(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+`
		WHERE s.id = $1 AND s.archived_at IS NULL`, seasonID))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !set) {
		return Year{}, ErrNotFound
	}
	return y, err
}

// CurrentYear is the year today is in; ok is false when none is.
func (s *PostgresStore) CurrentYear(ctx context.Context) (y Year, ok bool, err error) {
	y, ok, err = scanYear(s.pool.QueryRow(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+`
		WHERE s.archived_at IS NULL AND s.membership_starts_on <= $1::date AND s.membership_ends_on >= $1::date`,
		string(DayOf(s.now()))))
	if errors.Is(err, pgx.ErrNoRows) {
		return Year{}, false, nil
	}
	return y, ok, err
}

// standing are the records that make a Year member: what is counted as the
// year's members.
const standing = `m.cancelled_at IS NULL AND m.erased_at IS NULL`

// memberJoins are the accounts a record m names, and the standing record d it
// repeats.
const memberJoins = `
	LEFT JOIN users u ON u.id = m.user_id
	LEFT JOIN users rb ON rb.id = m.received_by
	LEFT JOIN users wb ON wb.id = m.recorded_by
	LEFT JOIN users cb ON cb.id = m.cancelled_by
	LEFT JOIN club_memberships d ON d.id = m.duplicate_of AND d.cancelled_at IS NULL AND d.erased_at IS NULL`

const (
	memberName  = `COALESCE(m.person_name, btrim(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')))`
	memberEmail = `COALESCE(m.person_email, u.email, '')`
	// memberColumns are a record m's, over memberJoins.
	memberColumns = `m.id, m.season_id,
	CASE WHEN m.cancelled_at IS NOT NULL THEN 'cancelled' WHEN m.erased_at IS NOT NULL THEN 'erased'
		WHEN d.id IS NOT NULL THEN 'duplicate' WHEN m.user_id IS NULL THEN 'unlinked' ELSE 'active' END,
	m.user_id, ` + memberName + `, ` + memberEmail + `, m.amount_kurus, m.method,
	m.received_by, btrim(COALESCE(rb.first_name, '') || ' ' || COALESCE(rb.last_name, '')), to_char(m.received_on, 'YYYY-MM-DD'),
	m.recorded_by, btrim(COALESCE(wb.first_name, '') || ' ' || COALESCE(wb.last_name, '')), m.recorded_at,
	m.cancelled_at, m.cancelled_by, btrim(COALESCE(cb.first_name, '') || ' ' || COALESCE(cb.last_name, '')),
	m.linked_at, COALESCE(m.link_source, ''), d.id, m.mail_sends, m.mail_last_at, m.erased_at`
)

func scanMembership(row pgx.Row) (Membership, error) {
	var m Membership
	var received, recorded, cancelled actorColumns
	err := row.Scan(&m.ID, &m.SeasonID, &m.State, &m.UserID, &m.Name, &m.Email, &m.AmountKurus, &m.Method,
		&received.id, &received.name, &m.ReceivedOn, &recorded.id, &recorded.name, &m.RecordedAt,
		&m.CancelledAt, &cancelled.id, &cancelled.name, &m.LinkedAt, &m.LinkSource, &m.DuplicateOf,
		&m.MailSends, &m.MailLastAt, &m.ErasedAt)
	if err != nil {
		return Membership{}, err
	}
	m.ReceivedBy, m.RecordedBy, m.CancelledBy = received.actor(), recorded.actor(), cancelled.actor()
	return m, nil
}

func scanMemberships(rows pgx.Rows, err error) ([]Membership, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Membership, 0)
	for rows.Next() {
		m, err := scanMembership(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// findMembership reads the one record where names; ErrNotFound for none.
func findMembership(ctx context.Context, q querier, where string, args ...any) (Membership, error) {
	m, err := scanMembership(q.QueryRow(ctx, `SELECT `+memberColumns+` FROM club_memberships m`+memberJoins+` WHERE `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

// recorded is what the recorder's Idempotency-Key wrote before, cancelled or
// not; found is false for a new key or none.
func recorded(ctx context.Context, q querier, in Entry) (first Membership, found bool, err error) {
	hash := in.requestHash()
	if hash == "" {
		return Membership{}, false, nil
	}
	first, err = findMembership(ctx, q, `m.recorded_by = $1 AND m.request_hash = $2`, in.RecordedBy, hash)
	switch {
	case errors.Is(err, ErrNotFound):
		return Membership{}, false, nil
	case err != nil:
		return Membership{}, false, err
	case !in.repeats(first):
		return Membership{}, false, ErrKeyReused
	}
	return first, true, nil
}

// Standing is the year's record that stands of the account or, without one,
// of any of the addresses; ErrNotFound for none.
func (s *PostgresStore) Standing(ctx context.Context, seasonID, userID uuid.UUID, addresses []string) (Membership, error) {
	return findMembership(ctx, s.pool, `m.season_id = $1 AND `+standing+` AND (m.user_id = $2 OR m.person_email = ANY($3::text[]))
		ORDER BY m.user_id NULLS LAST, m.recorded_at, m.id LIMIT 1`, seasonID, userID, addresses)
}

// activeAccount is a condition on users u.
const activeAccount = `u.account_state = 'active' AND NOT EXISTS (SELECT 1 FROM account_deletion_requests r WHERE r.subject_id = u.id)`

const accountName = `btrim(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, ''))`

// Account is the active account of the id; ErrNotFound for none.
func (s *PostgresStore) Account(ctx context.Context, id uuid.UUID) (Actor, error) {
	account := Actor{ID: id}
	err := s.pool.QueryRow(ctx, `SELECT `+accountName+` FROM users u WHERE u.id = $1 AND `+activeAccount, id).Scan(&account.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return Actor{}, ErrNotFound
	}
	return account, err
}

// Person is an account a payment can be recorded for.
type Person struct {
	ID    uuid.UUID
	Name  string
	Email string
	// YearMember is whether they are a member of the current year.
	YearMember bool
}

// People are the active accounts whose name has query in it, whatever
// letters it was typed with, or whose address is query, whole: a part of an
// address would tell a caller, letter by letter, what the answer masks.
func (s *PostgresStore) People(ctx context.Context, query string, limit int) ([]Person, error) {
	rows, err := s.pool.Query(ctx, `SELECT u.id, `+accountName+`, COALESCE(u.email, '') FROM users u
		WHERE `+activeAccount+` AND (strpos(core_name_fold(`+accountName+`), core_name_fold($1)) > 0
			OR lower(u.email) = lower($1) OR lower(u.school_email) = lower($1))
		ORDER BY core_name_fold(u.last_name), core_name_fold(u.first_name), u.id LIMIT $2`, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Person, 0)
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Email); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Record writes a payment. The same Idempotency-Key of the same recorder
// answers with its first record, replayed true, or ErrKeyReused when that one
// is of something else. A person who has a record that stands in the year is
// an *ExistsError.
func (s *PostgresStore) Record(ctx context.Context, in Entry) (m Membership, replayed bool, err error) {
	if in, err = in.checked(); err != nil {
		return Membership{}, false, err
	}
	err = s.write(ctx, []uuid.UUID{in.UserID, in.ReceivedBy, in.RecordedBy}, func(tx pgx.Tx) error {
		// The recorder's lock has one request of a key here at a time.
		if m, replayed, err = recorded(ctx, tx, in); err != nil || replayed {
			return err
		}
		if err := activeAccounts(ctx, tx, in); err != nil {
			return err
		}
		year, set, err := lockYear(ctx, tx, in.SeasonID, `FOR SHARE`)
		if err != nil {
			return err
		}
		if !set {
			return ErrYearNotSet
		}
		// Read once every lock is held: a request that waited over midnight
		// is judged on the new day.
		now := s.now()
		today := DayOf(now)
		if in.ReceivedOn == "" {
			in.ReceivedOn = today
		}
		if err := year.takes(in.ReceivedOn, today); err != nil {
			return err
		}
		var entered int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM club_memberships WHERE recorded_by = $1 AND recorded_at > $2`,
			in.RecordedBy, now.Add(-24*time.Hour)).Scan(&entered); err != nil {
			return err
		}
		if entered >= RecordsPerDay {
			return ErrRecordLimit
		}
		if m, err = insertRecord(ctx, tx, in, year, now); err != nil || !s.tellMembers {
			return err
		}
		m, err = s.mailRecorded(ctx, tx, m.ID, now)
		return err
	})
	if err != nil {
		return Membership{}, false, err
	}
	return m, replayed, nil
}

// activeAccounts refuses an entry that names an account that is not active,
// by the field that names it.
func activeAccounts(ctx context.Context, tx pgx.Tx, in Entry) error {
	var active []uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT ARRAY(
		SELECT u.id FROM users u WHERE u.id = ANY($1::uuid[]) AND `+activeAccount+`)`,
		[]uuid.UUID{in.UserID, in.ReceivedBy, in.RecordedBy}).Scan(&active); err != nil {
		return err
	}
	switch {
	case !slices.Contains(active, in.RecordedBy):
		return ErrForbidden
	case in.UserID != uuid.Nil && !slices.Contains(active, in.UserID):
		return &InvalidError{Field: FieldUserID, Reason: ReasonAccount}
	case !slices.Contains(active, in.ReceivedBy):
		return &InvalidError{Field: FieldReceivedBy, Reason: ReasonAccount}
	}
	return nil
}

// insertRecord writes the entry, or answers with the record its person
// already has. The unique indexes decide between two at once: the later one
// waits for the first and then finds it.
func insertRecord(ctx context.Context, tx pgx.Tx, in Entry, year Year, now time.Time) (Membership, error) {
	var userID *uuid.UUID
	var linkedAt *time.Time
	var source *string
	if in.UserID != uuid.Nil {
		write := string(LinkWrite)
		userID, linkedAt, source = &in.UserID, &now, &write
	}
	// A second time only when the record in the way was cancelled meanwhile.
	for range 2 {
		id := uuid.New()
		tag, err := tx.Exec(ctx, `
			INSERT INTO club_memberships (id, season_id, user_id, person_name, person_email, amount_kurus, method,
				received_by, received_on, recorded_by, recorded_at, request_hash, linked_at, link_source)
			VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7, $8, $9::date, $10, $11, NULLIF($12, ''), $13, $14)
			ON CONFLICT DO NOTHING`,
			id, in.SeasonID, userID, in.Name, in.Email, year.FeeKurus, string(in.Method),
			in.ReceivedBy, string(in.ReceivedOn), in.RecordedBy, now, in.requestHash(), linkedAt, source)
		if subjectlock.IsInactiveAccountReference(err) {
			return Membership{}, ErrForbidden
		}
		if err != nil {
			return Membership{}, err
		}
		if tag.RowsAffected() == 1 {
			return findMembership(ctx, tx, `m.id = $1`, id)
		}
		existing, err := findMembership(ctx, tx, `m.season_id = $1 AND m.cancelled_at IS NULL AND (m.user_id = $2 OR m.person_email = $3)`,
			in.SeasonID, userID, in.Email)
		if err == nil {
			return Membership{}, &ExistsError{Existing: existing}
		}
		if !errors.Is(err, ErrNotFound) {
			return Membership{}, err
		}
	}
	return Membership{}, errors.New("membership: the record kept meeting another")
}

// Cancel marks a record as entered by mistake: it is out of the year's
// members and total, and the person can be recorded again. A cancelled record
// stays one.
func (s *PostgresStore) Cancel(ctx context.Context, id, by uuid.UUID) (m Membership, err error) {
	err = s.write(ctx, []uuid.UUID{by}, func(tx pgx.Tx) error {
		if s.tellMembers {
			if err := lockPerson(ctx, tx, id); err != nil {
				return err
			}
		}
		now := s.now()
		tag, err := tx.Exec(ctx, `UPDATE club_memberships SET cancelled_at = $2, cancelled_by = $3 WHERE id = $1 AND cancelled_at IS NULL`,
			id, now, by)
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if m, err = findMembership(ctx, tx, `m.id = $1`, id); err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrAlreadyCancelled
		}
		if s.tellMembers {
			return s.mailCancelled(ctx, tx, id, now)
		}
		return nil
	})
	if err != nil {
		return Membership{}, err
	}
	return m, nil
}

// YearSummary is a year with its numbers.
type YearSummary struct {
	Year
	State YearState
	// Members are the records that stand: people without an account too, and
	// a duplicate until it is cancelled. Unlinked are those without an
	// account, Duplicates those of them whose account has another record.
	Members, Unlinked, Duplicates, Cancelled int
	// AmountKurus is the money of the records not cancelled, a member's whose
	// account is erased included: it was received.
	AmountKurus int64
	// Receivers is AmountKurus by who took it, the most first.
	Receivers []ReceiverTotal
}

// ReceiverTotal is what one account took in a year; Receiver is nil for the
// erased ones together.
type ReceiverTotal struct {
	Receiver    *Actor
	Payments    int
	AmountKurus int64
}

// Years are the membership years with their numbers, the newest first. The
// years to come are among them, with YearUpcoming.
func (s *PostgresStore) Years(ctx context.Context) ([]YearSummary, error) {
	today := DayOf(s.now())
	rows, err := s.pool.Query(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+`
		WHERE s.archived_at IS NULL AND s.membership_starts_on IS NOT NULL ORDER BY s.membership_starts_on DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]YearSummary, 0)
	index := make(map[uuid.UUID]int)
	for rows.Next() {
		y, _, err := scanYear(rows)
		if err != nil {
			return nil, err
		}
		index[y.SeasonID] = len(out)
		out = append(out, YearSummary{Year: y, State: y.StateOn(today), Receivers: []ReceiverTotal{}})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// One statement, so the total and its parts are of the same moment.
	totals, err := s.pool.Query(ctx, `
		SELECT t.*, btrim(COALESCE(rb.first_name, '') || ' ' || COALESCE(rb.last_name, '')) AS name
		FROM (
			SELECT m.season_id, m.received_by,
				count(*) FILTER (WHERE `+standing+`) AS members,
				count(*) FILTER (WHERE `+standing+` AND m.user_id IS NULL) AS unlinked,
				count(*) FILTER (WHERE `+standing+` AND d.id IS NOT NULL) AS duplicates,
				count(*) FILTER (WHERE m.cancelled_at IS NOT NULL) AS cancelled,
				count(*) FILTER (WHERE m.cancelled_at IS NULL) AS payments,
				COALESCE(sum(m.amount_kurus) FILTER (WHERE m.cancelled_at IS NULL), 0)::bigint AS amount
			FROM club_memberships m
			LEFT JOIN club_memberships d ON d.id = m.duplicate_of AND d.cancelled_at IS NULL AND d.erased_at IS NULL
			GROUP BY m.season_id, m.received_by) t
		LEFT JOIN users rb ON rb.id = t.received_by
		ORDER BY t.amount DESC, name, t.received_by`)
	if err != nil {
		return nil, err
	}
	defer totals.Close()
	for totals.Next() {
		var season uuid.UUID
		var receiver actorColumns
		var members, unlinked, duplicates, cancelled, payments int
		var amount int64
		if err := totals.Scan(&season, &receiver.id, &members, &unlinked, &duplicates, &cancelled, &payments, &amount, &receiver.name); err != nil {
			return nil, err
		}
		i, ok := index[season]
		if !ok {
			continue
		}
		y := &out[i]
		y.Members += members
		y.Unlinked += unlinked
		y.Duplicates += duplicates
		y.Cancelled += cancelled
		y.AmountKurus += amount
		if payments > 0 {
			y.Receivers = append(y.Receivers, ReceiverTotal{Receiver: receiver.actor(), Payments: payments, AmountKurus: amount})
		}
	}
	return out, totals.Err()
}

// ListQuery is a page of a year's records.
type ListQuery struct {
	SeasonID uuid.UUID
	// Query matches a part of the member's name, whatever letters it was
	// typed with, a part of the address of a record without an account, or
	// an account's address, whole (People).
	Query string
	// WholeAddress matches the address of a record without an account only
	// whole too.
	WholeAddress bool
	// State keeps the records of one view: StateActive all that stand (the
	// year's members), StateUnlinked those of them without an account,
	// StateDuplicate those that repeat another, StateCancelled the cancelled
	// ones; "" every record, an erased member's too.
	State         State
	Offset, Limit int
}

// ListPage is a page of records and how many the query has.
type ListPage struct {
	Items []Membership
	Total int
}

// List is a year's records, the last recorded first.
func (s *PostgresStore) List(ctx context.Context, q ListQuery) (ListPage, error) {
	typed := `strpos(m.person_email, lower($2)) > 0`
	if q.WholeAddress {
		typed = `m.person_email = lower($2)`
	}
	where := `m.season_id = $1 AND ($2 = '' OR strpos(core_name_fold(` + memberName + `), core_name_fold($2)) > 0
		OR ` + typed + ` OR lower(u.email) = lower($2))`
	switch q.State {
	case "":
	case StateActive:
		where += ` AND ` + standing
	case StateUnlinked:
		where += ` AND ` + standing + ` AND m.user_id IS NULL`
	case StateDuplicate:
		where += ` AND ` + standing + ` AND d.id IS NOT NULL`
	case StateCancelled:
		where += ` AND m.cancelled_at IS NOT NULL`
	default:
		return ListPage{}, errors.New("membership: no such view")
	}
	from := ` FROM club_memberships m` + memberJoins + ` WHERE ` + where
	needle := strings.Join(strings.Fields(q.Query), " ")
	page := ListPage{Items: []Membership{}}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)`+from, q.SeasonID, needle).Scan(&page.Total); err != nil {
		return ListPage{}, err
	}
	if q.Offset >= page.Total {
		return page, nil
	}
	items, err := scanMemberships(s.pool.Query(ctx, `SELECT `+memberColumns+from+`
		ORDER BY m.recorded_at DESC, m.id OFFSET $3 LIMIT $4`, q.SeasonID, needle, q.Offset, q.Limit))
	if err != nil {
		return ListPage{}, err
	}
	page.Items = items
	return page, nil
}

// WithoutAccount is a member of a year whose record names no account yet. Name
// and Email are empty once their retention passed.
type WithoutAccount struct {
	ID          uuid.UUID
	Name, Email string
}

// YearAccounts is the accounts of the year's members, and its members whose
// record names none: a record that repeats a standing one is nobody more.
// Whose an address is, is not decided here (commpref.Recipients).
func (s *PostgresStore) YearAccounts(ctx context.Context, seasonID uuid.UUID) (ids []uuid.UUID, others []WithoutAccount, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.user_id, m.id, COALESCE(m.person_name, ''), COALESCE(m.person_email, '')
		FROM club_memberships m
		LEFT JOIN club_memberships d ON d.id = m.duplicate_of AND d.cancelled_at IS NULL AND d.erased_at IS NULL
		WHERE m.season_id = $1 AND (m.user_id IS NOT NULL OR d.id IS NULL) AND `+standing, seasonID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var account uuid.NullUUID
		var other WithoutAccount
		if err := rows.Scan(&account, &other.ID, &other.Name, &other.Email); err != nil {
			return nil, nil, err
		}
		if account.Valid {
			ids = append(ids, account.UUID)
		} else {
			others = append(others, other)
		}
	}
	return ids, others, rows.Err()
}

// YearMembers is which of the accounts are members of the year, in one query.
func (s *PostgresStore) YearMembers(ctx context.Context, seasonID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT m.user_id FROM club_memberships m
		WHERE m.season_id = $1 AND m.user_id = ANY($2::uuid[]) AND `+standing, seasonID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// AccountAddresses is which of the addresses an account has in core's own
// rows, as its Primary or School e-mail and verified or not, by the normalised
// address. An erased account has none.
func (s *PostgresStore) AccountAddresses(ctx context.Context, addresses []string) (map[string]bool, error) {
	wanted := normalizedAddresses(addresses)
	if len(wanted) == 0 {
		return map[string]bool{}, nil
	}
	return s.addressSet(ctx, `SELECT a.address FROM users u
		CROSS JOIN LATERAL (VALUES (lower(btrim(u.email))), (lower(btrim(u.school_email)))) a (address)
		WHERE a.address = ANY($1::text[])`, wanted)
}

func normalizedAddresses(addresses []string) []string {
	out := make([]string, 0, len(addresses))
	for _, address := range addresses {
		if address = identity.NormalizeAddress(address); address != "" {
			out = append(out, address)
		}
	}
	return out
}

func (s *PostgresStore) addressSet(ctx context.Context, query string, args ...any) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(found))
	for _, address := range found {
		out[address] = true
	}
	return out, nil
}

// YearAddresses is which of the addresses are those of the year's members
// without an account, by the normalised address. An account's own addresses
// are not among them.
func (s *PostgresStore) YearAddresses(ctx context.Context, seasonID uuid.UUID, addresses []string) (map[string]bool, error) {
	wanted := normalizedAddresses(addresses)
	if len(wanted) == 0 {
		return map[string]bool{}, nil
	}
	return s.addressSet(ctx, `SELECT m.person_email FROM club_memberships m
		WHERE m.season_id = $1 AND m.person_email = ANY($2::text[]) AND `+standing, seasonID, wanted)
}

// PersonMembership is a record of a person with its year.
type PersonMembership struct {
	Membership
	Year Year
}

// History is an account's records, the newest year first, the cancelled ones
// too.
func (s *PostgresStore) History(ctx context.Context, userID uuid.UUID) ([]PersonMembership, error) {
	items, err := scanMemberships(s.pool.Query(ctx, `SELECT `+memberColumns+` FROM club_memberships m`+memberJoins+`
		JOIN seasons s ON s.id = m.season_id
		WHERE m.user_id = $1 ORDER BY s.membership_starts_on DESC, m.recorded_at DESC, m.id`, userID))
	if err != nil {
		return nil, err
	}
	out := make([]PersonMembership, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(items))
	for _, m := range items {
		ids = append(ids, m.SeasonID)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+yearColumns+` FROM seasons s`+yearJoin+` WHERE s.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	years := make(map[uuid.UUID]Year)
	for rows.Next() {
		y, _, err := scanYear(rows)
		if err != nil {
			return nil, err
		}
		years[y.SeasonID] = y
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, m := range items {
		out = append(out, PersonMembership{Membership: m, Year: years[m.SeasonID]})
	}
	return out, nil
}
