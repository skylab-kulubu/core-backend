package membership

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// ModeEnv serves the membership routes (docs/club-membership.md).
const ModeEnv = "CLUB_MEMBERSHIP"

// EnabledFromEnv reads CLUB_MEMBERSHIP.
func EnabledFromEnv(getenv func(string) string) (bool, error) {
	switch strings.TrimSpace(getenv(ModeEnv)) {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, fmt.Errorf("%s must be on or off", ModeEnv)
}

const (
	// PeopleQueryMin is the fewest letters a people search takes, PeopleMax
	// the most people it answers with.
	PeopleQueryMin = 3
	PeopleMax      = 10

	// searchAddressTimeout bounds the wait of Members for the accounts'
	// addresses, which a cold directory reads from Keycloak.
	searchAddressTimeout = 2 * time.Second
)

// ErrQueryTooShort is a people search of fewer than PeopleQueryMin letters.
var ErrQueryTooShort = errors.New("membership: the query is too short")

// Addresses are the accounts' verified addresses.
type Addresses interface {
	// Owner is the one enabled account that holds the address; false for
	// none and for more than one.
	Owner(ctx context.Context, address string) (uuid.UUID, bool, error)
	// Of are the addresses each of the accounts owns.
	Of(ctx context.Context, accounts ...uuid.UUID) (map[uuid.UUID][]string, error)
}

// Groups are the Group paths of a person whose token names none.
type Groups interface {
	Paths(ctx context.Context, userID uuid.UUID) (paths []string, remembered bool, err error)
}

// Service answers the routes: who may (authz.TypeMembership), then the store.
type Service struct {
	Store     *PostgresStore
	Authz     authz.Authorizer
	Addresses Addresses
	Groups    Groups
	Audit     teamaudit.Writer
	// PrivilegedRoots and LeaderSubgroups tell a team member
	// (authz.MemberPath).
	PrivilegedRoots, LeaderSubgroups []string
	// Logf logs what the caller is not told; nil is log.Printf. It is given
	// no name, address or amount.
	Logf func(string, ...any)
}

func (s *Service) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// may is the caller's account when the action is theirs to take.
func (s *Service) may(p authz.Principal, action authz.Action) (uuid.UUID, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || !s.Authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, action) {
		return uuid.Nil, ErrForbidden
	}
	return id, nil
}

// upcoming reports whether the caller sees years that have not begun: only
// who sets them.
func (s *Service) upcoming(p authz.Principal) bool {
	return s.Authz.Allow(p, authz.Resource{Type: authz.TypeMembership}, authz.Update)
}

// Years are the years with their numbers, the newest first.
func (s *Service) Years(ctx context.Context, p authz.Principal) ([]YearSummary, error) {
	if _, err := s.may(p, authz.Read); err != nil {
		return nil, err
	}
	years, err := s.Store.Years(ctx)
	if err != nil {
		return nil, err
	}
	if !s.upcoming(p) {
		years = slices.DeleteFunc(years, func(y YearSummary) bool { return y.State == YearUpcoming })
	}
	return years, nil
}

// SetYear writes a Season's year, recorded in the Team audit record: its row
// is opened under the Season's lock, with the year this change replaces, and
// without a row there is no change. A Season that is not there has no row.
func (s *Service) SetYear(ctx context.Context, p authz.Principal, seasonID uuid.UUID, in YearSettings) (Year, YearState, error) {
	by, err := s.may(p, authz.Update)
	if err != nil {
		return Year{}, "", err
	}
	if in, err = in.checked(); err != nil {
		return Year{}, "", err
	}
	row := teamaudit.Record{Action: teamaudit.ActionMembershipYear}
	var known bool
	if row.Actor, known = teamaudit.ActorFrom(ctx); !known {
		return Year{}, "", teamaudit.ErrUnavailable
	}
	id := uuid.Nil
	_, after, err := s.Store.setYear(ctx, seasonID, in, by, func(old *Year) (err error) {
		var note string
		if old != nil {
			row.Before, note = yearRecord(seasonID, old.StartsOn, old.EndsOn, old.FeeKurus, false), old.PaymentNote
		}
		row.After = yearRecord(seasonID, in.StartsOn, in.EndsOn, in.FeeKurus, in.PaymentNote != note)
		id, err = s.Audit.Begin(ctx, row)
		return err
	})
	if id == uuid.Nil {
		return Year{}, "", err
	}
	finishAudit(ctx, s.Audit, s.logf, id, err)
	if err != nil {
		return Year{}, "", err
	}
	return after, after.StateOn(DayOf(s.Store.now())), nil
}

// finishAudit closes the row id of a write that ended with err.
func finishAudit(ctx context.Context, audit teamaudit.Writer, logf func(string, ...any), id uuid.UUID, err error) {
	outcome, code := teamaudit.OutcomeOK, ""
	if err != nil {
		if code = refusalCode(err); code == "" {
			// A lost connection may have come after the commit.
			logf("club membership: audit record %s stays pending: outcome unknown", id)
			return
		}
		outcome = teamaudit.OutcomeFailed
	}
	if err := audit.Finish(ctx, id, outcome, code, nil); err != nil {
		logf("club membership: audit record %s stays pending: %v", id, err)
	}
}

