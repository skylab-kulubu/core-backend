package attendancedisplay

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/doorqr"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	// idleRefresh is how often a screen without a QR asks again.
	idleRefresh = 30 * time.Second
	// minRefresh is the shortest wait asked of a screen: just before a
	// Session starts.
	minRefresh = 5 * time.Second

	erasedName = "Silinmiş kullanıcı"
)

// Events reads a link's Event and its schedule (event.Store).
type Events interface {
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (event.Event, error)
	ListDays(ctx context.Context, eventID uuid.UUID) ([]event.Day, error)
	ListSessions(ctx context.Context, eventDayID uuid.UUID) ([]event.Session, error)
}

// Service makes, lists and revokes an Event's links and answers their
// screens.
type Service struct {
	Store  Store
	Events Events
	// Door says who may open the Event's door: who may show a door QR may
	// make and revoke links, who may read the Event's Tickets lists them.
	Door ticket.DoorEvents
	Gate *doorqr.Gate
	// People reads the makers' names (user.Store.Accounts).
	People func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]user.Account, error)
	// URL is URLEnv's value.
	URL     string
	Metrics *Metrics
	Now     func() time.Time
	Logger  *log.Logger
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Input is a new link. TTLSeconds is its QRs' lifetime, nil for the default.
type Input struct {
	SessionID  *uuid.UUID
	Label      string
	TTLSeconds *int
}

// Digest is what is kept of a key.
func Digest(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

// Create makes a link and its key. The key is in the answer's URL and
// nowhere else: a lost link is revoked and made again.
func (s *Service) Create(ctx context.Context, p authz.Principal, eventID uuid.UUID, in Input) (Created, error) {
	ev, err := s.Door.DoorEvent(ctx, p, eventID, true)
	if err != nil {
		return Created{}, err
	}
	plan, err := s.schedule(ctx, ev)
	if err != nil {
		return Created{}, err
	}
	d := Display{
		ID: uuid.New(), EventID: ev.ID, SessionID: in.SessionID, Label: strings.TrimSpace(in.Label),
		TTL: doorqr.DefaultTTL, CreatedBy: lifecycle.ActorID(p.ID),
	}
	if in.TTLSeconds != nil {
		// Bounded before it is multiplied.
		d.TTL = time.Duration(min(max(*in.TTLSeconds, 0), 1000)) * time.Second
	}
	var fields []string
	if n := utf8.RuneCountInString(d.Label); n < 1 || n > MaxLabelRunes || !utf8.ValidString(d.Label) || strings.ContainsFunc(d.Label, unicode.IsControl) {
		fields = append(fields, "label")
	}
	if d.TTL < doorqr.MinDisplayTTL || d.TTL > doorqr.MaxDisplayTTL {
		fields = append(fields, "ttlSeconds")
	}
	untimed := false
	if in.SessionID != nil {
		at := slices.IndexFunc(plan.sessions, func(sess event.Session) bool { return sess.ID == *in.SessionID })
		if at < 0 {
			fields = append(fields, "sessionId")
		} else {
			untimed = plan.sessions[at].StartTime == nil || plan.sessions[at].EndTime == nil
		}
	}
	if len(fields) > 0 {
		return Created{}, &InvalidError{Fields: fields}
	}
	if untimed {
		// The static QR's rule: without times the QR would be there for as
		// long as the link lives.
		return Created{}, &ticket.InvalidError{Code: ticket.CodeSessionTimesRequired}
	}
	if plan.expiresAt() == nil {
		return Created{}, ErrNoEventDates
	}
	// The key of the ticket page's shape: 128 random bits.
	key, err := ticket.NewAccessKey()
	if err != nil {
		return Created{}, err
	}
	if d, err = s.Store.Insert(ctx, d, Digest(key)); err != nil {
		return Created{}, err
	}
	names, err := s.names(ctx, []Display{d})
	if err != nil {
		return Created{}, err
	}
	return Created{View: s.view(plan, d, names), URL: strings.Replace(s.URL, KeyPlaceholder, key, 1)}, nil
}

// List is the Event's links, latest first, the revoked ones too.
func (s *Service) List(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]View, error) {
	ev, err := s.Door.DoorEvent(ctx, p, eventID, false)
	if err != nil {
		return nil, err
	}
	list, err := s.Store.List(ctx, ev.ID)
	if err != nil {
		return nil, err
	}
	plan, err := s.schedule(ctx, ev)
	if err != nil {
		return nil, err
	}
	names, err := s.names(ctx, list)
	if err != nil {
		return nil, err
	}
	out := make([]View, len(list))
	for i, d := range list {
		out[i] = s.view(plan, d, names)
	}
	return out, nil
}

