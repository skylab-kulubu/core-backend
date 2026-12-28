package news

import (
	"errors"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// The worker logs when SkyNotify stops answering, when its reason changes and
// when it answers again, once each; one without the route is left alone for an
// hour, any other is asked again in the next pass.
func TestMeasureWatch(t *testing.T) {
	t.Parallel()
	refused := func(status int) MeasureReport {
		return MeasureReport{}.unanswered(&mail.NewsSendError{SendError: mail.SendError{Status: status}})
	}
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	var w measureWatch
	for i, step := range []struct {
		report MeasureReport
		line   string
		waits  bool
	}{
		{MeasureReport{Read: 3}, "", false},
		{refused(405), "SkyNotify does not answer: status 405", true},
		{refused(405), "", true},
		{MeasureReport{}, "", false},
		{refused(404), "SkyNotify does not answer: status 404", true},
		{refused(503), "SkyNotify does not answer: status 503", false},
		{MeasureReport{Read: 2}.unanswered(errors.New("no route to host")), "SkyNotify does not answer: no answer", false},
		{refused(0), "", false},
		{MeasureReport{Read: 1}, "SkyNotify answers again", false},
		{MeasureReport{Read: 200}, "", false},
	} {
		if line := w.passed(step.report, now); line != step.line {
			t.Errorf("%d: %q, want %q", i, line, step.line)
		}
		if waits := w.until.Equal(now.Add(time.Hour)); waits != step.waits {
			t.Errorf("%d: not asked until %s, at %s", i, w.until, now)
		}
		now = now.Add(2 * time.Hour)
	}
}
