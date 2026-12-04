// Package memberstate is core's record of each person's relations with the
// club, as core answers them (POST /v1/members/resolve: Member, YK, being
// erased), whether their account is turned off in Keycloak, and the source
// of core's member and account events on core.events (ADR-0071's
// 2026-12-04 addenda, docs/core-events.md).
//
// Keycloak holds the Groups; whoever changed them, core reads the person
// again and records what changed. A change and its events are written in
// one transaction (the transactional outbox, internal/coreevents). What
// brings a person to be read again is a durable mark (member_state_checks):
// before and after core's own membership writes, in the transaction of a
// Keycloak event core consumed, in the transaction of an erasure request,
// and from the hourly pass that compares the club's trees with the record
// (the safety net: Microsoft Graph's delta, Entra's incremental cycle). The
// first pass records everyone and publishes nothing.
package memberstate

import (
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
)

// State is what core recorded of a person: the relations, whether their
// account is turned off (Keycloak's enabled flag false), and the
// member_state_version value of their last change.
type State struct {
	Member   bool
	YK       bool
	Erasing  bool
	Disabled bool
	Version  int64
}

// any is whether the person has a relation worth a row. A turned off
// account alone is not one: core tracks the account of a person it records.
func (s State) any() bool { return s.Member || s.YK || s.Erasing }

// Answer is what core says of a person now (identity.ClubMemberStatus):
// Found false, the account is gone (or never was a person's); Erasing,
// core is erasing them (Member and YK are not read then); Disabled, their
// account is turned off in Keycloak (identity's Enabled false; read only
// for a person found and not being erased).
type Answer struct {
	Found    bool
	Erasing  bool
	Member   bool
	YK       bool
	Disabled bool
}

// Next is what to record after answer a, given what was recorded (stored,
// nil when the person has no row), and the event types the change makes,
// in a stable order. next nil: the person has no row any more.
//
//   - Not found: the account is gone. A person being erased leaves the
//     record without an event (the erasure is done; services hear of it by
//     the Erasure command, ADR-0051). Anyone else leaves as a Member and as
//     YK, each one they were.
//   - Being erased: the erasure starts once (core.account.erasure_started),
//     the person's last event. Member and YK stay as they were recorded:
//     while the erasure runs no member or YK event is published, and when
//     it is done (not found) none either.
//   - Otherwise each relation that changed makes its event; a person with
//     none has no row. The account's flag makes core.account.disabled when
//     it turns off for a person who keeps a row (a person without a row
//     counts as on: one first recorded with the account off gets it), and
//     core.account.enabled when it turns on for a person recorded off,
//     whether or not they keep a row (a consumer's block is never left
//     behind). Being erased takes the place of both: an erasure turns the
//     account off itself (ADR-0051), and erasure_started says more.
func Next(stored *State, a Answer) (*State, []string) {
	var was State
	if stored != nil {
		was = *stored
	}
	switch {
	case !a.Found:
		if stored == nil {
			return nil, nil
		}
		if was.Erasing {
			return nil, nil
		}
		return nil, left(was)
	case a.Erasing:
		if was.Erasing {
			return stored, nil
		}
		next := State{Member: was.Member, YK: was.YK, Erasing: true, Disabled: was.Disabled}
		return &next, []string{coreevents.TypeErasureStarted}
	}
	next := State{Member: a.Member, YK: a.YK, Disabled: a.Disabled}
	var types []string
	switch {
	case !was.Member && next.Member:
		types = append(types, coreevents.TypeMemberJoined)
	case was.Member && !next.Member:
		types = append(types, coreevents.TypeMemberLeft)
	}
	switch {
	case !was.YK && next.YK:
		types = append(types, coreevents.TypeYKJoined)
	case was.YK && !next.YK:
		types = append(types, coreevents.TypeYKLeft)
	}
	if was.Disabled && !next.Disabled {
		types = append(types, coreevents.TypeAccountEnabled)
	}
	if !next.any() {
		return nil, types
	}
	if !was.Disabled && next.Disabled {
		types = append(types, coreevents.TypeAccountDisabled)
	}
	if stored != nil && !was.Erasing && len(types) == 0 {
		return stored, nil
	}
	return &next, types
}

func left(was State) []string {
	var types []string
	if was.Member {
		types = append(types, coreevents.TypeMemberLeft)
	}
	if was.YK {
		types = append(types, coreevents.TypeYKLeft)
	}
	return types
}

// Data is every member event's data (schema version 1): the person and the
// version of the change. Nothing else: a consumer that needs more asks core
// (POST /v1/members/resolve).
type Data struct {
	Sub     string `json:"sub"`
	Version int64  `json:"version"`
}

// TreeMember is one person in the club's trees, as the hourly pass reads
// them (identity.ClubTreeMember).
type TreeMember struct {
	Sub      uuid.UUID
	Member   bool
	YK       bool
	Erasing  bool
	Disabled bool
}

// Stale is who the hourly pass marks to read again: everyone the trees and
// the record disagree on.
//
//   - In the trees and being erased: unless recorded as being erased.
//   - In the trees otherwise: recorded as being erased (it never stops),
//     not recorded with a relation, or recorded with other relations or
//     with the account's flag the other way.
//   - Recorded and not in the trees (left every tree, erased, deleted):
//     always; a person still being erased is cheap to read (core's rows,
//     no Keycloak) and leaves the record once the erasure is done.
func Stale(tree []TreeMember, recorded map[uuid.UUID]State) []uuid.UUID {
	var out []uuid.UUID
	inTree := make(map[uuid.UUID]bool, len(tree))
	for _, p := range tree {
		inTree[p.Sub] = true
		st, ok := recorded[p.Sub]
		switch {
		case p.Erasing:
			if !ok || !st.Erasing {
				out = append(out, p.Sub)
			}
		case !ok:
			if p.Member || p.YK {
				out = append(out, p.Sub)
			}
		case st.Erasing || st.Member != p.Member || st.YK != p.YK || st.Disabled != p.Disabled:
			out = append(out, p.Sub)
		}
	}
	for sub := range recorded {
		if !inTree[sub] {
			out = append(out, sub)
		}
	}
	return out
}
