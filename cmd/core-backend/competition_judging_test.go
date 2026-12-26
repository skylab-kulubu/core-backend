package main

import "testing"

func TestCompetitionJudgingOn(t *testing.T) {
	for _, tc := range []struct {
		value       string
		submissions bool
		on, refused bool
	}{
		{"", true, false, false},
		{"off", false, false, false},
		{"on", true, true, false},
		{"on", false, false, true},
		{"typo", true, false, true},
	} {
		on, err := competitionJudgingOn(func(name string) string {
			if name != "COMPETITION_JUDGING" {
				t.Fatal(name)
			}
			return tc.value
		}, tc.submissions)
		if on != tc.on || (err != nil) != tc.refused {
			t.Errorf("%q with submissions %t: %t, %v", tc.value, tc.submissions, on, err)
		}
	}
}
