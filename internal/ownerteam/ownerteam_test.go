package ownerteam_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
)

// tree is a Group tree: each code's one path; unread says it could not be
// read.
type tree struct {
	paths  map[string]string
	unread bool
}

func (t tree) TeamPath(team string) (string, bool) {
	if t.unread {
		return "", false
	}
	path, ok := t.paths[strings.ToUpper(strings.TrimSpace(team))]
	return path, ok
}

func (tree) SubTeams(string) []string { return nil }

func (t tree) Readable() bool { return !t.unread }

var realm = map[string]string{
	"WEBLAB":   "/UYELER/ARGE/WEBLAB",
	"GEZI":     "/UYELER/ORGANIZASYON/BIZBIZE/GEZI",
	"BASKAN":   "/UYELER/YK/BASKAN",
	"LIDERLER": "/UYELER/ARGE/WEBLAB/LIDERLER",
	"ARGE":     "/UYELER/ARGE",
}

func TestCheck(t *testing.T) {
	t.Parallel()
	rule := ownerteam.New(tree{paths: realm}, authz.DefaultPolicy())
	for code, stored := range map[string]string{"": "", " weblab ": "WEBLAB", "gezi": "GEZI", "yk": "YK", "ADMIN": "ADMIN", "dk": "DK"} {
		if got, err := rule.Check(code); err != nil || got != stored {
			t.Fatalf("%q: %q %v, want %q", code, got, err, stored)
		}
	}
	for code, reason := range map[string]string{
		"BASKAN": ownerteam.PrivilegedTeam, "LIDERLER": ownerteam.UnknownTeam, "ARGE": ownerteam.UnknownTeam,
		"NOPE": ownerteam.UnknownTeam, "/UYELER/ARGE/WEBLAB": ownerteam.InvalidCode,
	} {
		var refused *ownerteam.Error
		if _, err := rule.Check(code); !errors.As(err, &refused) || refused.Reason != reason {
			t.Fatalf("%q: %v, want %s", code, err, reason)
		}
	}
}

// A tree that cannot be read cannot tell an unknown code: ErrUnavailable,
// never unknown_team. The club's names need no tree.
func TestCheckUnreadable(t *testing.T) {
	t.Parallel()
	rule := ownerteam.New(tree{unread: true}, authz.DefaultPolicy())
	if _, err := rule.Check("WEBLAB"); !errors.Is(err, ownerteam.ErrUnavailable) {
		t.Fatalf("%v, want ErrUnavailable", err)
	}
	if got, err := rule.Check("YK"); err != nil || got != "YK" {
		t.Fatalf("YK: %q %v", got, err)
	}
}

// No tree, or no rule, keeps the code as given (a core no Keycloak backs).
func TestCheckWithoutATree(t *testing.T) {
	t.Parallel()
	if got, err := ownerteam.New(nil, authz.DefaultPolicy()).Check(" BASKAN "); err != nil || got != "BASKAN" {
		t.Fatalf("no tree: %q %v", got, err)
	}
	var none *ownerteam.Rule
	if got, err := none.Check("BASKAN"); err != nil || got != "BASKAN" {
		t.Fatalf("no rule: %q %v", got, err)
	}
}
