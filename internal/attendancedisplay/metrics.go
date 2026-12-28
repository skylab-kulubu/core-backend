package attendancedisplay

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// openFor is how long after its last ask a screen counts as open: more than
// one missed refresh.
const openFor = 2 * time.Minute

// Metrics counts the QRs minted for displays and the screens open now, in
// this process. No Event, Session or link is named. A nil one counts
// nothing.
type Metrics struct {
	mu    sync.Mutex
	mints uint64
	asks  map[uuid.UUID]time.Time
	// Now is the clock of a scrape; nil is time.Now.
	Now func() time.Time
}

func (m *Metrics) asked(id uuid.UUID, state State, now time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if state == StateActive {
		m.mints++
	}
	if m.asks == nil {
		m.asks = map[uuid.UUID]time.Time{}
	}
	m.sweep(now)
	m.asks[id] = now
}

func (m *Metrics) sweep(now time.Time) {
	for id, at := range m.asks {
		if now.Sub(at) > openFor {
			delete(m.asks, id)
		}
	}
}

// Prometheus renders both in the text exposition format.
func (m *Metrics) Prometheus() string {
	if m == nil {
		return ""
	}
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweep(now)
	var out strings.Builder
	out.WriteString("# TYPE skylab_attendance_display_mints_total counter\n")
	out.WriteString("skylab_attendance_display_mints_total " + strconv.FormatUint(m.mints, 10) + "\n")
	out.WriteString("# TYPE skylab_attendance_displays_open gauge\n")
	out.WriteString("skylab_attendance_displays_open " + strconv.Itoa(len(m.asks)) + "\n")
	return out.String()
}
