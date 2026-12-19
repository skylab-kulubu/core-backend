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
