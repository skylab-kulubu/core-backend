package accessreview

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/authz"
)

func TestModeFromEnv(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]Mode{"": ModeOff, " off ": ModeOff, "dry-run": ModeDryRun} {
		if got, err := ModeFromEnv(func(string) string { return raw }); err != nil || got != want {
			t.Errorf("%q = %q %v", raw, got, err)
		}
	}
	// apply comes with the version that takes people out.
	for _, raw := range []string{"on", "apply"} {
		if _, err := ModeFromEnv(func(string) string { return raw }); err == nil {
			t.Errorf("%s is accepted", raw)
		}
	}
}

func TestScopeOf(t *testing.T) {
	t.Parallel()
	policy := authz.DefaultPolicy()
	rules := Rules{PrivilegedRoots: policy.PrivilegedRoots, LeaderSubgroups: policy.LeaderSubgroups}
	for path, want := range map[string]Scope{
		"/UYELER/ARGE/WEBLAB":             ScopeTeamMember,
		"/UYELER/ARGE/WEBLAB/AI":          ScopeTeamMember,
		"/UYELER/ARGE/WEBLAB/LIDERLER":    "",
		"/UYELER/ARGE/WEBLAB/AI/LIDERLER": "",
		"/UYELER/ARGE":                    "",
		"/UYELER":                         "",
		"/UYELER/YK":                      "",
		"/UYELER/YK/BASKAN":               "",
		"/UYELER/DK":                      "",
		"/ROLLER":                         "",
		"/ROLLER/HABER":                   ScopeRoleGroup,
		"/ROLLERX/HABER":                  "",
		"/ADMIN":                          ScopeAdmin,
		"/ADMIN/OPS":                      ScopeAdmin,
	} {
		got, ok := rules.ScopeOf(path)
		if ok != (want != "") || ok && got != want {
			t.Errorf("%s = %q %v, want %q", path, got, ok, want)
		}
	}
}

func TestYearlyWindow(t *testing.T) {
	t.Parallel()
	// A season's end is stored as the day's midnight, UTC or Istanbul.
	for _, end := range []time.Time{time.Date(2027, 6, 30, 0, 0, 0, 0, time.UTC), time.Date(2027, 6, 29, 21, 0, 0, 0, time.UTC)} {
		opens, closes := yearlyWindow(end)
		if want := time.Date(2027, 5, 30, 21, 0, 0, 0, time.UTC); !opens.Equal(want) {
			t.Errorf("opens %s, want %s", opens, want)
		}
		if want := time.Date(2027, 6, 30, 20, 59, 59, 0, time.UTC); !closes.Equal(want) {
			t.Errorf("closes %s, want %s", closes, want)
		}
	}
}

func TestDaysCountsBothEnds(t *testing.T) {
	t.Parallel()
	first := time.Date(2027, 2, 1, 22, 30, 0, 0, time.UTC) // 2 February in Istanbul.
	for last, want := range map[string]int{"2027-02-01": 0, "2027-02-02": 1, "2027-02-04": 3, "2027-04-02": 60} {
		day, err := ParseDay(last)
		if err != nil {
			t.Fatal(err)
		}
		if got := days(first, day); got != want {
			t.Errorf("to %s: %d, want %d", last, got, want)
		}
	}
	if _, err := ParseDay("01.02.2027"); err == nil {
		t.Error("a day is YYYY-MM-DD")
	}
}

func TestStatusAtItsLastMoment(t *testing.T) {
	t.Parallel()
	closes := time.Date(2027, 6, 30, 20, 59, 59, 0, time.UTC)
	r := Review{Status: StatusOpen, ClosesAt: closes}
	if r.StatusAt(closes) != StatusOpen || r.StatusAt(closes.Add(time.Second)) != StatusClosing {
		t.Fatal("an open review takes answers until its last moment")
	}
}

func TestCursorIsRefusedWhenItIsNotOurs(t *testing.T) {
	t.Parallel()
	key, err := parseCursor(cursorOf(Item{Target: Target{Scope: ScopeAppAssignment, ClientID: "forms"}, Role: "skyforms:access"}))
	if err != nil || key.Of != "forms" || key.Role != "skyforms:access" {
		t.Fatalf("%+v %v", key, err)
	}
	for _, raw := range []string{"!", "e30", "eyJzIjoieCJ9", "eyJzIjoidGVhbV9tZW1iZXIiLCJvIjoiXHUwMDAwIn0"} {
		if _, err := parseCursor(raw); err == nil {
			t.Errorf("%q", raw)
		}
	}
}
