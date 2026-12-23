package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// Seasons reads the Seasons (season.Store): a meeting's Season is the one
// its start falls in, else the active one (spec "Varlıklar ve şema").
type Seasons interface {
	List(ctx context.Context, activeOnly bool) ([]season.Season, error)
	GetIncludingArchived(ctx context.Context, id uuid.UUID) (season.Season, error)
}

// The Team settings the workspace reads from the Team's Group attributes
// (docs/team-delegation.md "Team settings"; ADR 0096),
// written through PUT /v1/groups/{id}/settings.
const (
	AttrLateMinutes          = identity.TeamAttrMeetingLateMinutes
	AttrAbsenceNoticeExcused = identity.TeamAttrAbsenceNoticeExcused
	AttrMemberResources      = identity.TeamAttrMemberResources
)

// Settings are a Team's workspace settings.
type Settings struct {
	LateAfterMinutes     int  `json:"lateAfterMinutes"`
	AbsenceNoticeExcused bool `json:"absenceNoticeExcused"`
	// MemberResources: the members add to the resource library too, not its
	// managers alone.
	MemberResources bool `json:"memberResources"`
}

// SettingsOf reads the settings from a Team's attributes.
func SettingsOf(attrs map[string]string) Settings {
	return Settings{LateAfterMinutes: identity.MeetingLateMinutesOf(attrs), AbsenceNoticeExcused: identity.AbsenceNoticeExcusedOf(attrs),
		MemberResources: identity.MemberResourcesOf(attrs)}
}

// Options wire a Service.
type Options struct {
	Config  Config
	Store   *PostgresStore
	Dir     Directory
	Authz   authz.Authorizer
	Seasons Seasons
	// Files are the tasks' submission files; nil refuses every file
	// (file_invalid) and every read link.
	Files *SubmissionFiles
	// Audit records each report download (ActionWorkspaceExport) in the
	// Team audit record; nil records none.
	Audit teamaudit.Writer
	Now   func() time.Time
	Logf  func(string, ...any)
}

// Service decides and keeps the workspace's records.
type Service struct {
	config  Config
	store   *PostgresStore
	dir     Directory
	az      authz.Authorizer
	seasons Seasons
	files   *SubmissionFiles
	audit   teamaudit.Writer
	now     func() time.Time
	logf    func(string, ...any)
}

// NewService wires a Service; a nil Now is time.Now, a nil Logf logs
// nothing.
func NewService(o Options) (*Service, error) {
	if o.Store == nil || o.Dir == nil || o.Authz == nil || o.Seasons == nil {
		return nil, errors.New("workspace: a store, a directory, an authorizer and the seasons are needed")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return &Service{config: o.Config, store: o.Store, dir: o.Dir, az: o.Authz, seasons: o.Seasons, files: o.Files, audit: o.Audit, now: o.Now, logf: o.Logf}, nil
}

// Config is the switch the service runs with.
func (s *Service) Config() Config { return s.config }

// TeamRef names a Team in an answer.
type TeamRef struct {
	ID          string                 `json:"id"`
	Code        string                 `json:"code"`
	Path        string                 `json:"path"`
	DisplayName identity.LocalizedText `json:"displayName"`
}

func refOf(g identity.WorkspaceGroup) TeamRef {
	return TeamRef{ID: g.ID, Code: g.Code, Path: g.Path, DisplayName: g.DisplayName}
}

// team reads the top Team groupID whose workspace is open: ErrNotFound for
// a Group that is no top Team, a Team the switch keeps closed, or one
// Keycloak does not know.
func (s *Service) team(ctx context.Context, groupID string) (identity.WorkspaceGroup, error) {
	if !s.config.Enabled() {
		return identity.WorkspaceGroup{}, ErrNotFound
	}
	g, err := s.dir.WorkspaceGroup(ctx, groupID)
	if errors.Is(err, identity.ErrNotFound) {
		return identity.WorkspaceGroup{}, ErrNotFound
	}
	if err != nil {
		return identity.WorkspaceGroup{}, unavailable(err)
	}
	if !g.TopTeam() || !s.config.Opens(g.Code) {
		return identity.WorkspaceGroup{}, ErrNotFound
	}
	return g, nil
}

// open is the caller and the workspace of groupID, which the caller reads:
// ErrForbidden for a workspace they do not read (a service account, an
// outsider), ErrNotFound for none.
func (s *Service) open(ctx context.Context, p authz.Principal, groupID string) (*caller, identity.WorkspaceGroup, error) {
	team, err := s.team(ctx, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, err
	}
	c := s.callerOf(p)
	if !c.person {
		return nil, identity.WorkspaceGroup{}, ErrForbidden
	}
	a, err := c.access(ctx, team, nil)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, err
	}
	if !a.Read {
		return nil, identity.WorkspaceGroup{}, ErrForbidden
	}
	return c, team, nil
}

