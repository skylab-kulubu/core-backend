package guestlink

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// Memberships are the club memberships recorded for people without an account
// (membership.PostgresStore, docs/club-membership.md "Linking").
type Memberships interface {
	Waiting(ctx context.Context) ([]membership.Waiting, error)
	Link(ctx context.Context, id, owner uuid.UUID, address string) (membership.LinkOutcome, error)
	ClearDuplicate(ctx context.Context, w membership.Waiting) (bool, error)
}

// MembershipReport is one pass over the memberships.
type MembershipReport struct {
	Counts
	// Marked are the Duplicate ones this pass marked, Cleared the marks it
	// took back.
	Marked, Cleared int
	// Failed are the records an error kept as they were.
	Failed int
}

// line is the report as one JSON log line, counts only.
func (r MembershipReport) line() string {
	return fmt.Sprintf(`{"event":"club_membership_link","source":%q,"linked":%d,"primary":%d,"school":%d,"personal":%d,"ambiguous":%d,"disabled":%d,"inactive":%d,"duplicate":%d,"marked":%d,"cleared":%d,"changed":%d,"failed":%d}`,
		membership.LinkSync, r.Total(), r.Linked[KindPrimary], r.Linked[KindSchool], r.Linked[KindPersonal],
		r.Ambiguous, r.Disabled, r.Inactive, r.Duplicate, r.Marked, r.Cleared, r.Changed, r.Failed)
}

// LinkMemberships links the memberships that wait for an account by the rule
// of the guest Tickets: the one enabled, active account that holds the
// address verified. Of two records of one person in one year the first is
// linked, and the other, or any whose person has a record on their account,
// is marked a duplicate. Each is written on its own: a pass stopped half way,
// or run twice, links each once. A record that fails is counted and left to
// the next pass, and the ones after it are linked all the same; the error is
// the first one's.
func LinkMemberships(ctx context.Context, memberships Memberships, store Store, addrs map[string]commpref.VerifiedAddress) (MembershipReport, error) {
	report := MembershipReport{Counts: newCounts()}
	waiting, err := memberships.Waiting(ctx)
	if err != nil || len(waiting) == 0 {
		return report, err
	}
	var holders []uuid.UUID
	for _, w := range waiting {
		holders = append(holders, addrs[w.Address].Holders...)
	}
	accounts, err := store.Accounts(ctx, holders)
	if err != nil {
		return report, err
	}
	var first error
	failed := func(err error) {
		if report.Failed++; first == nil {
			first = err
		}
	}
	for _, w := range waiting {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		id, kind, ok := owner(addrs, accounts, w.Address, &report.Counts)
		if !ok {
			holders := addrs[w.Address].Holders
			theirs := len(holders) == 1 && holders[0] == w.DuplicateOwner
			if w.DuplicateOf != uuid.Nil && !theirs {
				cleared, err := memberships.ClearDuplicate(ctx, w)
				if err != nil {
					failed(err)
				} else if cleared {
					report.Cleared++
				}
			}
			continue
		}
		if w.DuplicateOwner == id && w.DuplicateStands {
			report.Duplicate++
			continue
		}
		outcome, err := memberships.Link(ctx, w.ID, id, w.Address)
		if err != nil {
			failed(err)
			continue
		}
		switch outcome {
		case membership.Linked:
			report.Linked[kind]++
		case membership.NotLinkedDuplicate:
			report.Duplicate++
			report.Marked++
		case membership.NotLinkedInactive:
			report.Inactive++
		default:
			report.Changed++
		}
	}
	return report, first
}
