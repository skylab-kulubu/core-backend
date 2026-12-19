package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestProblemReportOwner(t *testing.T) {
	dir := NewMemory()
	apps, err := LoadProblemReportApps(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	g := Group{ID: id.String(), Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"}
	check := func(app string, want uuid.UUID, failed bool) {
		t.Helper()
		got, err := apps.ProblemReportOwner(t.Context(), app)
		if got != want || (err != nil) != failed {
			t.Fatalf("owner of %q = %s, %v", app, got, err)
		}
	}
	check("skyapp", uuid.Nil, true)
	dir.PutGroup(Group{ID: id.String(), Name: "MOBILAB", Path: "/UYELER/ORGANIZASYON/MOBILAB"})
	check("skyapp", uuid.Nil, true)
	dir.PutGroup(g)
	check("skyapp", id, false)
	incomplete, err := LoadProblemReportApps(incompleteReportGroups{dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := incomplete.ProblemReportOwner(t.Context(), "skyapp"); !errors.Is(err, ErrIncompleteGroups) {
		t.Fatalf("used a partial tree: %v", err)
	}
	for _, unknown := range []string{"SkyApp", "skyapp ", "other", ""} {
		check(unknown, uuid.Nil, false)
	}
	dir.PutGroup(Group{ID: uuid.NewString(), Name: "mobilab", Path: "/UYELER/ARGE/OTHER/mobilab"})
	check("skyapp", uuid.Nil, true)
}

type incompleteReportGroups struct{ *Memory }

func (incompleteReportGroups) ListGroupsComplete(context.Context) ([]Group, error) {
	return nil, ErrIncompleteGroups
}

func TestProblemReportAppsRejectInvalidConfig(t *testing.T) {
	for _, bad := range []string{
		`{}`, `null`, `[]`, `{"skyapp":"MOBILAB"}{}`, `{"skyapp":"A/B"}`, `{"skyapp":"LIDERLER"}`,
		`{"skyapp":"MOBILAB","skyapp":"WEBLAB"}`, `{"skyapp":null}`, `{"SkyApp":"MOBILAB"}`, `{"":"MOBILAB"}`,
	} {
		if _, err := parseProblemReportApps([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestProblemReportAccessOf(t *testing.T) {
	for _, value := range []string{"", "true", "MEMBERS", "members ", " leaders", "unknown", "leaders"} {
		if got := ProblemReportAccessOf(map[string]string{TeamAttrProblemReportAccess: value}); got != "leaders" {
			t.Errorf("%q opened the team", value)
		}
	}
	if ProblemReportAccessOf(nil) != "leaders" {
		t.Error("missing opens the team")
	}
	attrs := firstAttrs(&map[string][]string{TeamAttrProblemReportAccess: {"members", "leaders"}})
	if ProblemReportAccessOf(attrs) != "leaders" {
		t.Error("ambiguous group values widened access")
	}
	if ProblemReportAccessOf(map[string]string{TeamAttrProblemReportAccess: "members"}) != "members" {
		t.Error("explicit selection lost")
	}
}
