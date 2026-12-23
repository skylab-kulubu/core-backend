package problemreport

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

var ErrNotFound = errors.New("problem_report_not_found")

type TeamQuery struct {
	App, Status, Cursor string
	Limit               int
}

type TeamPage struct {
	Items      []TeamSummary `json:"items"`
	NextCursor string        `json:"nextCursor"`
}

type TeamSummary struct {
	ID         uuid.UUID `json:"id"`
	App        string    `json:"app"`
	Kind       string    `json:"kind" enums:"bug,suggestion,other"`
	Preview    string    `json:"preview"`
	AppVersion string    `json:"appVersion"`
	Platform   string    `json:"platform"`
	Status     string    `json:"status" enums:"open,closed"`
	CreatedAt  time.Time `json:"createdAt" format:"date-time"`
}

type Reporter struct {
	ID          uuid.UUID `json:"id"`
	DisplayName string    `json:"displayName"`
}

type TeamDetail struct {
	Report
	Reporter *Reporter `json:"reporter,omitempty"`
}

type Capabilities struct {
	Read   bool `json:"read"`
	Manage bool `json:"manage"`
}

// teamScope is one app's reports a list may show: the owner Team's, or
// with everyOwner those of every Team that owned the app (YK, ADMIN, DK).
type teamScope struct {
	app        string
	team       uuid.UUID
	everyOwner bool
}

type reportRef struct {
	app            string
	team, reporter uuid.UUID
}

type teamFilter struct {
	scopes []teamScope
	status string
	after  *teamCursor
	limit  int
}

type TeamStore interface {
	teamList(context.Context, teamFilter) ([]TeamSummary, error)
	teamReference(context.Context, uuid.UUID) (reportRef, error)
	teamDetail(context.Context, uuid.UUID, reportRef, bool) (TeamDetail, error)
}

type TeamService struct {
	store  TeamStore
	auth   *Authorizer
	images media.ProblemReportImages
}

func NewTeamService(store TeamStore, auth *Authorizer) *TeamService {
	return &TeamService{store: store, auth: auth}
}

func (s *TeamService) scopes(ctx context.Context, p authz.Principal, app string) ([]teamScope, Capabilities, error) {
	if s.auth == nil || s.auth.owners == nil {
		return nil, Capabilities{}, ErrUnavailable
	}
	keys := []string{app}
	if app == "" {
		registry, ok := s.auth.owners.(interface{ ProblemReportAppKeys() []string })
		if !ok {
			return nil, Capabilities{}, ErrUnavailable
		}
		keys = registry.ProblemReportAppKeys()
	}
	var allowed []teamScope
	var caps Capabilities
	for _, key := range keys {
		// The scope names the exact Group the decision checked. A second
		// lookup after checking membership could select another Team's rows.
		access, scope, err := s.auth.access(ctx, p, key, nil, uuid.Nil)
		if err != nil {
			return nil, Capabilities{}, err
		}
		if !access.Read {
			continue
		}
		if !scope.everyOwner && scope.team == uuid.Nil {
			return nil, Capabilities{}, ErrUnavailable
		}
		allowed = append(allowed, scope)
		caps.Read = true
		caps.Manage = caps.Manage || access.Manage
	}
	return allowed, caps, nil
}

// CapabilitiesFor is a menu hint. Neither a page cursor nor a previous
// capabilities response carries permission to read a report.
func (s *TeamService) CapabilitiesFor(ctx context.Context, p authz.Principal) (Capabilities, error) {
	_, caps, err := s.scopes(ctx, p, "")
	return caps, err
}

