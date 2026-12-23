// Package ticketpage answers the ticket page's public routes: the Ticket an
// access key opens, as JSON, its QR as a PNG and the PDF ticket (ADR 0082;
// docs/ticket-page.md). The page itself is the club site's; core gives it
// the least it needs, and no e-mail, phone, Sky number or ticket type.
package ticketpage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/ticket/theme"
	"github.com/skylab-kulubu/core-backend/internal/ticketimage"
	"github.com/skylab-kulubu/core-backend/internal/ticketqr"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var (
	// ErrNotFound is a key no current Ticket with a holder has, a Ticket of
	// a draft or archived Event, or a key that is not one.
	ErrNotFound = errors.New("ticketpage: not found")
	// ErrGone is a page that has closed (its Event ended more than the
	// grace ago), or a QR or PDF of a cancelled Event.
	ErrGone = errors.New("ticketpage: gone")
	// ErrUnavailable is a PDF that cannot be drawn now (no renderer, or it
	// is busy).
	ErrUnavailable = errors.New("ticketpage: unavailable")
)

// The page's states.
const (
	StateActive         = "active"
	StateEventCancelled = "event_cancelled"
	StateEnded          = "ended"
	// StateTicketCancelled and StateWaitlisted are a Ticket that is not
	// active (docs/ticket-cancellation.md): the page shows the Event and
	// the state, with no QR and no PDF (410).
	StateTicketCancelled = "ticket_cancelled"
	StateWaitlisted      = "waitlisted"
)

// QRSize is the QR PNG's side in pixels.
const QRSize = 512

// Renderer turns the ticket's HTML into a tagged PDF, header drawn at the
// top of every page (core's Gotenberg).
type Renderer interface {
	TaggedPDF(ctx context.Context, html, header string) ([]byte, error)
}

// Config is what the routes need besides the stores.
type Config struct {
	Page ticket.PageConfig
	// APIOrigin is core's public origin (PUBLIC_API_ORIGIN): the QR and PDF
	// links the JSON gives. Empty gives paths.
	APIOrigin string
	// RenderSlots bounds the PDFs drawn at once; RenderWait is how long a
	// request waits for a slot before it is told to try again.
	RenderSlots int
	RenderWait  time.Duration
}

// Service answers the three routes.
type Service struct {
	tickets ticket.Store
	events  event.Store
	users   user.Store
	qrs     ticket.TicketQRs
	render  Renderer
	images  Images
	bands   bands
	cfg     Config
	slots   chan struct{}
	// previews lets one Preview at a time wait for slots, so previews never
	// keep the holders' PDFs and the ticket mail from drawing.
	previews chan struct{}
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Entries reads what the page polls on the Event's day (CheckIns):
	// core's Postgres store. Nil answers every key 404.
	Entries EntryStore
	// TicketImages reads the Event's choice for the PDF's band
	// (docs/ticket-image.md); nil, or a failed read, cuts the cover's
	// middle.
	TicketImages TicketImages
	// Authz decides who may see an Event's sample ticket (Preview); nil
	// refuses everybody.
	Authz authz.Authorizer
}

// TicketImages reads an Event's ticket image choice (ticketimage.Store).
type TicketImages interface {
	Get(ctx context.Context, eventID uuid.UUID) (ticketimage.Setting, error)
}

// EntryStore reads a Ticket's own check-ins by its key in one query
// (ticket.PostgresStore).
type EntryStore interface {
	PageCheckIns(ctx context.Context, key string) (ticket.PageCheckIns, error)
}

