package shorturl

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
)

// Why a click was lost: its hop went on, and it is in no count.
const (
	// LostTimedOut: writing it took longer than HitBudget.
	LostTimedOut = "timed_out"
	// LostNotWritten: anything else.
	LostNotWritten = "not_written"
)

// lostClicks counts the clicks that were lost on /v1/metrics
// (docs/observability.md). No link and no person.
type lostClicks struct{ timedOut, notWritten atomic.Int64 }

func (l *lostClicks) add(err error) {
	if lostBecause(err) == LostTimedOut {
		l.timedOut.Add(1)
		return
	}
	l.notWritten.Add(1)
}

func lostBecause(err error) string {
	var pgErr *pgconn.PgError
	// 57014 is a statement PostgreSQL ended, 55P03 a lock it did not wait for.
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03") {
		return LostTimedOut
	}
	return LostNotWritten
}

// Prometheus is the service's metrics in Prometheus' text format.
func (s *service) Prometheus() string {
	return fmt.Sprintf("# TYPE skylab_short_link_clicks_lost_total counter\n"+
		"skylab_short_link_clicks_lost_total{reason=%q} %d\n"+
		"skylab_short_link_clicks_lost_total{reason=%q} %d\n",
		LostTimedOut, s.lost.timedOut.Load(), LostNotWritten, s.lost.notWritten.Load())
}
