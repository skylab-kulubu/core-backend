package certificate

import (
	"time"

	"github.com/skylab-kulubu/core-backend/internal/event"
)

// istanbul is the zone of every date a certificate prints, whatever zone the
// process runs in; the verification page (skylab-site) shows its dates in it
// too.
var istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// printedDate is t's Europe/Istanbul day as a certificate prints it.
func printedDate(t time.Time) string {
	return t.In(istanbul).Format("02.01.2006")
}

// eventDates is the Event's date as a certificate prints it: one day when it
// starts and ends on the same Europe/Istanbul day (or has only one of the
// two), else the first and the last; "" without a date.
func eventDates(ev event.Event) string {
	switch {
	case ev.StartDate == nil && ev.EndDate == nil:
		return ""
	case ev.StartDate == nil:
		return printedDate(*ev.EndDate)
	case ev.EndDate == nil:
		return printedDate(*ev.StartDate)
	}
	first, last := printedDate(*ev.StartDate), printedDate(*ev.EndDate)
	if first == last {
		return first
	}
	return first + " – " + last
}
