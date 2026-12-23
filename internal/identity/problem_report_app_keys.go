package identity

import (
	"maps"
	"slices"
)

// ProblemReportAppKeys returns the configured applications, never a cached
// owner. The caller resolves and checks each owner at the time of the read.
func (a *ProblemReportApps) ProblemReportAppKeys() []string {
	if a == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(a.teams))
}

// ProblemReportOwnerPath is the configured owner Team's path, from the
// register alone. Membership at or below it is a precondition for Team
// access, so other people are decided without reading the directory.
func (a *ProblemReportApps) ProblemReportOwnerPath(app string) (string, bool) {
	if a == nil {
		return "", false
	}
	code, ok := a.teams[app]
	if !ok {
		return "", false
	}
	return problemReportOwnerPath(code), true
}