func yearRecord(seasonID uuid.UUID, startsOn, endsOn Day, fee int, noteChanged bool) *teamaudit.State {
	return &teamaudit.State{MembershipYear: &teamaudit.MembershipYearInfo{
		SeasonID: seasonID.String(), StartsOn: string(startsOn), EndsOn: string(endsOn), FeeKurus: fee, NoteChanged: noteChanged,
	}}
}

// refusalCode is the code of a write a rule refused; "" for a failure that
// does not say whether it was made.
func refusalCode(err error) string {
	var refused *RefusalError
	switch {
	case errors.As(err, &refused):
		return refused.Code
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	}
	return ""
}

// List is a page of a year's records. A year that has not begun is not there
// for who does not see it. The address typed for a person without an account
// is for who records, to be checked: a reader gets it masked and finds it
// only whole.
func (s *Service) List(ctx context.Context, p authz.Principal, q ListQuery) (ListPage, error) {
	if _, err := s.may(p, authz.Read); err != nil {
		return ListPage{}, err
	}
	year, err := s.Store.Year(ctx, q.SeasonID)
	if err != nil {
		return ListPage{}, err
	}
	if year.StateOn(DayOf(s.Store.now())) == YearUpcoming && !s.upcoming(p) {
		return ListPage{}, ErrNotFound
	}
	_, err = s.may(p, authz.Create)
	q.WholeAddress = err != nil
	page, err := s.Store.List(ctx, q)
	if q.WholeAddress {
		for i, m := range page.Items {
			if m.UserID == nil && m.Email != "" {
				page.Items[i].Email = identity.MaskEmail(m.Email)
			}
		}
	}
	return page, err
}

func (s *Service) members() Members {
	return Members{Store: s.Store, Addresses: s.Addresses, Logf: s.Logf}
}

// People finds whom a payment is for.
func (s *Service) People(ctx context.Context, p authz.Principal, query string) ([]Person, error) {
	if _, err := s.may(p, authz.Create); err != nil {
		return nil, err
	}
	words := strings.Fields(query)
	if utf8.RuneCountInString(strings.Join(words, "")) < PeopleQueryMin {
		return nil, ErrQueryTooShort
	}
	people, err := s.Store.People(ctx, strings.Join(words, " "), PeopleMax)
	if err != nil || len(people) == 0 {
		return people, err
	}
	year, ok, err := s.Store.CurrentYear(ctx)
	if err != nil || !ok {
		return people, err
	}
	ids := make([]uuid.UUID, len(people))
	for i, person := range people {
		ids[i] = person.ID
	}
	// A record that waits for the account with an address of theirs counts
	// too, as Record refuses a second one. An answer without the addresses is
	// no harm: Record asks again.
	members, err := s.members().YearMembers(ctx, year.SeasonID, ids)
	if err != nil {
		return nil, err
	}
	for i, person := range people {
		people[i].YearMember = members[person.ID]
	}
	return people, nil
}

// Record writes a payment the caller took or was told of. replayed is true
// when the caller's Idempotency-Key wrote it before; that record may have
// been cancelled since, which its state tells.
//
// Beyond the store's rules: the person of an address that an open account
// has verified is that account. So such an address is refused for the
// account (AddressHasAccountError), and a second record of one person in a
// year is an ExistsError, whichever of the two each one names.
func (s *Service) Record(ctx context.Context, p authz.Principal, in Entry) (m Membership, replayed bool, err error) {
	if in.RecordedBy, err = s.may(p, authz.Create); err != nil {
		return Membership{}, false, err
	}
	if in, err = in.checked(); err != nil {
		return Membership{}, false, err
	}
	// First, so a repeated request answers as it did, whoever has verified
	// the address meanwhile.
	if m, replayed, err = recorded(ctx, s.Store.pool, in); err != nil || replayed {
		return m, replayed, err
	}
	if refusal := s.samePerson(ctx, in); refusal != nil {
		// What refuses it may be what the same request, sent twice, has
		// written since the look above: then it is a repeated one after all.
		if m, replayed, err = recorded(ctx, s.Store.pool, in); err != nil || replayed {
			return m, replayed, err
		}
		return Membership{}, false, refusal
	}
	return s.Store.Record(ctx, in)
}

// samePerson refuses an entry by what the accounts' verified addresses tell
// of its person.
func (s *Service) samePerson(ctx context.Context, in Entry) error {
	id := in.UserID
	if id == uuid.Nil {
		owner, ok, err := s.Addresses.Owner(ctx, in.Email)
		if err != nil {
			return s.unavailable(err)
		}
		if !ok {
			return nil
		}
		id = owner
	}
	account, err := s.Store.Account(ctx, id)
	if errors.Is(err, ErrNotFound) {
		// Not active: the store refuses a userId, and an address is taken as
		// one without an account.
		return nil
	}
	if err != nil {
		return err
	}
	addresses, err := s.Addresses.Of(ctx, id)
	if err != nil {
		return s.unavailable(err)
	}
	existing, err := s.Store.Standing(ctx, in.SeasonID, id, addresses[id])
	switch {
	case err == nil:
		return &ExistsError{Existing: existing}
	case !errors.Is(err, ErrNotFound):
		return err
	case in.UserID == uuid.Nil:
		return &AddressHasAccountError{Account: account}
	}
	return nil
}

