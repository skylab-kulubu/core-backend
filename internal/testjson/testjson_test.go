package testjson_test

import (
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/testjson"
)

func TestHasNumber(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		// The digits in a random id, a name made of one, and a longer number.
		`[{"id":"3f1c9d70-2000-4777-8988-b20008837f53","email":"k2000ab1c@example.test","yearMember":true}]`: false,
		`{"count":20000,"skyNumber":"SKY-0002000","share":0.2,"at":null}`:                                    false,
		`[]`: false,
		// The number under any name, at any depth.
		`[{"id":"3f1c9d70-5555-4777-8988-b8008837f530","yearMember":true,"amountKurus":2000}]`: true,
		`[{"id":"3f1c9d70-5555-4777-8988-b8008837f530"},{"payment":{"paid":[1,2000]}}]`:        true,
		`{"note":"2000 kuruş"}`: true,
		`2000`:                  true,
	} {
		if got := testjson.HasNumber(t, []byte(raw), 2000); got != want {
			t.Errorf("%s: %t, want %t", raw, got, want)
		}
	}
	if !testjson.HasNumber(t, []byte(`{"points":73291.5}`), 73291.5) || testjson.HasNumber(t, []byte(`{"points":73291}`), 73291.5) {
		t.Error("73291.5 is not told from 73291")
	}
}
