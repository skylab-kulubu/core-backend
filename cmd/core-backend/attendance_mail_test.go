package main

import (
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/attendancemail"
)

func TestAttendanceMailFromEnv(t *testing.T) {
	env := func(vars map[string]string) (func(string) string, func(string) (string, bool)) {
		return func(name string) string { return vars[name] }, func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		}
	}
	const welcome, recorded, summary = "event.attendance-welcome", "event.attendance-recorded", "event.attendance-day-summary"
	const delay = attendancemail.DefaultSummaryDelay
	for name, tc := range map[string]struct {
		vars map[string]string
		want attendanceMailConfig
	}{
		"unset is off":                {map[string]string{}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: attendancemail.DefaultPerMinute}},
		"on":                          {map[string]string{"ATTENDANCE_MAIL": " on "}, attendanceMailConfig{On: true, WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: 20}},
		"off spelled":                 {map[string]string{"ATTENDANCE_MAIL": "off"}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: 20}},
		"own key":                     {map[string]string{"SKYNOTIFY_ATTENDANCE_WELCOME_TEMPLATE_KEY": " club.welcome "}, attendanceMailConfig{WelcomeType: "club.welcome", RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: 20}},
		"no receipts":                 {map[string]string{"SKYNOTIFY_ATTENDANCE_RECORDED_TEMPLATE_KEY": ""}, attendanceMailConfig{WelcomeType: welcome, SummaryType: summary, SummaryDelay: delay, PerMinute: 20}},
		"own pace":                    {map[string]string{"ATTENDANCE_MAIL_PER_MINUTE": "10"}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: 10}},
		"no bound":                    {map[string]string{"ATTENDANCE_MAIL_PER_MINUTE": "0"}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay}},
		"summary on":                  {map[string]string{"ATTENDANCE_MAIL": "on", "ATTENDANCE_SUMMARY_MAIL": "on"}, attendanceMailConfig{On: true, SummaryOn: true, WelcomeType: welcome, RecordedType: recorded, SummaryType: summary, SummaryDelay: delay, PerMinute: 20}},
		"summary's own key and delay": {map[string]string{"SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY": "club.day", "ATTENDANCE_SUMMARY_DELAY": " 45m "}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, SummaryType: "club.day", SummaryDelay: 45 * time.Minute, PerMinute: 20}},
		"summary's key empty":         {map[string]string{"SKYNOTIFY_ATTENDANCE_SUMMARY_TEMPLATE_KEY": "", "ATTENDANCE_SUMMARY_DELAY": "0s"}, attendanceMailConfig{WelcomeType: welcome, RecordedType: recorded, PerMinute: 20}},
	} {
		got, err := attendanceMailFromEnv(env(tc.vars))
		if err != nil || got != tc.want {
			t.Fatalf("%s: %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
	for _, bad := range []map[string]string{
		{"ATTENDANCE_MAIL": "true"},
		{"ATTENDANCE_MAIL_PER_MINUTE": "-1"},
		{"ATTENDANCE_MAIL_PER_MINUTE": "twenty"},
		{"ATTENDANCE_SUMMARY_MAIL": "yes"},
		{"ATTENDANCE_SUMMARY_DELAY": "30"},
		{"ATTENDANCE_SUMMARY_DELAY": "-5m"},
		{"ATTENDANCE_SUMMARY_DELAY": "13h"},
	} {
		if _, err := attendanceMailFromEnv(env(bad)); err == nil {
			t.Fatalf("%v must be refused", bad)
		}
	}
}

// The day's summary goes only with both settings on and a template key.
func TestSummaryNeedsBothSettings(t *testing.T) {
	for _, tc := range []struct {
		mail, summary bool
		key, want     string
	}{
		{false, false, "k", ""}, {true, false, "k", ""}, {false, true, "k", ""}, {true, true, "", ""}, {true, true, "k", "k"},
	} {
		if got := (attendanceMailConfig{On: tc.mail, SummaryOn: tc.summary, SummaryType: tc.key}).summaryType(); got != tc.want {
			t.Errorf("mail %v, summary %v, key %q: %q, want %q", tc.mail, tc.summary, tc.key, got, tc.want)
		}
	}
}
