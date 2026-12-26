package main

import "errors"

// competitionJudgingOn reads COMPETITION_JUDGING. Judges score what the
// Entrants handed in, so it needs submissions on.
func competitionJudgingOn(getenv func(string) string, submissions bool) (bool, error) {
	on, err := onOff(getenv, "COMPETITION_JUDGING")
	if on && !submissions {
		return false, errors.New("COMPETITION_JUDGING=on needs COMPETITION_SUBMISSIONS=on: judges score what was handed in")
	}
	return on, err
}
