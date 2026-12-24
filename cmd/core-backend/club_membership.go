package main

// clubMembershipOn reads CLUB_MEMBERSHIP (docs/club-membership.md): on, a
// membership recorded for an address is linked to the account that proves it.
// Unset or off, the records stay as they are.
func clubMembershipOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "CLUB_MEMBERSHIP")
}
