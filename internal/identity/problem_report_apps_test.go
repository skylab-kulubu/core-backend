package identity

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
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
		if got != want || (err != nil) != failed || (failed && !errors.Is(err, ErrIncompleteGroups)) {
			t.Fatalf("owner of %q = %s, %v", app, got, err)
		}
	}
	check("skyapp", uuid.Nil, true)
	dir.PutGroup(Group{ID: id.String(), Name: "MOBILAB", Path: "/UYELER/ORGANIZASYON/MOBILAB"})
	check("skyapp", uuid.Nil, true)
	dir.PutGroup(g)
	// A Group with the same name elsewhere does not matter.
	dir.PutGroup(Group{ID: uuid.NewString(), Name: "mobilab", Path: "/UYELER/ARGE/OTHER/mobilab"})
	dir.Ops = nil
	check("skyapp", id, false)
	// One read by path, never the realm's whole tree.
	if !slices.Equal(dir.Ops, []string{"GetGroup"}) {
		t.Fatalf("owner reads %v", dir.Ops)
	}
	dir.Ops = nil
	for _, unknown := range []string{"SkyApp", "skyapp ", "other", ""} {
		check(unknown, uuid.Nil, false)
	}
	if len(dir.Ops) != 0 {
		t.Fatalf("an unknown app read the directory: %v", dir.Ops)
	}
	for name, answer := range map[string]Group{
		"another name": {ID: id.String(), Name: "MOBILAB2", Path: g.Path},
		"another path": {ID: id.String(), Name: g.Name, Path: "/UYELER/ARGE/MOBILAB/X"},
		"bad id":       {ID: "MOBILAB", Name: g.Name, Path: g.Path},
		"nil id":       {ID: uuid.Nil.String(), Name: g.Name, Path: g.Path},
	} {
		odd, err := LoadProblemReportApps(answeringGroups{g: answer})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := odd.ProblemReportOwner(t.Context(), "skyapp"); got != uuid.Nil || !errors.Is(err, ErrIncompleteGroups) {
			t.Fatalf("%s: %s, %v", name, got, err)
		}
	}
	down := errors.New("keycloak down")
	failing, err := LoadProblemReportApps(answeringGroups{err: down})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := failing.ProblemReportOwner(t.Context(), "skyapp"); got != uuid.Nil || !errors.Is(err, down) {
		t.Fatalf("directory failure: %s, %v", got, err)
	}
}

type answeringGroups struct {
	g   Group
	err error
}

func (a answeringGroups) GetGroup(context.Context, string) (Group, error) { return a.g, a.err }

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

// Only a Group at an app's configured path can own it. There, a failed or
// inconsistent read is an outage, never a refusal.
func TestProblemReportAppsOwns(t *testing.T) {
	ctx := t.Context()
	g := Group{ID: uuid.NewString(), Name: "MOBILAB", Path: "/UYELER/ARGE/MOBILAB"}
	apps, err := LoadProblemReportApps(answeringGroups{g: g})
	if err != nil {
		t.Fatal(err)
	}
	if owner, err := apps.owns(ctx, g); !owner || err != nil {
		t.Fatalf("owner: %v, %v", owner, err)
	}
	for _, other := range []Group{
		{ID: g.ID, Name: "WEBLAB", Path: "/UYELER/ARGE/WEBLAB"},
		{ID: g.ID, Name: "MOBILAB", Path: "/UYELER/ORGANIZASYON/MOBILAB"},
		{ID: g.ID, Name: "LIDERLER", Path: "/UYELER/ARGE/MOBILAB/LIDERLER"},
	} {
		if owner, err := apps.owns(ctx, other); owner || err != nil {
			t.Fatalf("%s owns an app: %v", other.Path, err)
		}
	}
	for name, dir := range map[string]answeringGroups{
		"read failed":   {err: errors.New("keycloak down")},
		"missing":       {err: ErrNotFound},
		"another Group": {g: Group{ID: uuid.NewString(), Name: g.Name, Path: g.Path}},
	} {
		apps, err := LoadProblemReportApps(dir)
		if err != nil {
			t.Fatal(err)
		}
		if owner, err := apps.owns(ctx, g); owner || !errors.Is(err, ErrProblemReportOwnerUnverified) {
			t.Fatalf("%s: %v, %v", name, owner, err)
		}
	}
	var off *ProblemReportApps
	if owner, err := off.owns(ctx, g); owner || err != nil {
		t.Fatal("disabled register owns an app")
	}
}

// The register's owner codes are named as in use under the Team code lock,
// compared without case and blanks, beside core's own records.
func TestProblemReportCodesInUse(t *testing.T) {
	ledger := teamcode.NewMemoryLedger()
	ledger.HoldAs(teamcode.RecordCertificate, "mobilab")
	err := registerLedger{ledger}.Locked(t.Context(), func(ctx context.Context, records teamcode.Records) error {
		for code, want := range map[string][]string{
			"MOBILAB":   {teamcode.RecordCertificate, RecordProblemReportApp},
			" mobilab ": {teamcode.RecordCertificate, RecordProblemReportApp},
			"WEBLAB":    nil,
			"MOBILAB2":  nil,
		} {
			got, err := records.References(ctx, code)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%q: %v, %v", code, got, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
