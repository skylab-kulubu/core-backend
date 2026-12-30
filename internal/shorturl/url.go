package shorturl

import (
	"time"

	"github.com/google/uuid"
)

// HitRetention is how long the hourly cleanup keeps a click row before it
// deletes it, address and all. With the retention sweep in apply mode that
// cleanup does not run: the row stays and the sweep empties its personal
// fields after a year (ADR-0062, internal/retention).
const HitRetention = 90 * 24 * time.Hour

// HitListWindow is how far back the click list and a form's channel
// statistics look, whatever is kept: 90 days, as before the rows were kept
// longer.
const HitListWindow = 90 * 24 * time.Hour

const (
	SourcePersonal = "personal"
	SourceForm     = "form"
	SourceEvent    = "event"
	SourceNews     = "news"
)

type URL struct {
	ID         uuid.UUID  `json:"id"`
	Alias      string     `json:"alias"`
	URL        string     `json:"url"`
	ClickCount int        `json:"clickCount"`
	CreatedBy  *uuid.UUID `json:"createdBy,omitempty"`
	FormID     *uuid.UUID `json:"formId,omitempty"`
	EventID    *uuid.UUID `json:"eventId,omitempty"`
	// NewsID is the News whose shared link this is, which manages it.
	NewsID *uuid.UUID `json:"newsId,omitempty"`
	// PageNewsID is the News whose page the link opens, whoever made it: the
	// clicks are the News's.
	PageNewsID *uuid.UUID `json:"-"`
	Label      string     `json:"label,omitempty"`
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
	DisabledBy *uuid.UUID `json:"disabledBy,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// Source names who manages the link: its event, its form, its News, or the
// person who created it.
func (u URL) Source() string {
	switch {
	case u.EventID != nil:
		return SourceEvent
	case u.FormID != nil:
		return SourceForm
	case u.NewsID != nil:
		return SourceNews
	default:
		return SourcePersonal
	}
}

// managed reports whether the link is not its creator's to change: an event,
// a form or a News decides its name and target.
func (u URL) managed() bool { return u.Source() != SourcePersonal }

type Hit struct {
	ID        uuid.UUID  `json:"id"`
	URLID     uuid.UUID  `json:"urlId"`
	Alias     string     `json:"alias"`
	CreatedAt time.Time  `json:"createdAt"`
	IP        string     `json:"ip"`
	UserAgent string     `json:"userAgent"`
	Referer   string     `json:"referer"`
	UTM       UTM        `json:"utm"`
	UserID    *uuid.UUID `json:"userId,omitempty"`
}

// SourceCount is the number of hits under one utm_source; an empty source
// counts the hits that carried no tag. Scans is the part of Count that came
// from a QR code: utm_medium=qr, or the plain utm_source=qr code.
type SourceCount struct {
	Source string `json:"source"`
	Count  int    `json:"count"`
	Scans  int    `json:"scans"`
}

// MediumQR marks a hop that came from scanning a QR code.
const MediumQR = "qr"

func (h Hit) scanned() bool {
	return h.UTM.Medium == MediumQR || h.UTM.Source == MediumQR
}

type Stats struct {
	Since   time.Time     `json:"since"`
	Total   int           `json:"total"`
	Sources []SourceCount `json:"sources"`
}

const (
	ReasonInvalid  = "invalid"
	ReasonReserved = "reserved"
	ReasonTaken    = "taken"
)

// The reasons a link is refused (InvalidError).
const (
	ReasonAliasInvalid   = "alias_invalid"
	ReasonAliasReserved  = "alias_reserved"
	ReasonURLRequired    = "url_required"
	ReasonURLInvalid     = "url_invalid"
	ReasonURLOtherForm   = "url_other_form"
	ReasonDaysOutOfRange = "days_out_of_range"
	ReasonSubjectInvalid = "token_subject_invalid"
)

type Availability struct {
	Alias     string `json:"alias"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}
