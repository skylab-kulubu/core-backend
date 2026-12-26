package commpref

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// The membership year in the two questions (docs/news-audience.md): a News
// send to the year's members, and whether a recipient is one of them. Both
// read the records as they are at the question, and neither ever answers
// with more people when it cannot read the year: it refuses, or says no.

var (
	// ErrYearMembersOff is a question about the year's members while the club
	// memberships are off (CLUB_MEMBERSHIP).
	ErrYearMembersOff = errors.New("communication preference: the club memberships are off")
	// ErrYearNotSet: today is in no membership year.
	ErrYearNotSet = errors.New("communication preference: no membership year today")
	// ErrYearChanged: the year asked for is not today's.
	ErrYearChanged = errors.New("communication preference: another membership year")
	// ErrYearMembersUnavailable: the year or its members' records cannot be
	// read now.
	ErrYearMembersUnavailable = errors.New("communication preference: year members unavailable")
)

// YearMembership is what is read of the club memberships
// (membership.PostgresStore).
type YearMembership interface {
	CurrentYear(ctx context.Context) (membership.Year, bool, error)
	YearAccounts(ctx context.Context, seasonID uuid.UUID) (ids []uuid.UUID, others []membership.WithoutAccount, err error)
	YearMembers(ctx context.Context, seasonID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error)
	YearAddresses(ctx context.Context, seasonID uuid.UUID, addresses []string) (map[string]bool, error)
	AccountAddresses(ctx context.Context, addresses []string) (map[string]bool, error)
}

// AudienceYear is the membership year of an AudienceYearMembers audience.
type AudienceYear struct {
	SeasonID uuid.UUID `json:"seasonId" format:"uuid"`
	Label    string    `json:"label" example:"2026–2027"`
}

// SetYearMembership turns the year's members on, before anything runs.
// Without it an audience of them is refused (ErrYearMembersOff).
func (a *Audience) SetYearMembership(years YearMembership) {
	if a != nil {
		a.years = years
	}
}

// SetRecipients lets an audience hold the year's members who have no account
// (AudienceRequest.WithoutAccount), before anything runs: recipients says whose
// an address is. Without it they are counted (AudienceSkipped.NoAccount).
func (a *Audience) SetRecipients(recipients *Recipients) {
	if a != nil {
		a.recipients = recipients
	}
}

// SetYearMembership turns YearMember on, before anything runs. Without it
// nobody is a Year member.
func (r *Recipients) SetYearMembership(years YearMembership) {
	if r != nil {
		r.years = years
	}
}

// CurrentYear is today's membership year: ErrYearMembersOff or ErrYearNotSet
// when there is none to send to.
func (a *Audience) CurrentYear(ctx context.Context) (AudienceYear, error) {
	if a == nil || a.years == nil {
		return AudienceYear{}, ErrYearMembersOff
	}
	year, ok, err := a.years.CurrentYear(ctx)
	if err != nil {
		return AudienceYear{}, fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
	}
	if !ok {
		return AudienceYear{}, ErrYearNotSet
	}
	return AudienceYear{SeasonID: year.SeasonID, Label: year.Label()}, nil
}

// yearAudience is today's year with its members' accounts and its members
// whose record names none; ErrYearChanged when asked names another year.
func (a *Audience) yearAudience(ctx context.Context, asked uuid.UUID) (year AudienceYear, accounts map[uuid.UUID]bool, others []membership.WithoutAccount, err error) {
	if year, err = a.CurrentYear(ctx); err != nil {
		return AudienceYear{}, nil, nil, err
	}
	if asked != uuid.Nil && asked != year.SeasonID {
		return AudienceYear{}, nil, nil, ErrYearChanged
	}
	ids, others, err := a.years.YearAccounts(ctx, year.SeasonID)
	if err != nil {
		return AudienceYear{}, nil, nil, fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
	}
	accounts = make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		accounts[id] = true
	}
	return year, accounts, others, nil
}

