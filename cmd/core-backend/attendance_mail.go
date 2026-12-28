package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/attendancemail"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// attendanceMailConfig is the door's mails' settings
// (docs/attendance-mail.md).
type attendanceMailConfig struct {
	// On is ATTENDANCE_MAIL: unset or off is off, on is on.
	On bool
	// WelcomeType is SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY and
	// RecordedType SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY: unset is the
	// type's own key, empty queues none of that kind.
	WelcomeType, RecordedType string
	// SummaryOn is ATTENDANCE_SUMMARY_MAIL: unset or off is off; on, the
	// day's summary goes while ATTENDANCE_MAIL is on too.
	SummaryOn bool
	// SummaryType is SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY: unset is the
	// type's own key, empty plans no summary.
	SummaryType string
	// SummaryDelay is ATTENDANCE_SUMMARY_DELAY, how long after the day's last
	// Session: unset is attendancemail.DefaultSummaryDelay.
	SummaryDelay time.Duration
	// PerMinute is ATTENDANCE_MAIL_PER_MINUTE: unset is
	// attendancemail.DefaultPerMinute, 0 no bound.
	PerMinute int
}

// summaryType is the summary's template key when the day's summary goes,
// else empty.
func (c attendanceMailConfig) summaryType() string {
	if !c.On || !c.SummaryOn {
		return ""
	}
	return c.SummaryType
}

// maxSummaryDelay bounds ATTENDANCE_SUMMARY_DELAY: later, "today" is
// yesterday.
const maxSummaryDelay = 12 * time.Hour

// attendanceMailFromEnv reads the door's mails' settings. A value that does
// not parse stops core.
func attendanceMailFromEnv(getenv func(string) string, lookup func(string) (string, bool)) (attendanceMailConfig, error) {
	on, err := onOff(getenv, "ATTENDANCE_MAIL")
	if err != nil {
		return attendanceMailConfig{}, err
	}
	summaryOn, err := onOff(getenv, "ATTENDANCE_SUMMARY_MAIL")
	if err != nil {
		return attendanceMailConfig{}, err
	}
	cfg := attendanceMailConfig{
		On:           on,
		SummaryOn:    summaryOn,
		SummaryType:  templateKey(lookup, "SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY", mail.AttendanceSummaryType),
		SummaryDelay: attendancemail.DefaultSummaryDelay,
		WelcomeType:  templateKey(lookup, "SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY", mail.AttendanceWelcomeType),
		RecordedType: templateKey(lookup, "SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY", mail.AttendanceRecordedType),
		PerMinute:    attendancemail.DefaultPerMinute,
	}
	if raw := strings.TrimSpace(getenv("ATTENDANCE_MAIL_PER_MINUTE")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return attendanceMailConfig{}, fmt.Errorf("ATTENDANCE_MAIL_PER_MINUTE must be a whole number, 0 or more, not %q", raw)
		}
		cfg.PerMinute = n
	}
	if raw := strings.TrimSpace(getenv("ATTENDANCE_SUMMARY_DELAY")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 || d > maxSummaryDelay {
			return attendanceMailConfig{}, fmt.Errorf("ATTENDANCE_SUMMARY_DELAY must be a duration between 0s and %s, such as 30m, not %q", maxSummaryDelay, raw)
		}
		cfg.SummaryDelay = d
	}
	return cfg, nil
}

// startAttendanceMail starts the worker that sends the door's mails until
// ctx is cancelled, and answers a channel that closes once it has stopped.
// Off, without SkyNotify, or with every kind off, no scan queues anything and
// no day is planned: turned on later, it does not tell the scans and the days
// of meanwhile.
func startAttendanceMail(ctx context.Context, cfg attendanceMailConfig, store *ticket.PostgresStore, queue attendancemail.Queue, events *event.PostgresStore, users user.Store, sky *mail.SkyNotify, logf func(string, ...any)) <-chan struct{} {
	off := make(chan struct{})
	close(off)
	store.NotifyAttendance(false, false)
	store.NotifyAttendanceSummary(false)
	summary := cfg.summaryType()
	if summary == "" || sky == nil {
		// Since when the summary is on is forgotten: turned on again, it
		// starts from then.
		offCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := queue.SummaryOff(offCtx); err != nil {
			logf("attendance mail: the day's summary is off, but since when it was on could not be cleared: %v", err)
		}
		cancel()
	}
	switch {
	case !cfg.On:
		logf("attendance mail: off (ATTENDANCE_MAIL is not on)")
		return off
	case sky == nil:
		logf("attendance mail: off (SkyNotify is not configured)")
		return off
	case cfg.WelcomeType == "" && cfg.RecordedType == "" && summary == "":
		logf("attendance mail: off (the template keys are empty)")
		return off
	}
	svc, err := attendancemail.NewService(attendancemail.Config{
		Queue: queue, Tickets: store, Events: events, Users: users, Mail: sky,
		WelcomeType: cfg.WelcomeType, RecordedType: cfg.RecordedType, PerMinute: cfg.PerMinute,
		SummaryType: summary, SummaryDelay: cfg.SummaryDelay,
	})
	if err != nil {
		logf("attendance mail: OFF, %v", err)
		return off
	}
	store.NotifyAttendance(cfg.WelcomeType != "", cfg.RecordedType != "")
	store.NotifyAttendanceSummary(summary != "")
	pace := "no per-minute bound"
	if cfg.PerMinute > 0 {
		pace = strconv.Itoa(cfg.PerMinute) + "/min"
	}
	after := ""
	if summary != "" {
		after = " " + cfg.SummaryDelay.String() + " after the day's last Session"
	}
	logf("attendance mail: on (welcome %s, recorded %s, summary %s%s; %s)", orOff(cfg.WelcomeType), orOff(cfg.RecordedType), orOff(summary), after, pace)
	return svc.Run(ctx, logf)
}

func orOff(key string) string {
	if key == "" {
		return "off"
	}
	return key
}
