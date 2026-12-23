package attendancedisplay

import (
	"slices"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/event"
)

// schedule is what a link's state is read from: its Event and the Event's
// live Sessions (not archived, not cancelled).
type schedule struct {
	ev       event.Event
	sessions []event.Session
	// window is the Session window a check-in is taken in
	// (doorqr.Gate.SessionWindow).
	window func(start, end *time.Time) (from, until *time.Time)
}

// expiresAt is when the Event's links die: Grace after its end, nil without
// a date.
func (s schedule) expiresAt() *time.Time {
	end := s.ev.EndsAt()
	if end == nil {
		return nil
	}
	at := end.Add(Grace).UTC()
	return &at
}

// state is d's at now, and the Session it is about: the one to show the QR
// of while active, else the next one, nil when there is none to name.
func (s schedule) state(d Display, now time.Time) (State, *event.Session) {
	if d.RevokedAt != nil {
		return StateRevoked, nil
	}
	expires := s.expiresAt()
	if expires == nil || !now.Before(*expires) || s.ev.ArchivedAt != nil || s.ev.Status == event.StatusCancelled {
		return StateEnded, nil
	}
	if s.ev.Status == event.StatusDraft {
		return StateNotStarted, nil
	}
	if d.SessionID != nil {
		return s.pinned(d, now)
	}
	return s.byClock(now)
}

// pinned shows the Session's QR for its whole window, so a hall can be set
// up ahead and a Session that runs late still takes check-ins.
func (s schedule) pinned(d Display, now time.Time) (State, *event.Session) {
	at := slices.IndexFunc(s.sessions, func(sess event.Session) bool { return sess.ID == *d.SessionID })
	if at < 0 {
		return StateEnded, nil
	}
	sess := &s.sessions[at]
	from, until := s.window(sess.StartTime, sess.EndTime)
	switch {
	case from != nil && now.Before(*from):
		return StateNotStarted, sess
	case until != nil && now.After(*until):
		return StateEnded, nil
	}
	return StateActive, sess
}

// byClock is the door's clock rule (event.ResolveCurrent) over the whole
// Event: the one Session under way. A Session without both times is never
// it.
func (s schedule) byClock(now time.Time) (State, *event.Session) {
	current := event.ResolveCurrent(s.sessions, now)
	if current.Session != nil {
		return StateActive, current.Session
	}
	var next *event.Session
	begun, timed := false, false
	for i := range s.sessions {
		sess := &s.sessions[i]
		if sess.StartTime == nil || sess.EndTime == nil {
			continue
		}
		timed = true
		switch {
		case !now.Before(*sess.StartTime) && now.Before(*sess.EndTime):
			return StateOverlap, nil
		case !now.Before(*sess.StartTime):
			begun = true
		case next == nil || sess.StartTime.Before(*next.StartTime):
			next = sess
		}
	}
	switch {
	case !timed:
		return StateNotStarted, nil
	case next == nil:
		return StateEnded, nil
	case begun:
		return StateBetween, next
	}
	return StateNotStarted, next
}