// Revoke takes a link back; one already revoked stays as it was. The Event
// need not be open: a draft, a cancelled or an archived one may open again.
func (s *Service) Revoke(ctx context.Context, p authz.Principal, eventID, displayID uuid.UUID) error {
	ev, err := s.Door.ClosedDoorEvent(ctx, p, eventID)
	if err != nil {
		return err
	}
	return s.Store.Revoke(ctx, ev.ID, displayID, lifecycle.ActorID(p.ID))
}

// Current is what the screen of the link with key shows now, with a freshly
// minted QR while a Session takes check-ins. ErrNotFound for a key that is
// none.
func (s *Service) Current(ctx context.Context, key string) (Current, error) {
	if !ticket.ValidAccessKey(key) {
		return Current{}, ErrNotFound
	}
	d, err := s.Store.ByKey(ctx, Digest(key))
	if err != nil {
		return Current{}, err
	}
	now := s.now()
	state, sess := StateRevoked, (*event.Session)(nil)
	if d.RevokedAt == nil {
		ev, err := s.Events.GetIncludingArchived(ctx, d.EventID)
		if err != nil {
			return Current{}, err
		}
		plan, err := s.schedule(ctx, ev)
		if err != nil {
			return Current{}, err
		}
		state, sess = plan.state(d, now)
	}
	out := Current{State: state, RefreshAfterSeconds: seconds(idleRefresh)}
	if sess != nil {
		id := sess.ID
		out.SessionID, out.SessionTitle, out.StartsAt = &id, sess.Title, sess.StartTime
	}
	if state == StateActive {
		pass, err := s.Gate.MintDisplay(sess.ID, d.EventID, d.TTL)
		if err != nil {
			return Current{}, err
		}
		svg, err := qr.PlainSVG(pass.URL)
		if err != nil {
			return Current{}, err
		}
		expires := pass.ExpiresAt
		out.URL, out.SVG, out.ExpiresAt = pass.URL, string(svg), &expires
		out.RefreshAfterSeconds = seconds(pass.RefreshAfter)
	} else if sess != nil && sess.StartTime != nil {
		// The QR comes with the Session, not up to half a minute after it.
		if wait := sess.StartTime.Sub(now); wait > 0 && wait < idleRefresh {
			out.RefreshAfterSeconds = seconds(max(wait, minRefresh))
		}
	}
	s.Metrics.asked(d.ID, state, now)
	// The list's "last seen" is no reason to leave the hall without a QR.
	if err := s.Store.Seen(ctx, d.ID, now); err != nil && !errors.Is(err, context.Canceled) {
		logger := s.Logger
		if logger == nil {
			logger = log.Default()
		}
		obslog.Printf(ctx, logger, "attendance display %s: last seen: %v", d.ID, err)
	}
	return out, nil
}

// seconds rounds up: a screen that asks a moment late misses nothing, one
// that asks early gets the same answer again.
func seconds(d time.Duration) int { return int((d + time.Second - 1) / time.Second) }

func (s *Service) schedule(ctx context.Context, ev event.Event) (schedule, error) {
	out := schedule{ev: ev, window: s.Gate.SessionWindow}
	days, err := s.Events.ListDays(ctx, ev.ID)
	if err != nil {
		return schedule{}, err
	}
	for _, day := range days {
		sessions, err := s.Events.ListSessions(ctx, day.ID)
		if err != nil {
			return schedule{}, err
		}
		for _, sess := range sessions {
			if !sess.Cancelled {
				out.sessions = append(out.sessions, sess)
			}
		}
	}
	return out, nil
}

func (s *Service) names(ctx context.Context, list []Display) (map[uuid.UUID]user.Account, error) {
	var ids []uuid.UUID
	for _, d := range list {
		if d.CreatedBy != nil && !slices.Contains(ids, *d.CreatedBy) {
			ids = append(ids, *d.CreatedBy)
		}
	}
	if s.People == nil || len(ids) == 0 {
		return nil, nil
	}
	return s.People(ctx, ids)
}

func (s *Service) view(plan schedule, d Display, names map[uuid.UUID]user.Account) View {
	state, _ := plan.state(d, s.now())
	v := View{
		ID: d.ID, Label: d.Label, SessionID: d.SessionID, TTLSeconds: seconds(d.TTL), State: state,
		CreatedBy: d.CreatedBy, CreatedByName: erasedName, CreatedAt: d.CreatedAt, LastSeenAt: d.LastSeenAt,
		ExpiresAt: plan.expiresAt(), RevokedAt: d.RevokedAt,
	}
	if d.SessionID != nil {
		if at := slices.IndexFunc(plan.sessions, func(sess event.Session) bool { return sess.ID == *d.SessionID }); at >= 0 {
			v.SessionTitle = plan.sessions[at].Title
		}
	}
	if d.CreatedBy != nil {
		if a, ok := names[*d.CreatedBy]; ok && a.Stored && !a.Blocked {
			v.CreatedByName = strings.TrimSpace(a.User.FirstName + " " + a.User.LastName)
		}
	}
	return v
}
