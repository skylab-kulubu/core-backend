package membership

import (
	"context"
	"log"
	"slices"

	"github.com/google/uuid"
)

// Members tells who is a member of a year, by one rule for every answer about
// an account (docs/club-membership.md, "Who counts"): one with a record that
// stands on it, or with a verified address such a record waits for, which the
// next pass links.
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
	members, _, err := m.yearMembers(ctx, seasonID, accounts)
	return members, err
}

// yearMembers is YearMembers; whole is false when the answer goes without the
// records that wait.
func (m Members) yearMembers(ctx context.Context, seasonID uuid.UUID, accounts []uuid.UUID) (members map[uuid.UUID]bool, whole bool, err error) {
	if len(accounts) == 0 {
		return map[uuid.UUID]bool{}, true, nil
	}
	addressCtx, cancel := context.WithTimeout(ctx, searchAddressTimeout)
	addresses, err := m.Addresses.Of(addressCtx, accounts...)
	cancel()
	if whole = err == nil; !whole {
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
		return nil, false, err
	}
	if members, err = m.Store.YearMembers(ctx, seasonID, accounts); err != nil {
		return nil, false, err
	}
	for account, theirs := range addresses {
		if slices.ContainsFunc(theirs, func(address string) bool { return waiting[address] }) {
			members[account] = true
		}
	}
	return members, whole, nil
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