// scopeOf reads the scope ids of a request: each a Team in team's tree,
// each once; team itself, or no id, is the whole Team (nil). Anything else
// is a 400 scope_invalid.
func (s *Service) scopeOf(ctx context.Context, team identity.WorkspaceGroup, ids []string) ([]identity.WorkspaceGroup, error) {
	if len(ids) > MaxScopeGroups {
		return nil, problem(http.StatusBadRequest, CodeScopeInvalid, "a scope names at most 20 Groups")
	}
	var out []identity.WorkspaceGroup
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == team.ID {
			return nil, nil
		}
		if slices.ContainsFunc(out, func(g identity.WorkspaceGroup) bool { return g.ID == id }) {
			continue
		}
		g, err := s.dir.WorkspaceGroup(ctx, id)
		if errors.Is(err, identity.ErrNotFound) {
			return nil, problem(http.StatusBadRequest, CodeScopeInvalid, "a scope Group is no Sub-team of this Team")
		}
		if err != nil {
			return nil, unavailable(err)
		}
		if g.TopTeamID != team.ID || !team.Contains(g.Path) {
			return nil, problem(http.StatusBadRequest, CodeScopeInvalid, "a scope Group is no Sub-team of this Team")
		}
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b identity.WorkspaceGroup) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func ids(scope []identity.WorkspaceGroup) []string {
	out := make([]string, 0, len(scope))
	for _, g := range scope {
		out = append(out, g.ID)
	}
	return out
}

// recordAccess decides on a stored record of scope ids. A scope Group that
// is gone, or no longer in the Team, is left out; a scope left with none
// is read and managed by the whole Team's managers and Privileged only.
func (s *Service) recordAccess(ctx context.Context, c *caller, team identity.WorkspaceGroup, scope []string) (Access, error) {
	if len(scope) == 0 {
		return c.access(ctx, team, nil)
	}
	var groups []identity.WorkspaceGroup
	for _, id := range scope {
		g, err := s.dir.WorkspaceGroup(ctx, id)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return Access{}, unavailable(err)
		}
		if g.TopTeamID == team.ID && team.Contains(g.Path) {
			groups = append(groups, g)
		}
	}
	if len(groups) == 0 {
		a, err := c.access(ctx, team, nil)
		if err != nil {
			return Access{}, err
		}
		a.InScope = false
		a.Read = a.Manage || c.privRead
		return a, nil
	}
	return c.access(ctx, team, groups)
}

// Summary is GET /v1/workspaces/{groupId}.
type Summary struct {
	Team     TeamRef         `json:"team"`
	Role     string          `json:"role"`
	Can      map[string]bool `json:"can"`
	SubTeams []SubTeam       `json:"subTeams"`
	Settings Settings        `json:"settings"`
}

// SubTeam is a Sub-team in the summary, for the scope picker.
type SubTeam struct {
	TeamRef
	CanManage bool `json:"canManage"`
}

// Workspace is the summary of groupID's workspace for the caller.
func (s *Service) Workspace(ctx context.Context, p authz.Principal, groupID string) (Summary, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return Summary{}, err
	}
	found, err := s.dir.WorkspaceSubTeams(ctx, team)
	if err != nil {
		return Summary{}, unavailable(err)
	}
	// Each read again by id with the Groups above it: what a Leader
	// manages is decided on that chain.
	subs := make([]identity.WorkspaceGroup, 0, len(found))
	for _, sub := range found {
		g, err := s.dir.WorkspaceGroup(ctx, sub.ID)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return Summary{}, unavailable(err)
		}
		if g.TopTeamID == team.ID {
			subs = append(subs, g)
		}
	}
	whole, err := c.access(ctx, team, nil)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{Team: refOf(team), Settings: SettingsOf(team.Attributes), SubTeams: []SubTeam{},
		Can: map[string]bool{"read": true, "manage": whole.Manage, "manageSome": whole.Manage}}
	for _, sub := range subs {
		a, err := c.access(ctx, team, []identity.WorkspaceGroup{sub})
		if err != nil {
			return Summary{}, err
		}
		out.SubTeams = append(out.SubTeams, SubTeam{TeamRef: refOf(sub), CanManage: a.Manage})
		out.Can["manageSome"] = out.Can["manageSome"] || a.Manage
	}
	if out.Role, err = c.role(ctx, team, subs); err != nil {
		return Summary{}, err
	}
	return out, nil
}

