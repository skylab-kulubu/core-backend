package workspace

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The attendance code (ADR 0096 karar 4): six digits of the meeting's
// secret and the 30-second slot, the current slot's and the one before
// valid. No code is stored: it is derived again for each check.
const (
	// CodeSlot is how long one code stands on the screen.
	CodeSlot = 30 * time.Second
	// CodeDigits is the code's length.
	CodeDigits = 6
	// ExpiredLookback is how far back a code still reads as expired
	// (code_expired) rather than wrong (code_invalid): a screenshot sent on
	// a few minutes later.
	ExpiredLookback = 10 * time.Minute
)

// newCodeSecret is a meeting's code secret, made when its attendance opens.
func newCodeSecret() ([]byte, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return secret, nil
}

// slotOf is the 30-second slot t falls in.
func slotOf(t time.Time) int64 { return t.Unix() / int64(CodeSlot/time.Second) }

// codeAt is the meeting's code of slot: HMAC-SHA256 of the meeting's id
// and the slot under its secret, truncated as HOTP truncates (RFC 4226
// §5.3) to six digits.
func codeAt(secret []byte, meetingID uuid.UUID, slot int64) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("skylab team meeting code v1"))
	mac.Write(meetingID[:])
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(slot))
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}

// codeMatch is how a code matches a meeting at now.
type codeMatch int

const (
	codeNoMatch codeMatch = iota
	// codeValid: the current slot's code or the one before.
	codeValid
	// codeOld: an older slot's, within ExpiredLookback.
	codeOld
)

// matchCode compares code with the meeting's codes around now in constant
// time per slot.
func matchCode(secret []byte, meetingID uuid.UUID, code string, now time.Time) codeMatch {
	if len(secret) == 0 || len(code) != CodeDigits {
		return codeNoMatch
	}
	slot := slotOf(now)
	for back := int64(0); back <= int64(ExpiredLookback/CodeSlot); back++ {
		if hmac.Equal([]byte(codeAt(secret, meetingID, slot-back)), []byte(code)) {
			if back <= 1 {
				return codeValid
			}
			return codeOld
		}
	}
	return codeNoMatch
}

// validCodeFormat reports whether code is six ASCII digits.
func validCodeFormat(code string) bool {
	if len(code) != CodeDigits {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
