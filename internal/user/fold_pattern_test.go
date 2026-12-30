package user_test

import (
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/user"
)

// FoldPattern leaves only the letters of one spelling, so every spelling of
// a word is the same pattern.
func TestFoldPattern(t *testing.T) {
	t.Parallel()
	for word, want := range map[string]string{
		"isik": "*k*", "Işık": "*k*", "IŞIK": "*k*",
		"yilmaz": "*y*lm*z*", "YILMAZ": "*y*lm*z*",
		"ex@test": "*ex@te*t*",
		"su":      "*", "": "*", "*": "*",
	} {
		if got := user.FoldPattern(word); got != want {
			t.Errorf("FoldPattern(%q) = %q, want %q", word, got, want)
		}
	}
}