func (s *Service) unavailable(err error) error {
	s.logf("club membership: verified addresses: %v", err)
	return ErrUnavailable
}

// Cancel marks a record as entered by mistake.
func (s *Service) Cancel(ctx context.Context, p authz.Principal, id uuid.UUID) (Membership, error) {
	by, err := s.may(p, authz.Delete)
	if err != nil {
		return Membership{}, err
	}
	return s.Store.Cancel(ctx, id, by)
}

// Status is a person's place in the current year.
type Status string

const (
	StatusMember    Status = "member"
	StatusNotMember Status = "not_member"
	// StatusNoYear: today is in no year. Nobody is a member, and nobody is
	// told to become one.
	StatusNoYear Status = "no_year"
)

// Standing is a person in the current year.
type Standing struct {
	Status Status
	// Year is the current one; nil with StatusNoYear.
	Year *Year
	// Payment is their record in it; only with StatusMember, and nil while it
	// waits for the next pass to link it (Members): until then it is told to
	// nobody whose it is.
	Payment *Membership
	// unsure: a record that waits could not be looked for.
	unsure bool
}

// standing is the person's place in the current year, by their records and by
// one that waits for them.
func (s *Service) standing(ctx context.Context, person uuid.UUID, history []PersonMembership) (Standing, error) {
	year, ok, err := s.Store.CurrentYear(ctx)
	if err != nil {
		return Standing{}, err
	}
	if !ok {
		return Standing{Status: StatusNoYear}, nil
	}
	out := Standing{Status: StatusNotMember, Year: &year}
	for _, m := range history {
		if m.SeasonID == year.SeasonID && m.State == StateActive {
			out.Status, out.Payment = StatusMember, &m.Membership
			return out, nil
		}
	}
	members, whole, err := s.members().yearMembers(ctx, year.SeasonID, []uuid.UUID{person})
	if err != nil {
		return Standing{}, err
	}
	if out.unsure = !whole; members[person] {
		out.Status = StatusMember
	}
	return out, nil
}

// PersonRecords is a person's card: their place in the current year and
// their records, the newest year first, the cancelled ones too.
type PersonRecords struct {
	Standing
	Items []PersonMembership
	// Today judges the years of Items.
	Today Day
}

// Of is an account's records; ErrNotFound when it is not there.
func (s *Service) Of(ctx context.Context, p authz.Principal, userID uuid.UUID) (PersonRecords, error) {
	if _, err := s.may(p, authz.Read); err != nil {
		return PersonRecords{}, err
	}
	if _, err := s.Store.Account(ctx, userID); err != nil {
		return PersonRecords{}, err
	}
	history, err := s.Store.History(ctx, userID)
	if err != nil {
		return PersonRecords{}, err
	}
	standing, err := s.standing(ctx, userID, history)
	return PersonRecords{Standing: standing, Items: history, Today: DayOf(s.Store.now())}, err
}

// Mine is what a person is told of their own membership.
type Mine struct {
	Standing
	// Reminder is whether to tell them to become a member: a team member
	// who is not one this year. It is false too while the verified addresses
	// cannot be read: better none than one to somebody who paid.
	Reminder bool
	// Past are the labels of the years they were a member of, the newest
	// first.
	Past []string
}

// Mine is the caller's own membership. No year to come is in it.
func (s *Service) Mine(ctx context.Context, p authz.Principal) (Mine, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil || p.ServiceAccount || p.Product != "" {
		return Mine{}, ErrForbidden
	}
	history, err := s.Store.History(ctx, id)
	if err != nil {
		return Mine{}, err
	}
	standing, err := s.standing(ctx, id, history)
	if err != nil {
		return Mine{}, err
	}
	out := Mine{Standing: standing, Past: []string{}}
	today := DayOf(s.Store.now())
	for _, m := range history {
		if m.State == StateActive && m.Year.StateOn(today) == YearPast {
			out.Past = append(out.Past, m.Year.Label())
		}
	}
	out.Reminder = out.Status == StatusNotMember && !out.unsure && s.inTeam(ctx, id, p.Groups)
	return out, nil
}

// inTeam reports whether the person is a team member, from the token's
// Groups or, for a client whose tokens carry none, from Keycloak. Unread is
// false: a missing reminder is better than a wrong one.
func (s *Service) inTeam(ctx context.Context, id uuid.UUID, paths []string) bool {
	if len(paths) == 0 {
		var err error
		if paths, _, err = s.Groups.Paths(ctx, id); err != nil {
			s.logf("club membership: no reminder, the person's Groups cannot be read: %v", err)
			return false
		}
	}
	return slices.ContainsFunc(paths, func(path string) bool {
		return authz.MemberPath(path, s.PrivilegedRoots, s.LeaderSubgroups)
	})
}
