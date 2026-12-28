package competition

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

// FlagKeyBytes is the size of the secret a FlagKey is made of.
const FlagKeyBytes = 32

// FlagKey is what the flags of tasks are stored with (docs/competition-flags.md
// "The key"): a static one as a keyed digest, a pattern encrypted, each bound to
// its Item. Without it neither can be told from the database, nor a guess
// tested.
type FlagKey struct {
	id     []byte
	digest []byte
	seal   cipher.AEAD
}

// NewFlagKey derives the keys of the digests and the patterns, and the id they
// are known by, from the secret.
func NewFlagKey(secret []byte) (*FlagKey, error) {
	if len(secret) != FlagKeyBytes {
		return nil, errors.New("competition: the flag key is not 32 bytes")
	}
	derive := func(info string, size int) []byte {
		key, err := hkdf.Key(sha256.New, secret, nil, "skylab core competition flags v1 "+info, size)
		if err != nil {
			panic("competition: flag key: " + err.Error()) // only for a size no hash gives
		}
		return key
	}
	block, err := aes.NewCipher(derive("pattern", 32))
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &FlagKey{id: derive("id", 8), digest: derive("digest", 32), seal: seal}, nil
}

// lockedFlag is a flag as it is stored.
type lockedFlag struct {
	kind            string
	caseInsensitive bool
	keyID, secret   []byte
}

// same reports whether the two are one row of the task's.
func (f lockedFlag) same(other lockedFlag) bool {
	return f.kind == other.kind && f.caseInsensitive == other.caseInsensitive && bytes.Equal(f.keyID, other.keyID) && bytes.Equal(f.secret, other.secret)
}

// lock is the Item's flag as it is stored.
func (k *FlagKey) lock(item uuid.UUID, f Flag) lockedFlag {
	out := lockedFlag{kind: f.Type, caseInsensitive: f.CaseInsensitive, keyID: k.id}
	if f.Type == FlagRegex {
		nonce := make([]byte, k.seal.NonceSize())
		rand.Read(nonce)
		out.secret = k.seal.Seal(nonce, nonce, []byte(f.Flag), item[:])
		return out
	}
	out.secret = k.digestOf(item, f.Flag, f.CaseInsensitive)
	return out
}

func (k *FlagKey) digestOf(item uuid.UUID, flag string, caseInsensitive bool) []byte {
	mac := hmac.New(sha256.New, k.digest)
	mac.Write(item[:])
	if caseInsensitive {
		flag = strings.Map(foldCase, flag)
	}
	mac.Write([]byte(flag))
	return mac.Sum(nil)
}

// foldCase is the letter that stands for r and its other cases, the ones a
// pattern takes for each other: i for I and i, while İ and ı have no other.
func foldCase(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// locked reports whether every one of the flags was stored with k. Another
// key's can neither be compared nor read.
func (k *FlagKey) locked(flags []lockedFlag) bool {
	for _, f := range flags {
		if !bytes.Equal(f.keyID, k.id) {
			return false
		}
	}
	return len(flags) > 0
}

// opens reports whether tried is one of the Item's flags. Every one is compared,
// each in constant time, so how long it takes says nothing of which was close.
func (k *FlagKey) opens(item uuid.UUID, flags []lockedFlag, tried string) (bool, error) {
	right := false
	for _, f := range flags {
		if f.kind != FlagRegex {
			same := hmac.Equal(f.secret, k.digestOf(item, tried, f.caseInsensitive))
			right = right || same
			continue
		}
		size := k.seal.NonceSize()
		pattern, err := k.seal.Open(nil, f.secret[:size], f.secret[size:], item[:])
		if err != nil {
			return false, errors.New("competition: a flag's pattern cannot be decrypted")
		}
		whole, err := flagPattern(string(pattern), f.caseInsensitive)
		if err != nil {
			return false, errors.New("competition: a flag's pattern cannot be read")
		}
		same := whole.MatchString(tried)
		right = right || same
	}
	return right, nil
}

// flagPattern is the pattern of a flag, which has to be all of what was tried.
// Go's own syntax (RE2): it takes time in proportion to what was tried,
// whatever the pattern.
func flagPattern(pattern string, caseInsensitive bool) (*regexp.Regexp, error) {
	options := ""
	if caseInsensitive {
		options = "(?i)"
	}
	return regexp.Compile(options + `\A(?:` + pattern + `)\z`)
}

// validPattern reports whether the flag is a pattern that can be one: it is read,
// small enough to be compiled for every flag that is tried, and not matched by
// nothing at all, which would give the task away.
func (f Flag) validPattern() bool {
	// On its own first: with the group around it a stray ")" would do.
	alone, err := syntax.Parse(f.Flag, syntax.Perl)
	if err != nil || patternSize(alone) > MaxPatternSize {
		return false
	}
	pattern, err := flagPattern(f.Flag, f.CaseInsensitive)
	return err == nil && !pattern.MatchString("")
}

// patternSize is about how many steps the pattern has once its repetitions are
// written out, as compiling it does.
func patternSize(re *syntax.Regexp) int {
	size := 0
	for _, sub := range re.Sub {
		size += patternSize(sub)
	}
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpConcat:
		return size
	case syntax.OpRepeat:
		return size * max(1, re.Min, re.Max)
	}
	return size + 1
}
