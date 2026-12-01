package workspace

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// The code turns every 30 seconds; the slot before stands too; an older
// one within ten minutes reads as old, beyond as wrong; another meeting's
// secret or id gives another code.
func TestAttendanceCode(t *testing.T) {
	t.Parallel()
	secret := []byte("0123456789abcdef0123456789abcdef")
	id := uuid.MustParse("6f1a9c2e-0000-4000-8000-000000000001")
	at := time.Date(2026, 12, 1, 15, 0, 10, 0, time.UTC)
	code := codeAt(secret, id, slotOf(at))
	if len(code) != CodeDigits || !validCodeFormat(code) || codeAt(secret, id, slotOf(at)) != code {
		t.Fatalf("code %q", code)
	}
	if codeAt(secret, id, slotOf(at)+1) == code && codeAt(secret, id, slotOf(at)+2) == code {
		t.Fatal("the code does not turn")
	}
	if codeAt([]byte("another secret, thirty two bytes"), id, slotOf(at)) == code && codeAt(secret, uuid.New(), slotOf(at)) == code {
		t.Fatal("the code does not depend on the meeting")
	}
	for _, c := range []struct {
		after time.Duration
		want  codeMatch
	}{
		{0, codeValid}, {29 * time.Second, codeValid}, {49 * time.Second, codeValid}, {50 * time.Second, codeOld},
		{80 * time.Second, codeOld}, {9 * time.Minute, codeOld}, {11 * time.Minute, codeNoMatch},
	} {
		if got := matchCode(secret, id, code, at.Add(c.after)); got != c.want {
			t.Errorf("%s later: %v, want %v", c.after, got, c.want)
		}
	}
	if matchCode(nil, id, code, at) != codeNoMatch || matchCode(secret, id, code[:5], at) != codeNoMatch {
		t.Fatal("no secret or a short code matched")
	}
	for _, bad := range []string{"", "12345", "1234567", "12a456", "１２３４５６"} {
		if validCodeFormat(bad) {
			t.Errorf("%q passes", bad)
		}
	}
	if rateOf(0, 0, 0) != nil || *rateOf(3, 1, 4) != 0.5 {
		t.Fatal("rate")
	}
}
