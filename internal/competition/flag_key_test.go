package competition

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func flagKey(t *testing.T, secret string) *FlagKey {
	t.Helper()
	key, err := NewFlagKey([]byte(strings.Repeat(secret, FlagKeyBytes/len(secret))))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestFlagKeyOpens(t *testing.T) {
	t.Parallel()
	key, other, item := flagKey(t, "a"), flagKey(t, "b"), uuid.New()
	// i and I are one letter, İ and ı two others, however the flag is written.
	turkish := []string{"bayrak{iıİIŞ}", "BAYRAK{Iıİiş}"}
	notTurkish := []string{"bayrak{ııİiş}", "bayrak{iiİiş}", "bayrak{iıiiş}", "bayrak{iıIiş}", "bayrak{iıİis}"}
	for name, tc := range map[string]struct {
		flags        []Flag
		right, wrong []string
	}{
		"Metin":                  {[]Flag{{Type: FlagStatic, Flag: "bayrak{Ada}"}}, []string{"bayrak{Ada}"}, []string{"bayrak{ada}", "bayrak{Ada}x", "bayrak{Ada", ""}},
		"Harf büyüklüğü önemsiz": {[]Flag{{Type: FlagStatic, Flag: "Bayrak{Ada}", CaseInsensitive: true}}, []string{"bayrak{ada}", "BAYRAK{ADA}"}, []string{"bayrak{ad}"}},
		"Desen": {[]Flag{{Type: FlagRegex, Flag: `bayrak\{\d{4}\}|yedek`}}, []string{"bayrak{1234}", "yedek"},
			[]string{"bayrak{123}", "xbayrak{1234}", "bayrak{1234}\n", "bayrak{1234}yedek", "YEDEK", `bayrak\{\d{4}\}|yedek`}},
		"Desen, harf büyüklüğü önemsiz":        {[]Flag{{Type: FlagRegex, Flag: `bayrak\{[a-f]+\}`, CaseInsensitive: true}}, []string{"BAYRAK{ABC}"}, []string{"bayrak{xyz}"}},
		"Türkçe metin, harf büyüklüğü önemsiz": {[]Flag{{Type: FlagStatic, Flag: "bayrak{Iıİiş}", CaseInsensitive: true}}, turkish, notTurkish},
		"Türkçe desen, harf büyüklüğü önemsiz": {[]Flag{{Type: FlagRegex, Flag: `bayrak\{Iıİiş\}`, CaseInsensitive: true}}, turkish, notTurkish},
		"Birden çok": {[]Flag{{Type: FlagStatic, Flag: "bir"}, {Type: FlagRegex, Flag: "iki+"}, {Type: FlagStatic, Flag: "üç"}}, []string{"bir", "ikiii", "üç"}, []string{"dört"}},
	} {
		var locked []lockedFlag
		for _, f := range tc.flags {
			l := key.lock(item, f)
			if bytes.Contains(l.secret, []byte(f.Flag)) || f.Type == FlagStatic && len(l.secret) != 32 {
				t.Errorf("%s: kept as %q", name, l.secret)
			}
			locked = append(locked, l)
		}
		if !key.locked(locked) || other.locked(locked) || key.locked(nil) {
			t.Errorf("%s: whose it is: %t, %t, %t", name, key.locked(locked), other.locked(locked), key.locked(nil))
		}
		for _, tried := range tc.right {
			if right, err := key.opens(item, locked, tried); err != nil || !right {
				t.Errorf("%s: %q: %t, %v", name, tried, right, err)
			}
		}
		for _, tried := range tc.wrong {
			if right, err := key.opens(item, locked, tried); err != nil || right {
				t.Errorf("%s: %q: %t, %v", name, tried, right, err)
			}
		}
		// Of another task it opens nothing, whoever moved it there.
		if right, _ := key.opens(uuid.New(), locked, tc.right[0]); right {
			t.Errorf("%s: opens another task", name)
		}
	}
}

// One flag on two tasks, or twice as a pattern, is not to be told as one.
func TestFlagKeyTellsNoTwoAlike(t *testing.T) {
	t.Parallel()
	key, item := flagKey(t, "a"), uuid.New()
	text, pattern := Flag{Type: FlagStatic, Flag: "bir"}, Flag{Type: FlagRegex, Flag: "bir"}
	if bytes.Equal(key.lock(item, text).secret, key.lock(uuid.New(), text).secret) {
		t.Error("the same digest on two tasks")
	}
	if bytes.Equal(key.lock(item, text).secret, flagKey(t, "b").lock(item, text).secret) {
		t.Error("the same digest with two keys")
	}
	if bytes.Equal(key.lock(item, pattern).secret, key.lock(item, pattern).secret) {
		t.Error("the same pattern encrypted alike")
	}
	broken := key.lock(item, pattern)
	broken.secret[len(broken.secret)-1] ^= 1
	if right, err := key.opens(item, []lockedFlag{broken}, "bir"); err == nil || right || strings.Contains(err.Error(), "bir") {
		t.Errorf("a pattern somebody changed: %t, %v", right, err)
	}
	if _, err := NewFlagKey([]byte("short")); err == nil {
		t.Error("a short key was taken")
	}
}

func TestFlagsThatAreNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		flag Flag
		want error
	}{
		"Boş":                      {Flag{Type: FlagStatic, Flag: " \n"}, ErrFlag},
		"Uzun":                     {Flag{Type: FlagStatic, Flag: strings.Repeat("ş", MaxFlagRunes+1)}, ErrFlag},
		"Sıfır baytı":              {Flag{Type: FlagStatic, Flag: "a\x00"}, ErrFlag},
		"Tür":                      {Flag{Type: "text", Flag: "a"}, ErrFlagType},
		"Desen okunmuyor":          {Flag{Type: FlagRegex, Flag: "(a"}, ErrFlagPattern},
		"Desen çerçeveden çıkıyor": {Flag{Type: FlagRegex, Flag: "a)|(b"}, ErrFlagPattern},
		"Desen boşla eşleşiyor":    {Flag{Type: FlagRegex, Flag: "a?"}, ErrFlagPattern},
		"Desen çok büyük":          {Flag{Type: FlagRegex, Flag: "((a{100}){100}){100}"}, ErrFlagPattern},
		"Desen açılınca uzun":      {Flag{Type: FlagRegex, Flag: `\w{400}(ab|c){200,300}`}, ErrFlagPattern},
	} {
		if _, err := tc.flag.clean(); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if f, err := (Flag{Type: FlagStatic, Flag: "  bayrak \n"}).clean(); err != nil || f.Flag != "bayrak" {
		t.Errorf("%+v, %v", f, err)
	}
	for _, pattern := range []string{`bayrak\{[a-f0-9]{64}\}`, `[\pL_]{1,900}`, strings.Repeat("ş", MaxFlagRunes)} {
		if _, err := (Flag{Type: FlagRegex, Flag: pattern, CaseInsensitive: true}).clean(); err != nil {
			t.Errorf("%s: %v", pattern, err)
		}
	}
}

// Case is the same to a text and to a pattern, letter by letter.
func TestCaseIsOneRule(t *testing.T) {
	t.Parallel()
	key, item := flagKey(t, "a"), uuid.New()
	letters := []rune("aAiIıİsSſkK\u212aşŞğĞüÜöÖçÇßẞσΣςéÉ1_")
	for _, set := range letters {
		text := []lockedFlag{key.lock(item, Flag{Type: FlagStatic, Flag: string(set), CaseInsensitive: true})}
		pattern := []lockedFlag{key.lock(item, Flag{Type: FlagRegex, Flag: string(set), CaseInsensitive: true})}
		for _, tried := range letters {
			one, err := key.opens(item, text, string(tried))
			if err != nil {
				t.Fatal(err)
			}
			if other, err := key.opens(item, pattern, string(tried)); err != nil || one != other {
				t.Errorf("%c for %c: %t as a text, %t as a pattern, %v", tried, set, one, other, err)
			}
		}
	}
}