func (s *TeamService) List(ctx context.Context, p authz.Principal, q TeamQuery) (TeamPage, error) {
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Limit < 1 || q.Limit > 100 {
		return TeamPage{}, &InvalidError{Fields: []string{"limit"}}
	}
	if q.Status != "" && q.Status != "open" && q.Status != "closed" {
		return TeamPage{}, &InvalidError{Fields: []string{"status"}}
	}
	filter := teamFilter{status: q.Status, limit: q.Limit + 1}
	if q.Cursor != "" {
		filter.after = parseTeamCursor(q.Cursor)
		if filter.after == nil || (q.Status != "" && filter.after.status != q.Status) {
			return TeamPage{}, &InvalidError{Fields: []string{"cursor"}}
		}
	}
	scopes, _, err := s.scopes(ctx, p, q.App)
	if err != nil {
		return TeamPage{}, err
	}
	if len(scopes) == 0 {
		return TeamPage{}, ErrForbidden
	}
	filter.scopes = scopes
	rows, err := s.store.teamList(ctx, filter)
	if err != nil {
		return TeamPage{}, err
	}
	page := TeamPage{Items: rows}
	if len(rows) > q.Limit {
		page.Items = rows[:q.Limit]
		page.NextCursor = teamCursorOf(rows[q.Limit-1])
	}
	if page.Items == nil {
		page.Items = []TeamSummary{}
	}
	return page, nil
}

func (s *TeamService) Detail(ctx context.Context, p authz.Principal, id uuid.UUID) (TeamDetail, error) {
	person, ref, err := s.readableReport(ctx, p, id)
	if err != nil {
		return TeamDetail{}, err
	}
	// Own reads always use the same projection as Mine, even during a
	// directory outage or when the reporter is also on the Team.
	return s.store.teamDetail(ctx, id, ref, person != ref.reporter)
}

// A previous detail response or a signed link is never an access grant.
func (s *TeamService) readableReport(ctx context.Context, p authz.Principal, id uuid.UUID) (uuid.UUID, reportRef, error) {
	person, err := personID(p)
	if err != nil {
		return uuid.Nil, reportRef{}, err
	}
	if id == uuid.Nil {
		return uuid.Nil, reportRef{}, &InvalidError{Fields: []string{"id"}}
	}
	if s.auth == nil {
		return uuid.Nil, reportRef{}, ErrUnavailable
	}
	ref, err := s.store.teamReference(ctx, id)
	if err != nil {
		return uuid.Nil, reportRef{}, err
	}
	access, err := s.auth.RecordAccess(ctx, p, ref.app, ref.team, ref.reporter)
	// Only a caller-supplied app filter can be invalid. A retired app on
	// a stored report gives nobody else a Team grant.
	if errors.Is(err, ErrAppUnknown) {
		return uuid.Nil, reportRef{}, ErrForbidden
	}
	if err != nil {
		return uuid.Nil, reportRef{}, err
	}
	if !access.Read {
		return uuid.Nil, reportRef{}, ErrForbidden
	}
	return person, ref, nil
}

// The cursor follows the open-first order, then creation time and UUID,
// both descending. PostgreSQL timestamps have microsecond precision.
type teamCursor struct {
	status string
	at     time.Time
	id     uuid.UUID
}

func teamCursorOf(r TeamSummary) string {
	raw := r.Status + "." + strconv.FormatInt(r.CreatedAt.UnixMicro(), 10) + "." + r.ID.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func parseTeamCursor(token string) *teamCursor {
	if len(token) > 96 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil
	}
	status, rest, ok := strings.Cut(string(raw), ".")
	if !ok || (status != "open" && status != "closed") {
		return nil
	}
	micros, id, ok := strings.Cut(rest, ".")
	if !ok {
		return nil
	}
	n, err := strconv.ParseInt(micros, 10, 64)
	if err != nil {
		return nil
	}
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil {
		return nil
	}
	at := time.UnixMicro(n).UTC()
	if at.Year() < 1 || at.Year() > 9999 || teamCursorOf(TeamSummary{Status: status, CreatedAt: at, ID: parsed}) != token {
		return nil
	}
	return &teamCursor{status: status, at: at, id: parsed}
}