// WorkTeam is a Team the caller has a workspace in.
type WorkTeam struct {
	TeamRef
	Role string `json:"role"`
}

// Capabilities is the capabilities' workspace field: the switch, the
// caller's workspaces and whether they see the club overview. A hint for
// the panel's menu; every request is decided again.
type Capabilities struct {
	Mode         Mode       `json:"mode"`
	Teams        []WorkTeam `json:"teams"`
	ClubOverview bool       `json:"clubOverview"`
}

// CapabilitiesFor never fails: Teams that cannot be read answer none, and
// err says so for the log.
func (s *Service) CapabilitiesFor(ctx context.Context, p authz.Principal) (Capabilities, error) {
	out := Capabilities{Mode: s.config.Mode, Teams: []WorkTeam{}}
	if out.Mode == "" {
		out.Mode = ModeOff
	}
	if !s.config.Enabled() {
		return out, nil
	}
	c := s.callerOf(p)
	if !c.person {
		return out, nil
	}
	out.ClubOverview = c.privRead
	teams, err := s.workTeams(ctx, c)
	out.Teams = teams
	return out, err
}

// workTeams are the open workspaces of the Teams the caller is in or
// leads (identity.TeamDelegation.PersonTeams), top Teams only, in path
// order.
func (s *Service) workTeams(ctx context.Context, c *caller) ([]WorkTeam, error) {
	teams, err := s.dir.PersonTeams(ctx, c.id)
	if err != nil {
		return []WorkTeam{}, unavailable(err)
	}
	out := []WorkTeam{}
	for _, t := range teams {
		if !topTeamPath(t.Path) || !s.config.Opens(t.Code) {
			continue
		}
		out = append(out, WorkTeam{TeamRef: TeamRef{ID: t.ID, Code: t.Code, Path: t.Path, DisplayName: t.DisplayName}, Role: teamRoleOf(t, teams)})
	}
	return out, nil
}

// SeriesInput is a series written: a nil field keeps the stored value (a
// new series takes the defaults). EndsOn "" clears the end.
type SeriesInput struct {
	Title           *string   `json:"title"`
	Weekday         *int      `json:"weekday"`
	StartTime       *string   `json:"startTime"`
	DurationMinutes *int      `json:"durationMinutes"`
	Location        *string   `json:"location"`
	OnlineURL       *string   `json:"onlineUrl"`
	StartsOn        *string   `json:"startsOn"`
	EndsOn          *string   `json:"endsOn"`
	LeadersIncluded *bool     `json:"leadersIncluded"`
	Scope           *[]string `json:"scope"`
}

// applyTo writes in over base and checks every field.
func (in SeriesInput) applyTo(base Series) (Series, error) {
	out := base
	if in.Title != nil {
		out.Title = cleanText(*in.Title, false)
	}
	if in.Weekday != nil {
		out.Weekday = *in.Weekday
	}
	if in.StartTime != nil {
		out.StartTime = strings.TrimSpace(*in.StartTime)
	}
	if in.DurationMinutes != nil {
		out.DurationMinutes = *in.DurationMinutes
	}
	if in.Location != nil {
		out.Location = cleanText(*in.Location, false)
	}
	if in.OnlineURL != nil {
		out.OnlineURL = strings.TrimSpace(*in.OnlineURL)
	}
	if in.StartsOn != nil {
		out.StartsOn = strings.TrimSpace(*in.StartsOn)
	}
	if in.EndsOn != nil {
		if end := strings.TrimSpace(*in.EndsOn); end == "" {
			out.EndsOn = nil
		} else {
			out.EndsOn = &end
		}
	}
	if in.LeadersIncluded != nil {
		out.LeadersIncluded = *in.LeadersIncluded
	}
	start, okStart := parseDay(out.StartsOn)
	_, okClock := parseClock(out.StartTime)
	switch {
	case !validTitle(out.Title):
		return Series{}, invalid("title")
	case out.Weekday < 1 || out.Weekday > 7:
		return Series{}, invalid("weekday")
	case !okClock:
		return Series{}, invalid("startTime")
	case !okStart:
		return Series{}, invalid("startsOn")
	case out.DurationMinutes < MinDuration || out.DurationMinutes > MaxDuration:
		return Series{}, invalid("durationMinutes")
	case utf8.RuneCountInString(out.Location) > MaxLocation:
		return Series{}, invalid("location")
	case !validOnlineURL(out.OnlineURL):
		return Series{}, invalid("onlineUrl")
	}
	if out.EndsOn != nil {
		end, ok := parseDay(*out.EndsOn)
		if !ok || end.Before(start) || end.Sub(start) > MaxSeriesDays*24*time.Hour {
			return Series{}, invalid("endsOn")
		}
	}
	return out, nil
}