// addressees are the year's members whose record names no account, by whose
// their address is.
type addressees struct {
	// free have an address no account has: the mail goes to it.
	free []membership.WithoutAccount
	// owners are the accounts that verified the address of a record the next
	// linking pass gives them: they are the members, at their own address.
	owners []uuid.UUID
	// taken is how many addresses an account has without having verified them,
	// or two accounts have: nobody is mailed for these records.
	taken int
	// unknown is how many records have no address any more.
	unknown int
}

// addresseesOf asks whose the addresses of others are, by the rule of the
// recipient question (markYearMembers); an answer it cannot give refuses the
// audience. The people of snap are read more often than its directory, so
// theirs are asked first.
func (a *Audience) addresseesOf(ctx context.Context, snap *audienceSnapshot, kind Kind, others []membership.WithoutAccount) (addressees, error) {
	var out addressees
	if len(others) == 0 {
		return out, nil
	}
	primaries := make(map[string]identity.AudiencePerson, len(snap.people))
	for _, p := range snap.people {
		address := normalizeAddress(p.Email)
		if address == "" || p.ServiceAccount {
			continue
		}
		// Two accounts' address is neither's.
		if _, twice := primaries[address]; twice {
			p.EmailVerified = false
		}
		primaries[address] = p
	}
	seen := map[string]bool{}
	var unasked []membership.WithoutAccount
	for _, m := range others {
		address := normalizeAddress(m.Email)
		person, has := primaries[address]
		switch {
		case address == "":
			out.unknown++
		case seen[address]:
		case !has:
			unasked = append(unasked, m)
		case person.EmailVerified:
			out.owners = append(out.owners, person.ID)
		default:
			out.taken++
		}
		seen[address] = true
	}
	for chunk := range slices.Chunk(unasked, MaxRecipients) {
		queries := make([]RecipientQuery, len(chunk))
		for i, m := range chunk {
			queries[i] = RecipientQuery{Email: m.Email}
		}
		decisions, err := a.recipients.Resolve(ctx, ChannelEmail, Club(kind), queries)
		if err != nil {
			return addressees{}, err
		}
		for i, d := range decisions {
			switch {
			case d.Sub != uuid.Nil:
				out.owners = append(out.owners, d.Sub)
			case !d.Matched && d.YearMember:
				out.free = append(out.free, chunk[i])
			default:
				out.taken++
			}
		}
	}
	return out, nil
}

// markYearMembers sets YearMember of the decisions: an account's by its own
// record, an address's by a record that has no account yet. Nobody is one
// without a year; an ambiguous address is nobody's. An address no account has
// verified is one's only while no account has it at all: whoever has it may
// have turned the announcements off, and Matched says nothing of them.
func (r *Recipients) markYearMembers(ctx context.Context, index *addressIndex, queries []RecipientQuery, out []RecipientDecision, ids []uuid.UUID) error {
	if r.years == nil {
		return nil
	}
	year, ok, err := r.years.CurrentYear(ctx)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
	}
	if !ok {
		return nil
	}
	var addresses []string
	for i, q := range queries {
		address := normalizeAddress(q.Email)
		if address != "" && out[i].Reason != RecipientAmbiguous && (out[i].Matched || !index.unproven[address]) {
			addresses = append(addresses, address)
		}
	}
	accounts, err := r.years.YearMembers(ctx, year.SeasonID, ids)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
	}
	unlinked, err := r.years.YearAddresses(ctx, year.SeasonID, addresses)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
	}
	// The directory may be older than the account that has the address: core's
	// own rows are asked too.
	var unmatched []string
	for i, q := range queries {
		if address := normalizeAddress(q.Email); !out[i].Matched && unlinked[address] {
			unmatched = append(unmatched, address)
		}
	}
	taken := map[string]bool{}
	if len(unmatched) > 0 {
		if taken, err = r.years.AccountAddresses(ctx, unmatched); err != nil {
			return fmt.Errorf("%w: %v", ErrYearMembersUnavailable, err)
		}
	}
	for i, q := range queries {
		address := normalizeAddress(q.Email)
		switch d := &out[i]; {
		case d.Reason == RecipientAmbiguous:
		case d.Matched:
			d.YearMember = accounts[d.Sub] || unlinked[address]
		default:
			d.YearMember = unlinked[address] && !taken[address]
		}
	}
	return nil
}