// New builds the service. render and images may be nil: no PDF, and a PDF
// without the cover's picture (its band is then the cover's colour).
func New(tickets ticket.Store, events event.Store, users user.Store, qrs ticket.TicketQRs, render Renderer, images Images, cfg Config) *Service {
	if cfg.RenderSlots < 1 {
		cfg.RenderSlots = 2
	}
	if cfg.RenderWait <= 0 {
		cfg.RenderWait = 20 * time.Second
	}
	return &Service{
		tickets: tickets, events: events, users: users, qrs: qrs, render: render, images: images,
		cfg: cfg, slots: make(chan struct{}, cfg.RenderSlots), previews: make(chan struct{}, 1),
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Theme is the look the JSON tells the site: the Event's theme
// (docs/event-theme.md), "kurumsal" for none, and the page's accent.
type Theme struct {
	Key    string `json:"key"`
	Accent string `json:"accent"`
}

// SiteAccent is the club's purple: the ticket page's accent when the Event
// gives none (in this order: the Event's ticket colour, then its cover's
// first colour, then this).
const SiteAccent = "#8B5CF6"

// Accent is the ticket page's accent for the Event (docs/event-theme.md):
// its own ticket colour (ticketAccentColor), else its theme's colour (a
// theme other than Kurumsal), else its cover's first colour, else the
// club's purple.
func Accent(ev event.Event) string {
	if ev.TicketAccentColor != nil && validColor(*ev.TicketAccentColor) {
		return strings.ToUpper(*ev.TicketAccentColor)
	}
	if c := ev.LookTheme().PageAccent; validColor(c) {
		return strings.ToUpper(c)
	}
	for _, c := range ev.CoverColors {
		if validColor(c) {
			return strings.ToUpper(c)
		}
	}
	return SiteAccent
}

// View is the JSON the ticket page reads.
type View struct {
	EventName  string     `json:"eventName"`
	EventStart *time.Time `json:"eventStart"`
	EventEnd   *time.Time `json:"eventEnd"`
	Venue      string     `json:"venue"`
	// VenueAddress and the point are the place's (docs/event-location.md),
	// left out while it has none; DirectionsURL and MapsURL are its links
	// for "Yol tarifi" and "Haritada aç".
	// CoverImageURL is the Event's cover (a public media address), left
	// out while it has none; CoverColors its colours, first the dominant
	// one (empty without a cover).
	CoverImageURL string   `json:"coverImageUrl,omitempty"`
	CoverColors   []string `json:"coverColors"`
	VenueAddress  string   `json:"venueAddress,omitempty"`
	VenueLat      *float64 `json:"venueLat,omitempty"`
	VenueLng      *float64 `json:"venueLng,omitempty"`
	DirectionsURL string   `json:"directionsUrl,omitempty"`
	MapsURL       string   `json:"mapsUrl,omitempty"`
	// MapImageURL is the map of the place's point core drew
	// (docs/event-map.md), MapAttribution the credit to show under it,
	// linked to MapAttributionURL; all left out while there is none.
	MapImageURL       string `json:"mapImageUrl,omitempty"`
	MapAttribution    string `json:"mapAttribution,omitempty"`
	MapAttributionURL string `json:"mapAttributionUrl,omitempty"`
	OwnerTeam         string `json:"ownerTeam"`
	OrganizerName     string `json:"organizerName"` // organizer.Name(OwnerTeam): the club for YK, DK, ADMIN, none
	// CoOrganizerTeams and CoOrganizerNames are the Event's Co-organizer
	// teams shown outside the panel and their names (docs/co-organizers.md);
	// left out for none, never a helper team or a person.
	CoOrganizerTeams []string `json:"coOrganizerTeams,omitempty"`
	CoOrganizerNames string   `json:"coOrganizerNames,omitempty"`
	EventStatus      string   `json:"eventStatus"`
	HolderName       string   `json:"holderName"`
	Code             string   `json:"code"`
	QRToken          string   `json:"qrToken"`
	QRURL            string   `json:"qrUrl"`
	PDFURL           string   `json:"pdfUrl"`
	State            string   `json:"state"`
	// Cancellable is whether the holder may cancel the Ticket from the page
	// now (POST …/cancel, ticket.HolderCancellable): an active Ticket until
	// its Event starts, a waitlisted one until it ends.
	Cancellable bool  `json:"cancellable"`
	Theme       Theme `json:"theme"`
	// TicketAccentColor is the Event's own ticket colour, #RRGGBB, null
	// for none (docs/event-theme.md); Theme.Accent already puts it first.
	TicketAccentColor *string `json:"ticketAccentColor"`
}

// opened is a Ticket the key opened, with its Event and holder.
type opened struct {
	ticket ticket.Ticket
	event  event.Event
	holder string
	state  string
}

func (s *Service) open(ctx context.Context, key string) (opened, error) {
	if !ticket.ValidAccessKey(key) {
		return opened{}, ErrNotFound
	}
	t, err := s.tickets.GetByAccessKey(ctx, key)
	if errors.Is(err, ticket.ErrNotFound) {
		return opened{}, ErrNotFound
	}
	if err != nil {
		return opened{}, err
	}
	if !ticket.Held(t) {
		return opened{}, ErrNotFound
	}
	ev, err := s.events.Get(ctx, t.EventID)
	if errors.Is(err, event.ErrNotFound) {
		return opened{}, ErrNotFound
	}
	if err != nil {
		return opened{}, err
	}
	// A draft does not exist for anyone signed out (ADR 0066).
	if ev.Status == event.StatusDraft {
		return opened{}, ErrNotFound
	}
	now := s.now()
	if s.cfg.Page.Closed(ev, now) {
		return opened{}, ErrGone
	}
	holder, err := s.holderName(ctx, t)
	if err != nil {
		return opened{}, err
	}
	state := StateActive
	switch {
	case t.StatusOf() == ticket.StatusCancelled:
		state = StateTicketCancelled
	case t.StatusOf() == ticket.StatusWaitlisted:
		state = StateWaitlisted
	case ev.Status == event.StatusCancelled:
		state = StateEventCancelled
	case ev.EndedAt(now):
		state = StateEnded
	}
	return opened{ticket: t, event: ev, holder: holder, state: state}, nil
}

// holderName is the name the ticket shows: the guest's, or the member's
// from core's row. A member whose account is no longer active has no page.
func (s *Service) holderName(ctx context.Context, t ticket.Ticket) (string, error) {
	if t.TicketType == ticket.Guest {
		return strings.TrimSpace(t.GuestFirstName + " " + t.GuestLastName), nil
	}
	if s.users == nil || t.OwnerID == nil {
		return "", ErrNotFound
	}
	u, err := s.users.Get(ctx, *t.OwnerID)
	if errors.Is(err, user.ErrNotFound) || errors.Is(err, user.ErrAccountBlocked) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if u.AccountState != "" && u.AccountState != user.AccountActive {
		return "", ErrNotFound
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName), nil
}

func (s *Service) link(key, suffix string) string {
	return strings.TrimRight(s.cfg.APIOrigin, "/") + "/v1/public/tickets/" + key + suffix
}

// Page is the JSON of the Ticket key opens. A cancelled Event's answer
// keeps the Ticket but gives no QR and no PDF.
func (s *Service) Page(ctx context.Context, key string) (View, error) {
	o, err := s.open(ctx, key)
	if err != nil {
		return View{}, err
	}
	ev := o.event
	th := ev.LookTheme()
	v := View{
		EventName: ev.Name, EventStart: ev.StartDate, EventEnd: ev.EndDate,
		Venue: ev.Location, VenueAddress: ev.LocationAddress, VenueLat: ev.LocationLat, VenueLng: ev.LocationLng,
		DirectionsURL: DirectionsURL(ev.Location, ev.LocationAddress, ev.LocationLat, ev.LocationLng),
		MapsURL:       MapsURL(ev.Location, ev.LocationAddress, ev.LocationLat, ev.LocationLng),
		MapImageURL:   media.ConfiguredAddresses().Object(ev.MapImageURL),
		OwnerTeam:     ev.OwnerTeam, OrganizerName: organizer.Name(ev.OwnerTeam), EventStatus: string(ev.Status),
		CoOrganizerTeams: event.PublicCoOrganizerTeams(ev), CoOrganizerNames: organizer.CoNames(event.PublicCoOrganizerTeams(ev)),
		HolderName: o.holder, Code: o.ticket.Code, State: o.state,
		Theme:             Theme{Key: th.Key, Accent: Accent(ev)},
		TicketAccentColor: ev.TicketAccentColor,
		CoverImageURL:     media.ConfiguredAddresses().Object(ev.CoverImageURL),
		CoverColors:       append([]string{}, ev.CoverColors...),
	}
	if v.MapImageURL != "" {
		v.MapAttribution, v.MapAttributionURL = event.MapAttribution, event.MapAttributionURL
	}
	// The button only where it works: not on a Ticket with a check-in or of
	// a Competition's Entrant, which the route refuses (409).
	if ticket.HolderCancellable(ev, o.ticket, s.now()) {
		blocked, err := ticket.CancelBlocked(ctx, s.tickets, o.ticket.ID)
		if err != nil {
			return View{}, err
		}
		v.Cancellable = !blocked
	}
	if !noQR(o.state) {
		token, err := s.token(o)
		if err != nil {
			return View{}, err
		}
		v.QRToken = token
		v.QRURL = s.link(key, "/qr.png")
		v.PDFURL = s.link(key, "/pdf")
	}
	return v, nil
}

// CancelView is the JSON of POST /v1/public/tickets/{key}/cancel: the
// page's new state, and nothing of the person.
type CancelView struct {
	State string `json:"state"`
}

// Cancel is the holder cancelling the Ticket key opens
// (kontenjan-iptal-hatirlatma 03): the key is the holder's right, as it is
// to read it (ADR 0082). The page's own rules first (404, 410), then the
// holder's (ticket.HolderCancel): ticket.ErrCancelClosed once too late,
// ticket.ErrTicketCheckedIn, ticket.ErrTicketInCompetition. A Ticket
// already cancelled answers as a new cancellation does.
func (s *Service) Cancel(ctx context.Context, key string) (CancelView, error) {
	o, err := s.open(ctx, key)
	if err != nil {
		return CancelView{}, err
	}
	if _, err := ticket.HolderCancel(ctx, s.tickets, s.events, o.ticket, s.now()); err != nil {
		return CancelView{}, err
	}
	return CancelView{State: StateTicketCancelled}, nil
}

// CheckInsView is the JSON of GET /v1/public/tickets/{key}/check-ins: the
// Ticket's own check-ins, the Session's title and when, oldest first.
type CheckInsView struct {
	CheckIns []ticket.PageCheckIn `json:"checkIns"`
}

// CheckIns is what the ticket page polls while it is open on the Event's
// day, to greet its holder at the door. The page's own rules, in one query
// rather than the page's several: 404 for an unknown key, a Ticket without
// its holder, a draft or archived Event; 410 once the page has closed.
func (s *Service) CheckIns(ctx context.Context, key string) (CheckInsView, error) {
	if !ticket.ValidAccessKey(key) || s.Entries == nil {
		return CheckInsView{}, ErrNotFound
	}
	got, err := s.Entries.PageCheckIns(ctx, key)
	if errors.Is(err, ticket.ErrNotFound) {
		return CheckInsView{}, ErrNotFound
	}
	if err != nil {
		return CheckInsView{}, err
	}
	if !got.Held || got.Event.Status == event.StatusDraft {
		return CheckInsView{}, ErrNotFound
	}
	if s.cfg.Page.Closed(got.Event, s.now()) {
		return CheckInsView{}, ErrGone
	}
	checkIns := got.CheckIns
	if checkIns == nil {
		checkIns = []ticket.PageCheckIn{}
	}
	return CheckInsView{CheckIns: checkIns}, nil
}

func (s *Service) token(o opened) (string, error) {
	if s.qrs == nil {
		return "", ErrUnavailable
	}
	return s.qrs.Mint(ticketQRClaims(o.ticket, o.event))
}

// QRPNG is the Ticket QR as a PNG: error correction M, a four-module quiet
// zone, black on white, QRSize pixels.
func (s *Service) QRPNG(ctx context.Context, key string) ([]byte, error) {
	o, err := s.open(ctx, key)
	if err != nil {
		return nil, err
	}
	if noQR(o.state) {
		return nil, ErrGone
	}
	token, err := s.token(o)
	if err != nil {
		return nil, err
	}
	return qr.PNG(token, QRSize)
}

// PDF is the ticket as a PDF (one A4 page, more for a long programme or
// description) and its file name, drawn now and never kept.
func (s *Service) PDF(ctx context.Context, key string) (string, []byte, error) {
	o, err := s.open(ctx, key)
	if err != nil {
		return "", nil, err
	}
	if noQR(o.state) {
		return "", nil, ErrGone
	}
	token, err := s.token(o)
	if err != nil {
		return "", nil, err
	}
	pdf, err := s.draw(ctx, o, token, s.slots)
	if err != nil {
		return "", nil, err
	}
	return FileName(o.event.Name), pdf, nil
}

// draw is o as a PDF with token in its QR: ErrUnavailable without a
// renderer, when it fails, or without a place in each of queues, taken in
// that order, within RenderWait.
func (s *Service) draw(ctx context.Context, o opened, token string, queues ...chan struct{}) ([]byte, error) {
	if s.render == nil {
		return nil, ErrUnavailable
	}
	doc, err := s.document(ctx, o, token)
	if err != nil {
		return nil, err
	}
	html, header, err := RenderHTML(doc)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, s.cfg.RenderWait)
	defer cancel()
	for _, queue := range queues {
		select {
		case queue <- struct{}{}:
			defer func() { <-queue }()
		case <-wait.Done():
			return nil, ErrUnavailable
		}
	}
	pdf, err := s.render.TaggedPDF(ctx, html, header)
	if err != nil {
		// Gotenberg unreachable, timed out or failing: try again later
		// (503), the cause for the log.
		return nil, fmt.Errorf("%w: renderer: %w", ErrUnavailable, err)
	}
	return pdf, nil
}

func (s *Service) document(ctx context.Context, o opened, token string) (Document, error) {
	ev := o.event
	th := ev.LookTheme()
	doc := Document{
		EventName: ev.Name, Start: ev.StartDate, End: ev.EndDate,
		Venue: ev.Location, VenueAddress: ev.LocationAddress,
		DirectionsURL: DirectionsURL(ev.Location, ev.LocationAddress, ev.LocationLat, ev.LocationLng),
		OwnerTeam:     ev.OwnerTeam, CoOrganizers: organizer.CoNames(event.PublicCoOrganizerTeams(ev)),
		HolderName: o.holder, Code: o.ticket.Code, QRToken: token,
		Description: ev.Description, Theme: th, IssuedAt: s.now(),
	}
	if ev.TicketNote != nil {
		doc.TicketNote = *ev.TicketNote
	}
	program, err := s.program(ctx, ev)
	if err != nil {
		return Document{}, err
	}
	doc.Days = program
	switch {
	case ev.TicketAccentColor != nil:
		doc.BandColor = *ev.TicketAccentColor
	case len(ev.CoverColors) > 0:
		doc.BandColor = ev.CoverColors[0]
	}
	doc.BandJPEG, doc.BandPoster = s.picture(ctx, ev, th)
	if ev.MapImageID != nil && s.images != nil {
		if data, contentType, ok := s.images.Image(ctx, *ev.MapImageID, ""); ok {
			doc.Map, doc.MapType = data, contentType
			doc.MapAttribution = event.MapAttribution + " · " + strings.TrimPrefix(event.MapAttributionURL, "https://www.")
		}
	}
	return doc, nil
}

// program is the Event's current days and their current Sessions, in time
// order: a cancelled Session is left out, and so is a day left without any.
// A day without a date takes its first Session's.
func (s *Service) program(ctx context.Context, ev event.Event) ([]ProgramDay, error) {
	eventDays, err := s.events.ListDays(ctx, ev.ID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(eventDays, func(a, b event.Day) int {
		return cmp.Or(compareTimes(a.StartDate, b.StartDate), strings.Compare(a.Name, b.Name), strings.Compare(a.ID.String(), b.ID.String()))
	})
	out := make([]ProgramDay, 0, len(eventDays))
	for _, day := range eventDays {
		sessions, err := s.events.ListSessions(ctx, day.ID)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(sessions, func(a, b event.Session) int {
			return cmp.Or(compareTimes(a.StartTime, b.StartTime), cmp.Compare(a.OrderIndex, b.OrderIndex), strings.Compare(a.Title, b.Title))
		})
		pd := ProgramDay{Date: day.StartDate}
		for _, sess := range sessions {
			if sess.Cancelled {
				continue
			}
			if pd.Date == nil {
				pd.Date = sess.StartTime
			}
			pd.Sessions = append(pd.Sessions, ProgramSession{Start: sess.StartTime, End: sess.EndTime, Title: sess.Title, Speaker: sess.SpeakerName, Note: sess.Description})
		}
		if len(pd.Sessions) > 0 {
			out = append(out, pd)
		}
	}
	return out, nil
}

// compareTimes orders by time, a missing one last.
func compareTimes(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	default:
		return a.Compare(*b)
	}
}

// setting is the Event's ticket image choice; SourceAuto without a store
// or when it cannot be read.
func (s *Service) setting(ctx context.Context, ev event.Event) ticketimage.Setting {
	setting := ticketimage.Setting{Source: ticketimage.SourceAuto}
	if s.TicketImages != nil {
		if got, err := s.TicketImages.Get(ctx, ev.ID); err == nil {
			setting = got
		}
	}
	return setting
}

// picture is the PDF's picture at its top for the Event in theme th, and
// whether it is the theme's poster: Kurumsal's band (ticketBand). A theme
// with its own band or a poster (theme.Look) draws the Event's own choice
// alone: its ticket image whole as the poster (PosterAspect), else as the
// band it chose; a cover region as the band; no choice, or one that cannot
// be read, draws the theme's band (nil), never the cover's middle.
func (s *Service) picture(ctx context.Context, ev event.Event, th theme.Theme) ([]byte, bool) {
	look := th.Look
	if look == nil || (look.Band == "" && look.PosterAspect <= 0) {
		return s.ticketBand(ctx, ev), false
	}
	setting := s.setting(ctx, ev)
	img, crop := setting.Band(ev.CoverImageID)
	switch {
	case img == nil || crop == nil:
		return nil, false
	case setting.Source == ticketimage.SourceUpload && look.PosterAspect > 0:
		if poster := s.poster(ctx, *img, look.PosterAspect); poster != nil {
			return poster, true
		}
		return nil, false
	}
	return s.band(ctx, *img, crop), false
}

// poster is the image cut to a theme's poster (Poster) and kept a while,
// as a band is; nil when the image cannot be read.
func (s *Service) poster(ctx context.Context, id uuid.UUID, aspect float64) []byte {
	if s.images == nil {
		return nil
	}
	now := s.now()
	key := fmt.Sprintf("poster/%s/%.3f", id, aspect)
	if data, ok := s.bands.get(key, now); ok {
		return data
	}
	var cut []byte
	var ok bool
	if src, has := s.images.(BandSources); has {
		if data, read := src.BandSource(ctx, id); read {
			cut, ok = Poster(data, aspect)
		}
	}
	if !ok {
		data, _, read := s.images.Image(ctx, id, media.SizePage)
		if !read {
			return nil
		}
		if cut, ok = Poster(data, aspect); !ok {
			return nil
		}
	}
	s.bands.put(key, cut, now)
	return cut
}

// ticketBand is the band's picture for the Event: the image and region
// its ticket image choice names, else the cover's middle; nil when there is
// no picture to cut (the band is then the cover's colour).
func (s *Service) ticketBand(ctx context.Context, ev event.Event) []byte {
	setting := s.setting(ctx, ev)
	img, crop := setting.Band(ev.CoverImageID)
	if img == nil {
		return nil
	}
	data := s.band(ctx, *img, crop)
	if data == nil && ev.CoverImageID != nil && *img != *ev.CoverImageID {
		// The chosen image cannot be read: the cover's middle.
		data = s.band(ctx, *ev.CoverImageID, nil)
	}
	return data
}

// band is the image's band, cut from its largest readable copy to the
// region (nil: its middle) and kept a while; nil when the image cannot be
// read.
func (s *Service) band(ctx context.Context, id uuid.UUID, crop *ticketimage.Crop) []byte {
	if s.images == nil {
		return nil
	}
	now := s.now()
	key := bandKey(id, crop)
	if data, ok := s.bands.get(key, now); ok {
		return data
	}
	var cut []byte
	var ok bool
	if src, has := s.images.(BandSources); has {
		if data, read := src.BandSource(ctx, id); read {
			cut, ok = Band(data, crop)
		}
	}
	if !ok {
		// No original to cut, or one Band could not (too large to decode):
		// the page size, once.
		data, _, read := s.images.Image(ctx, id, media.SizePage)
		if !read {
			return nil
		}
		if cut, ok = Band(data, crop); !ok {
			return nil
		}
	}
	s.bands.put(key, cut, now)
	return cut
}

// LogKey is how a log line names an access key: its first four characters
// (the certificate serial's pattern).
func LogKey(key string) string {
	if len(key) <= 4 {
		return "…"
	}
	return key[:4] + "…"
}

func ticketQRClaims(t ticket.Ticket, ev event.Event) ticketqr.Claims {
	return ticketqr.Claims{Ticket: t.ID, Event: ev.ID, Version: t.QRVersion, ExpiresAt: ticket.QRExpiry(t, ev)}
}

// noQR reports whether a page of state shows no QR and has no PDF: a
// cancelled Event, a cancelled or waitlisted Ticket.
func noQR(state string) bool {
	return state == StateEventCancelled || state == StateTicketCancelled || state == StateWaitlisted
}
