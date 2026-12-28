package main

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestCompetitionFlagsOn(t *testing.T) {
	good := base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	for _, tc := range []struct {
		name, value, key string
		on, refused      bool
		says             string
	}{
		{"Yok", "", "", false, false, "off (COMPETITION_CTF)"},
		{"Kapalıyken anahtara bakılmaz", "off", "bozuk", false, false, "off (COMPETITION_CTF)"},
		{"Anahtarsız kapalı kalır", "on", "", false, false, "needs COMPETITION_FLAG_KEY"},
		{"Açık", "on", good, true, false, "on (COMPETITION_CTF)"},
		{"Kısa anahtar", "on", good[:20], false, true, ""},
		{"Anahtar değil", "on", "not a key!", false, true, ""},
		{"Yanlış değer", "yes", good, false, true, ""},
	} {
		var said string
		key, err := competitionFlagsOn(func(name string) string {
			return map[string]string{"COMPETITION_CTF": tc.value, "COMPETITION_FLAG_KEY": tc.key}[name]
		}, func(format string, args ...any) { said += fmt.Sprintf(format, args...) })
		if (key != nil) != tc.on || (err != nil) != tc.refused || !strings.Contains(said, tc.says) {
			t.Errorf("%s: %t, %v, %q", tc.name, key != nil, err, said)
		}
		if tc.key != "" && (strings.Contains(said, tc.key) || err != nil && strings.Contains(err.Error(), tc.key)) {
			t.Errorf("%s: the key is said: %q, %v", tc.name, said, err)
		}
	}
}
