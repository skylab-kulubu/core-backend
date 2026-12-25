package membership

import (
	"strings"
	"time"
	_ "time/tzdata" // A membership ends with an Istanbul day whatever the image carries.
)

// Day is a calendar day in Istanbul, "2006-01-02"; "" is none. Two days
// compare as their strings do.
type Day string

var istanbul = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return time.FixedZone("Europe/Istanbul", 3*60*60)
	}
	return loc
}()

// DayOf is the day it is in Istanbul at t.
func DayOf(t time.Time) Day { return Day(t.In(istanbul).Format(time.DateOnly)) }

// ParseDay reads a "2006-01-02" day; ok is false for anything else.
func ParseDay(raw string) (d Day, ok bool) {
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(raw))
	if err != nil || t.Year() < 1 {
		return "", false
	}
	return Day(t.Format(time.DateOnly)), true
}

// LabelAfter is the name of the year to set after one that ends on last: the
// twelve months from the next day, or the later ones today is in when those
// are over too.
func LabelAfter(last, today Day) string {
	starts, err := time.Parse(time.DateOnly, string(last))
	if err != nil {
		return ""
	}
	for starts = starts.AddDate(0, 0, 1); ; starts = starts.AddDate(1, 0, 0) {
		if ends := dayIn(starts.AddDate(1, 0, -1)); ends >= today {
			return Label(dayIn(starts), ends)
		}
	}
}

func dayIn(date time.Time) Day { return Day(date.Format(time.DateOnly)) }

// Label is the name of a year from its first and last day: "2026–2027", or
// "2027" when both are in the same calendar year.
func Label(startsOn, endsOn Day) string {
	first, _, _ := strings.Cut(string(startsOn), "-")
	last, _, _ := strings.Cut(string(endsOn), "-")
	if first == last {
		return first
	}
	return first + "–" + last
}