// ListSeries lists the series of groupID the caller reads.
func (s *Service) ListSeries(ctx context.Context, p authz.Principal, groupID string, archived bool) ([]Series, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	all, err := s.store.ListSeries(ctx, uuid.MustParse(team.ID), archived)
	if err != nil {
		return nil, err
	}
	out := []Series{}
	for _, item := range all {
		a, err := s.recordAccess(ctx, c, team, item.Scope)
		if err != nil {
			return nil, err
		}
		if a.Read {
			out = append(out, item)
		}
	}
	return out, nil
}

// CreateSeries writes a new series for its scope's manager and makes its
// meetings of the next eight weeks.
func (s *Service) CreateSeries(ctx context.Context, p authz.Principal, groupID string, in SeriesInput) (Series, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return Series{}, err
	}
	var requested []string
	if in.Scope != nil {
		requested = *in.Scope
	}
	scope, err := s.scopeOf(ctx, team, requested)
	if err != nil {
		return Series{}, err
	}
	a, err := c.access(ctx, team, scope)
	if err != nil {
		return Series{}, err
	}
	if !a.Manage {
		return Series{}, ErrForbidden
	}
	now := s.now().UTC()
	base := Series{ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), LeadersIncluded: true, CreatedBy: &c.id, CreatedAt: now,
		StartsOn: dayOf(now).Format(time.DateOnly)}
	series, err := in.applyTo(base)
	if err != nil {
		return Series{}, err
	}
	series.Scope = ids(scope)
	created, err := s.store.CreateSeries(ctx, series)
	if err != nil {
		return Series{}, err
	}
	s.materialize(ctx, created, team)
	return created, nil
}

// UpdateSeries changes a series and its meetings to come that it made and
// nobody changed on their own (ADR 0096), in place: each keeps its
// id and its absence notices; a day the series no longer has is taken away
// and a new one made. What was held stays.
func (s *Service) UpdateSeries(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in SeriesInput) (Series, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return Series{}, err
	}
	current, err := s.store.GetSeries(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return Series{}, err
	}
	if current.ArchivedAt != nil {
		return Series{}, ErrNotFound
	}
	if err := s.mustManage(ctx, c, team, current.Scope); err != nil {
		return Series{}, err
	}
	next, err := in.applyTo(current)
	if err != nil {
		return Series{}, err
	}
	if in.Scope != nil {
		scope, err := s.scopeOf(ctx, team, *in.Scope)
		if err != nil {
			return Series{}, err
		}
		a, err := c.access(ctx, team, scope)
		if err != nil {
			return Series{}, err
		}
		if !a.Manage {
			return Series{}, ErrForbidden
		}
		next.Scope = ids(scope)
	}
	now := s.now().UTC()
	planned, err := s.plan(ctx, next, team, now)
	if err != nil {
		return Series{}, err
	}
	return s.store.UpdateSeries(ctx, next, planned, c.id, now)
}

// ArchiveSeries ends a series: it makes no meeting any more, and its
// meetings to come that nobody changed on their own are archived.
func (s *Service) ArchiveSeries(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) error {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return err
	}
	current, err := s.store.GetSeries(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return err
	}
	if current.ArchivedAt != nil {
		return ErrNotFound
	}
	if err := s.mustManage(ctx, c, team, current.Scope); err != nil {
		return err
	}
	return s.store.ArchiveSeries(ctx, current.TeamGroupID, id, c.id, s.now().UTC())
}

// mustManage refuses a caller who does not manage a stored record of
// scope: 404 when they do not read it either.
func (s *Service) mustManage(ctx context.Context, c *caller, team identity.WorkspaceGroup, scope []string) error {
	a, err := s.recordAccess(ctx, c, team, scope)
	if err != nil {
		return err
	}
	switch {
	case !a.Read:
		return ErrNotFound
	case !a.Manage:
		return ErrForbidden
	}
	return nil
}
