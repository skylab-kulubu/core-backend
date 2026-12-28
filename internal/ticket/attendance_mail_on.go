package ticket

// AttendanceMailOn answers which of the door's mails core queues now
// (NotifyAttendance, NotifyAttendanceSummary, docs/attendance-mail.md): off
// until the worker starts, and for good when ATTENDANCE_MAIL is off, SkyNotify
// is not configured or the kind's template key is empty; the day's summary
// also while ATTENDANCE_SUMMARY_MAIL is off. The admin panel's switches read
// it through GET /v1/users/me/capabilities (features).
func (s *PostgresStore) AttendanceMailOn() (welcome, recorded, summary bool) {
	return s.mailWelcome.Load(), s.mailRecorded.Load(), s.mailSummary.Load()
}

// NotifyAttendanceSummary says whether the worker plans the day's summary.
// No scan queues it: the worker does once the day is over
// (internal/attendancemail), so this only answers AttendanceMailOn.
func (s *PostgresStore) NotifyAttendanceSummary(on bool) { s.mailSummary.Store(on) }
