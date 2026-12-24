package main

// clubMembershipOn reads CLUB_MEMBERSHIP (docs/club-membership.md): on, the
// membership year's members are an audience of the News e-mails and the
// recipient question says who is one. Unset or off, neither knows a year.
func clubMembershipOn(getenv func(string) string) (bool, error) {
	return onOff(getenv, "CLUB_MEMBERSHIP")
}
