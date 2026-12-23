package problemreport

import (
	"slices"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// Every app of the embedded register has a name for its notices, or each
// of its notices would be skipped.
func TestEveryRegisteredAppHasANoticeName(t *testing.T) {
	apps, err := identity.LoadProblemReportApps(identity.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	keys := apps.ProblemReportAppKeys()
	if err := checkAppNames(keys); err != nil {
		t.Fatal(err)
	}
	for app := range appNames {
		if !slices.Contains(keys, app) {
			t.Errorf("%s is named but not in config/problem-report-apps.json", app)
		}
	}
}
