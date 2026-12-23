package ticket

import "testing"

func TestAttendanceMailOnFollowsNotifyAttendance(t *testing.T) {
	t.Parallel()
	s := &PostgresStore{}
	if w, r, d := s.AttendanceMailOn(); w || r || d {
		t.Fatalf("before the worker: %v %v %v, want off", w, r, d)
	}
	s.NotifyAttendance(true, false)
	if w, r, d := s.AttendanceMailOn(); !w || r || d {
		t.Fatalf("welcome only: %v %v %v", w, r, d)
	}
	s.NotifyAttendance(false, true)
	if w, r, d := s.AttendanceMailOn(); w || !r || d {
		t.Fatalf("recorded only: %v %v %v", w, r, d)
	}
	s.NotifyAttendance(false, false)
	s.NotifyAttendanceSummary(true)
	if w, r, d := s.AttendanceMailOn(); w || r || !d {
		t.Fatalf("summary only: %v %v %v", w, r, d)
	}
}
