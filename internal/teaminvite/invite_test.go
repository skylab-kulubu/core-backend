package teaminvite

import (
	"testing"
	"time"
)

func TestOnlyATeamItselfIsATarget(t *testing.T) {
	t.Parallel()
	rules := Rules{PrivilegedRoots: []string{"/UYELER/YK", "/UYELER/DK", "/ADMIN"}, LeaderSubgroups: []string{"LIDERLER", "KOORDINATORLER"}}
	for path, want := range map[string]bool{
		"/UYELER/ARGE/WEBLAB":                true,
		"/UYELER/ARGE/WEBLAB/FRONT":          true,
		"/UYELER/ARGE/WEBLAB/LIDERLER":       false,
		"/UYELER/ARGE/WEBLAB/KOORDINATORLER": false,
		"/UYELER/ARGE":                       false,
		"/UYELER":                            false,
		"/UYELER/YK":                         false,
		"/UYELER/YK/SAYMAN":                  false,
		"/ADMIN":                             false,
		"/ROLLER/SKYFORMS-EDITOR":            false,
		"/ROLLER/A/B":                        false,
	} {
		if got := rules.Team(path); got != want {
			t.Errorf("%s: %t", path, got)
		}
	}
}

func TestSettingsFromEnv(t *testing.T) {
	t.Parallel()
	read := func(env map[string]string) (Settings, error) {
		return SettingsFromEnv(func(name string) string { return env[name] })
	}
	got, err := read(nil)
	if err != nil || got != (Settings{TTL: 336 * time.Hour, AccountCenterURL: "https://my.yildizskylab.com", NoticeURL: "https://yildizskylab.com/kvkk-metni.pdf"}) {
		t.Fatalf("defaults %+v %v", got, err)
	}
	got, err = read(map[string]string{"TEAM_INVITATIONS": "on", "TEAM_INVITATION_TTL": "168h",
		"COMMUNICATION_PREFERENCE_ACCOUNT_CENTER_URL": "https://my.test/", "CONTACT_CONSENT_NOTICE_URL": "https://site.test/k.pdf"})
	if err != nil || got != (Settings{Enabled: true, TTL: 168 * time.Hour, AccountCenterURL: "https://my.test", NoticeURL: "https://site.test/k.pdf"}) {
		t.Fatalf("set %+v %v", got, err)
	}
	for _, env := range []map[string]string{
		{"TEAM_INVITATIONS": "yes"}, {"TEAM_INVITATION_TTL": "14"}, {"TEAM_INVITATION_TTL": "1h"}, {"TEAM_INVITATION_TTL": "9000h"},
		{"CONTACT_CONSENT_NOTICE_URL": "k.pdf"},
	} {
		if _, err := read(env); err == nil {
			t.Errorf("%v was taken", env)
		}
	}
}

// The last day counts whole, in Istanbul.
func TestLastMoment(t *testing.T) {
	t.Parallel()
	// 22:30 UTC on the 5th is the 6th in Istanbul.
	end := lastMoment(time.Date(2027, 1, 5, 22, 30, 0, 0, time.UTC))
	if want := time.Date(2027, 1, 6, 20, 59, 59, 0, time.UTC); !end.Equal(want) {
		t.Fatalf("end %s, want %s", end, want)
	}
	i := Invitation{Status: StatusPending, ExpiresAt: end}
	if i.StatusAt(end) != StatusPending || i.StatusAt(end.Add(time.Second)) != StatusExpired {
		t.Fatal("the last day is cut short, or runs over")
	}
}

func TestServiceNeedsItsMailWhenOn(t *testing.T) {
	t.Parallel()
	if _, err := NewService(Config{Settings: Settings{Enabled: true}, Store: &PostgresStore{}}); err == nil {
		t.Fatal("on without its parts")
	}
	off, err := NewService(Config{Store: &PostgresStore{}})
	if err != nil || off.Enabled() || off.Prometheus() != "" {
		t.Fatalf("off: %v", err)
	}
	if a, b := DeriveDeclineKey([]byte("one")), DeriveDeclineKey([]byte("two")); len(a) != declineKeyBytes || string(a) == string(b) {
		t.Fatal("the decline key does not follow its secret")
	}
	var none *Service
	if none.Enabled() || none.Prometheus() != "" {
		t.Fatal("no service is on")
	}
}
