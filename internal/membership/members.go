package membership

import (
	"context"
	"log"
	"slices"

	"github.com/google/uuid"
)

// Members tells who is a member of a year, by one rule for the people search,
// a Team's list and the dashboard (docs/club-membership.md, "Where it shows"):
// an account with a record that stands on it, or with a verified address such
// a record waits for, which the next pass links.
type Members struct {
	Store     *PostgresStore
	Addresses Addresses
	// Logf is nil for log.Printf. It is given no name, address or amount.
	Logf func(string, ...any)
}

// Years are the years with their numbers, the newest first.
func (m Members) Years(ctx context.Context) ([]YearSummary, error) { return m.Store.Years(ctx) }

// YearMembers is which of the accounts are members of the year, in two queries
// whatever their number. When the addresses cannot be read, or not soon, the
// answer goes without the records that wait.
func (m Members) YearMembers(ctx context.Context, seasonID uuid.UUID, accounts []uuid.UUID) (map[uuid.UUID]bool, error) {
	if len(accounts) == 0 {
		return map[uuid.UUID]bool{}, nil
	}
	addressCtx, cancel := context.WithTimeout(ctx, searchAddressTimeout)
	addresses, err := m.Addresses.Of(addressCtx, accounts...)
	cancel()
	if err != nil {
		logf := m.Logf
		if logf == nil {
			logf = log.Printf
		}
		logf("club membership: the year's members without the waiting records: %v", err)
		addresses = nil
	}
	// The addresses first: a record that is linked in between goes from its
	// address to the account, and is seen there.
	waiting, err := m.Store.YearAddresses(ctx, seasonID, slices.Concat(mapValues(addresses)...))
	if err != nil {
		return nil, err
	}
	members, err := m.Store.YearMembers(ctx, seasonID, accounts)
	if err != nil {
		return nil, err
	}
	for account, theirs := range addresses {
		if slices.ContainsFunc(theirs, func(address string) bool { return waiting[address] }) {
			members[account] = true
		}
	}
	return members, nil
}

// MembersToday is YearMembers of the year today is in; ok is false when today
// is in no year.
func (m Members) MembersToday(ctx context.Context, accounts []uuid.UUID) (members map[uuid.UUID]bool, ok bool, err error) {
	year, ok, err := m.Store.CurrentYear(ctx)
	if err != nil || !ok {
		return nil, false, err
	}
	members, err = m.YearMembers(ctx, year.SeasonID, accounts)
	return members, err == nil, err
}

func mapValues(m map[uuid.UUID][]string) [][]string {
	out := make([][]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
