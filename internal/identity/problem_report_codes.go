package identity

import (
	"context"
	"strings"
	"sync"

	"github.com/skylab-kulubu/core-backend/config"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
)

// RecordProblemReportApp is the kind a code_in_use refusal names when the
// problem report app register (config/problem-report-apps.json) names the
// code as an app's owner Team. Renaming or deleting that Team would leave
// the app without an owner: new reports would fail until the register
// changes.
const RecordProblemReportApp = "problem_report_app"

// problemReportCodes are the owner codes of the embedded register, compared
// without case, whatever PROBLEM_REPORTS says. Startup refuses a register
// that does not parse (LoadProblemReportApps).
var problemReportCodes = sync.OnceValue(func() map[string]bool {
	teams, err := parseProblemReportApps(config.ProblemReportApps)
	if err != nil {
		return nil
	}
	codes := map[string]bool{}
	for _, code := range teams {
		codes[strings.ToLower(code)] = true
	}
	return codes
})

// registerLedger is the Team code ledger whose References also name the
// register: every rename and deletion asks them under the same lock.
type registerLedger struct{ teamcode.Ledger }

func (l registerLedger) Locked(ctx context.Context, write func(ctx context.Context, records teamcode.Records) error) error {
	return l.Ledger.Locked(ctx, func(ctx context.Context, records teamcode.Records) error {
		return write(ctx, registerRecords{records})
	})
}

type registerRecords struct{ teamcode.Records }

func (r registerRecords) References(ctx context.Context, code string) ([]string, error) {
	kinds, err := r.Records.References(ctx, code)
	if err != nil {
		return nil, err
	}
	if problemReportCodes()[strings.ToLower(strings.TrimSpace(code))] {
		kinds = append(kinds, RecordProblemReportApp)
	}
	return kinds, nil
}
