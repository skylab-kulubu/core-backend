package event

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The public reads of the sites (docs/public-events.md): the ended Events
// (GET /v1/events?period=past) and the calendar feed (GET
// /v1/public/events.ics). Both answer what anyone may see, the same signed
// in or out: published and cancelled Events, never a draft or an archived
// (deleted) one, as the public projection answers them (ProjectFor(nil)).

const (
	// PastPageDefault and PastPageMax are a past page's size when none is
	// asked for, and at most.
	PastPageDefault = 20
	PastPageMax     = 50
)

// PastQuery is a page of the ended Events: a team's (as ListTeam: Owner
// team or a Co-organizer team shown outside the panel, never a helper
// team), a Season's, those after Before in the list's order, at most Limit.
type PastQuery struct {
	Team     string
	SeasonID *uuid.UUID
	Before   PastCursor
	Limit    int
}

// CalendarQuery is the Events of the calendar feed: a team's and a
// Season's, as PastQuery.
type CalendarQuery struct {
	Team     string
	SeasonID *uuid.UUID
}

// PastPage is a page of the ended Events, newest first, and the cursor of
// the next page ("" on the last).
type PastPage struct {
	Items []Event `json:"items"`
	Next  string  `json:"-"`
}

// PastCursor is the place of the last Event of a page in the list's order:
// its start (its end when it has none) and its id. The zero cursor is the
// first page.
type PastCursor struct {
	At time.Time
	ID uuid.UUID
}

// IsZero reports whether c is the first page's.
func (c PastCursor) IsZero() bool { return c.ID == uuid.Nil }

// ErrInvalidCursor is a cursor no page gave out.
var ErrInvalidCursor = errors.New("event: invalid cursor")

// String is c as the next page's opaque token.
func (c PastCursor) String() string {
	if c.IsZero() {
		return ""
	}
	raw := strconv.FormatInt(c.At.UnixMicro(), 10) + "." + c.ID.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// ParsePastCursor reads a token String gave out.
func ParsePastCursor(token string) (PastCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return PastCursor{}, ErrInvalidCursor
	}
	micros, id, ok := strings.Cut(string(raw), ".")
	if !ok {
		return PastCursor{}, ErrInvalidCursor
	}
	at, err := strconv.ParseInt(micros, 10, 64)
	if err != nil {
		return PastCursor{}, ErrInvalidCursor
	}
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil {
		return PastCursor{}, ErrInvalidCursor
	}
	return PastCursor{At: time.UnixMicro(at).UTC(), ID: parsed}, nil
}

// pastAt is the time the past list orders e by: its start, else its end.
// An ended Event has one of them (an undated one never ends).
func pastAt(e Event) time.Time {
	if e.StartDate != nil {
		return *e.StartDate
	}
	if e.EndDate != nil {
		return *e.EndDate
	}
	return time.Time{}
}

// pastCursorOf is the cursor that continues after e.
func pastCursorOf(e Event) PastCursor {
	return PastCursor{At: pastAt(e).UTC().Truncate(time.Microsecond), ID: e.ID}
}

// pastBefore reports whether a comes before b in the past list: started
// later, or as late with the greater id (PostgreSQL's uuid order, byte by
// byte).
func pastBefore(aAt time.Time, aID uuid.UUID, bAt time.Time, bID uuid.UUID) bool {
	if !aAt.Equal(bAt) {
		return aAt.After(bAt)
	}
	return bytes.Compare(aID[:], bID[:]) > 0
}

// sortCalendar orders the feed's Events by start, then id (PostgreSQL's
// uuid order).
func sortCalendar(events []Event) {
	slices.SortFunc(events, func(a, b Event) int {
		if c := a.StartDate.Compare(*b.StartDate); c != 0 {
			return c
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})
}

// publicStatus reports whether an Event of status s is in a public read:
// published or cancelled, never a draft.
func publicStatus(s Status) bool {
	return s == StatusPublished || s == StatusCancelled
}

// pastPageSize is the page size of a query's limit: the default for none,
// PastPageMax at most.
func pastPageSize(limit int) int {
	switch {
	case limit <= 0:
		return PastPageDefault
	case limit > PastPageMax:
		return PastPageMax
	default:
		return limit
	}
}

func (s *service) ListPast(ctx context.Context, q PastQuery) (PastPage, error) {
	size := pastPageSize(q.Limit)
	q.Limit = size + 1
	events, err := s.store.ListPast(ctx, q)
	if err != nil {
		return PastPage{}, err
	}
	page := PastPage{}
	if len(events) > size {
		events = events[:size]
		page.Next = pastCursorOf(events[size-1]).String()
	}
	page.Items = s.ProjectAllFor(nil, s.publishAll(events))
	return page, nil
}

func (s *service) ListCalendar(ctx context.Context, q CalendarQuery) ([]Event, error) {
	events, err := s.store.ListCalendar(ctx, q, CalendarMax)
	if err != nil {
		return nil, err
	}
	return s.ProjectAllFor(nil, s.publishAll(events)), nil
}
