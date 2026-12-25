// Package dashboard answers the admin panel's summary in one request: the
// counts and per-day figures the panel used to compute by reading every
// Event and then each Event's Tickets (docs/dashboard-summary.md).
//
// It decides nothing about permissions itself. Which Events a caller's
// summary covers is the Ticket read decision core already makes for an
// Event's applicant list (authz TypeTicket, Read, by Owner team), and the
// Members section is the User read decision of the user list (authz
// TypeUser, Read).
package dashboard

import (
	"context"
	"log"
	"slices"
	"sort"
	"time"
	// The summary counts days in the club's time zone whatever the host's
	// zone database holds.
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
)

const (
	// TimeZone is the zone the summary's days and months are counted in:
	// the club's.
	TimeZone = "Europe/Istanbul"
	// DailyDays is how many days the applications per day cover, today
	// included.
	DailyDays = 30
	// EventDailyDays is how many days an Event's own applications per day
	// cover, today included.
	EventDailyDays = 14
	// RecentEventDays is how long after it ended an Event stays in
	// EventStats.
	RecentEventDays = 30
	// EventMonths is how many months Events.ByMonth covers, this one
	// included.
	EventMonths = 6
)

// Summary is the answer of GET /v1/dashboard/summary.
type Summary struct {
	GeneratedAt time.Time `json:"generatedAt"`
	// TimeZone is the zone the days and months below are counted in.
	TimeZone string `json:"timeZone"`
	// OwnerTeams are the Owner teams whose Events the summary covers.
	OwnerTeams   []string     `json:"ownerTeams"`
	Events       EventCounts  `json:"events"`
	Applications Applications `json:"applications"`
	// EventStats are the covered Events that are running, still to come,
	// or ended within RecentEventDays, by start date.
	EventStats []EventStat `json:"eventStats"`
	// Members is nil for a caller who may not read people.
	Members *Members `json:"members"`
	// MembersUnavailable is true when the caller may read people but the
	// directory could not be read; the rest of the summary still stands.
	MembersUnavailable bool `json:"membersUnavailable,omitempty"`
	// Home is the panel's home page: left out when core has no HomeStore
	// (development) and for a product's service account.
	Home *Home `json:"home,omitempty"`
	// HomeUnavailable is true when Home could not be read; it is left out
	// and the rest of the summary stands.
	HomeUnavailable bool `json:"homeUnavailable,omitempty"`
}

// EventCounts count the current (not archived) Events the summary covers.
type EventCounts struct {
	Total int `json:"total"`
	// Upcoming have not started yet.
	Upcoming int `json:"upcoming"`
	// Live are running now.
	Live int `json:"live"`
	// ByMonth counts them by the month they start in, EventMonths months
	// up to this one, oldest first.
	ByMonth []MonthCount `json:"byMonth"`
}

// Applications count the Tickets of every Event the summary covers.
type Applications struct {
	Total     int `json:"total"`
	Members   int `json:"members"`
	Guests    int `json:"guests"`
	CheckedIn int `json:"checkedIn"`
	// Daily counts them by the day they came in, DailyDays days up to
	// today, oldest first.
	Daily []DayCount `json:"daily"`
}

type DayCount struct {
	// Date is the day in TimeZone, YYYY-MM-DD.
	Date  string `json:"date"`
	Count int    `json:"count"`
}

type MonthCount struct {
	// Month is the month in TimeZone, YYYY-MM.
	Month string `json:"month"`
	Count int    `json:"count"`
}

// EventStat is one Event with its applications.
type EventStat struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	OwnerTeam string     `json:"ownerTeam"`
	Location  string     `json:"location"`
	StartDate *time.Time `json:"startDate,omitempty"`
	EndDate   *time.Time `json:"endDate,omitempty"`
	// Active is derived (ADR 0066): published and not ended at the
	// summary's time. Status is the Event's stored status.
	Active        bool         `json:"active"`
	Status        event.Status `json:"status"`
	Live          bool         `json:"live"`
	Capacity      int          `json:"capacity"`
	CoverImageURL string       `json:"coverImageUrl,omitempty"`
	// HasApplicationForm is false when the Event links no form, main or
	// extra.
	HasApplicationForm bool `json:"hasApplicationForm"`
	HasCoverImage      bool `json:"hasCoverImage"`
	Applications       int  `json:"applications"`
	Members            int  `json:"members"`
	Guests             int  `json:"guests"`
	CheckedIn          int  `json:"checkedIn"`
	// DailyApplications are the Event's applications per day,
	// EventDailyDays days up to today, oldest first.
	DailyApplications []int `json:"dailyApplications"`
}

// EventLister reads the current (not archived) Events in every status:
// event.Store.
type EventLister interface {
	ListIncludingDrafts(ctx context.Context, ownerTeam string) ([]event.Event, error)
}

type Service interface {
	Summary(ctx context.Context, p authz.Principal) (Summary, error)
	// EventStats answers GET /v1/dashboard/event-stats: every covered
	// Event with its applications, with no date limit.
	EventStats(ctx context.Context, p authz.Principal) (EventStatsAnswer, error)
}

type Options struct {
	Events EventLister
	Store  Store
	// Home reads what Summary.Home is made of; nil leaves Home out.
	Home HomeStore
	// Seasons lists the seasons for Home's season; nil leaves it out.
	Seasons SeasonLister
	Authz   authz.Authorizer
	// Directory reads the Members tree. Nil leaves the Members section
	// out (null) for everyone.
	Directory GroupDirectory
	// MembersTTL is how long one read of the Members tree is used before a
	// new one starts. Zero is DefaultMembersTTL.
	MembersTTL time.Duration
	// MembersReadTimeout bounds one read of the tree. Zero is
	// DefaultMembersReadTimeout.
	MembersReadTimeout time.Duration
	// MembersFailureTTL is how long a failed read is kept. Zero is
	// DefaultMembersFailureTTL.
	MembersFailureTTL time.Duration
	// ClubMembership and TeamMembers read Members.YearMembers and the
	// membership year to set; both nil, while CLUB_MEMBERSHIP is off, leaves
	// them out.
	ClubMembership ClubMembership
	TeamMembers    TeamMembers
	// Logf writes the line logged when a read of the tree or Home fails; nil is
	// log.Printf.
	Logf func(format string, args ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

type service struct {
	events    EventLister
	store     Store
	homeStore HomeStore
	seasons   SeasonLister
	authz     authz.Authorizer
	members   *memberCache
	clubDues  ClubMembership
	teams     TeamMembers
	logf      func(format string, args ...any)
	now       func() time.Time
	loc       *time.Location
}

func NewService(o Options) (Service, error) {
	loc, err := time.LoadLocation(TimeZone)
	if err != nil {
		return nil, err
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	logf := o.Logf
	if logf == nil {
		logf = log.Printf
	}
	s := &service{events: o.Events, store: o.Store, homeStore: o.Home, seasons: o.Seasons, authz: o.Authz, now: now, loc: loc, logf: logf}
	if o.ClubMembership != nil && o.TeamMembers != nil {
		s.clubDues, s.teams = o.ClubMembership, o.TeamMembers
	}
	if o.Directory != nil {
		s.members = &memberCache{
			dir:         o.Directory,
			ttl:         orDefault(o.MembersTTL, DefaultMembersTTL),
			readTimeout: orDefault(o.MembersReadTimeout, DefaultMembersReadTimeout),
			failureTTL:  orDefault(o.MembersFailureTTL, DefaultMembersFailureTTL),
			now:         now,
			logf:        logf,
		}
	}
	return s, nil
}

func (s *service) Summary(ctx context.Context, p authz.Principal) (Summary, error) {
	now := s.now()
	all, err := s.events.ListIncludingDrafts(ctx, "")
	if err != nil {
		return Summary{}, err
	}
	covered := s.covered(p, all)
	ids := make([]uuid.UUID, len(covered))
	teams := make([]string, 0)
	for i, e := range covered {
		ids[i] = e.ID
		if e.OwnerTeam != "" && !slices.Contains(teams, e.OwnerTeam) {
			teams = append(teams, e.OwnerTeam)
		}
	}
	sort.Strings(teams)

	counts := map[uuid.UUID]TicketCounts{}
	daily := map[uuid.UUID]map[string]int{}
	today := startOfDay(now, s.loc)
	days := dayKeys(today, DailyDays)
	if len(ids) > 0 {
		if counts, err = s.store.TicketCounts(ctx, ids); err != nil {
			return Summary{}, err
		}
		since := today.AddDate(0, 0, -(DailyDays - 1))
		// Home's charts reach back a year: one read serves both.
		if s.homeStore != nil {
			since = seriesStart(today)
		}
		if daily, err = s.store.DailyApplications(ctx, ids, since, s.loc); err != nil {
			return Summary{}, err
		}
	}

	out := Summary{
		GeneratedAt: now.UTC(),
		TimeZone:    TimeZone,
		OwnerTeams:  teams,
		Events:      s.eventCounts(covered, now),
		Applications: Applications{
			Daily: make([]DayCount, len(days)),
		},
		EventStats: make([]EventStat, 0),
	}
	for i, day := range days {
		out.Applications.Daily[i].Date = day
		for _, byDay := range daily {
			out.Applications.Daily[i].Count += byDay[day]
		}
	}
	for _, c := range counts {
		out.Applications.Total += c.Applications
		out.Applications.Members += c.Members
		out.Applications.Guests += c.Guests
		out.Applications.CheckedIn += c.CheckedIn
	}
	eventDays := days[len(days)-EventDailyDays:]
	recent := now.Add(-RecentEventDays * 24 * time.Hour)
	for _, e := range covered {
		_, end, dated := span(e)
		if !dated || end.Before(recent) {
			continue
		}
		out.EventStats = append(out.EventStats, eventStat(e, now, counts[e.ID], daily[e.ID], eventDays))
	}
	sortEventStats(out.EventStats)

	years := s.clubYears(ctx, p)
	// The Members section is for people: a product's service account gets
	// none, whatever roles it holds.
	var registered []time.Time
	if s.members != nil && p.Product == "" && s.authz.Allow(p, authz.Resource{Type: authz.TypeUser}, authz.Read) {
		allTeams := s.authz.Allow(p, authz.Resource{Type: authz.TypeUser}, authz.ReadFull)
		members, joined, err := s.memberSummary(ctx, now, allTeams)
		if err != nil {
			out.MembersUnavailable = true
		} else {
			members.YearMembers = s.yearMembers(ctx, years)
			out.Members = &members
			registered = joined
		}
	}
	// Home is a part, as Members is: when it cannot be read the rest of the
	// summary stands, and the panel falls back on it.
	if s.homeStore != nil && p.Product == "" {
		home, err := s.home(ctx, p, now, all, covered, daily, out.Members, registered, years)
		if err != nil {
			s.logf(`{"event":"dashboard_home","outcome":"unavailable","error":%q}`, err.Error())
			out.HomeUnavailable = true
		} else {
			out.Home = home
		}
	}
	return out, nil
}

// eventStat is e's row at now, shared by Summary and EventStats: c counts
// its Tickets, daily its applications by day ("2006-01-02") and days are
// the days DailyApplications covers, oldest first.
func eventStat(e event.Event, now time.Time, c TicketCounts, daily map[string]int, days []string) EventStat {
	start, end, dated := span(e)
	stat := EventStat{
		ID: e.ID, Name: e.Name, OwnerTeam: e.OwnerTeam, Location: e.Location,
		StartDate: e.StartDate, EndDate: e.EndDate, Active: e.ActiveAt(now), Status: e.Status,
		Live:     dated && e.Status == event.StatusPublished && !start.After(now) && !now.After(end),
		Capacity: e.Capacity, CoverImageURL: e.Resource().CoverImageURL,
		HasApplicationForm: e.FormURL != "" || len(e.ExtraFormURLs) > 0,
		HasCoverImage:      e.CoverImageID != nil || e.CoverImageURL != "",
		Applications:       c.Applications, Members: c.Members, Guests: c.Guests, CheckedIn: c.CheckedIn,
		DailyApplications: make([]int, len(days)),
	}
	for i, day := range days {
		stat.DailyApplications[i] = daily[day]
	}
	return stat
}

// sortEventStats orders stats by start date; Events without one come last,
// by name.
func sortEventStats(stats []EventStat) {
	sort.SliceStable(stats, func(i, j int) bool {
		a, b := &stats[i], &stats[j]
		switch {
		case a.StartDate != nil && b.StartDate != nil:
			return a.StartDate.Before(*b.StartDate)
		case a.StartDate != nil || b.StartDate != nil:
			return a.StartDate != nil
		default:
			return a.Name < b.Name
		}
	})
}

// covered are the Events whose applications p may read: the decision of
// GET /v1/events/{id}/tickets, taken per Event (its Co-organizers are its
// own, docs/co-organizers.md), and of a draft only the ones p may see
// (event.VisibleTo, ADR 0066).
func (s *service) covered(p authz.Principal, events []event.Event) []event.Event {
	out := make([]event.Event, 0, len(events))
	now := time.Now()
	for _, e := range events {
		if s.authz.Allow(p, event.AuthzResource(e, authz.TypeTicket, now), authz.Read) && event.VisibleTo(s.authz, &p, e) {
			out = append(out, e)
		}
	}
	return out
}

// eventCounts counts every covered Event in total and by month; upcoming
// and live only the published ones: a draft is not to come and a cancelled
// Event will not run (PR #231 review B3). eventStats lists them with their
// status.
func (s *service) eventCounts(events []event.Event, now time.Time) EventCounts {
	out := EventCounts{Total: len(events), ByMonth: make([]MonthCount, EventMonths)}
	this := time.Date(now.In(s.loc).Year(), now.In(s.loc).Month(), 1, 0, 0, 0, 0, s.loc)
	index := make(map[string]int, EventMonths)
	for i := range EventMonths {
		month := this.AddDate(0, i-(EventMonths-1), 0).Format("2006-01")
		out.ByMonth[i].Month = month
		index[month] = i
	}
	for _, e := range events {
		start, end, dated := span(e)
		if !dated {
			continue
		}
		switch {
		case e.Status != event.StatusPublished:
		case start.After(now):
			out.Upcoming++
		case !now.After(end):
			out.Live++
		}
		if i, ok := index[start.In(s.loc).Format("2006-01")]; ok {
			out.ByMonth[i].Count++
		}
	}
	return out
}

// span is when the Event runs: from its start to its end, the one its
// derived active uses (Event.EndsAt, ADR 0066: the end date, else 24 hours
// after the start). dated is false without a start.
func span(e event.Event) (start, end time.Time, dated bool) {
	if e.StartDate == nil {
		return time.Time{}, time.Time{}, false
	}
	return *e.StartDate, *e.EndsAt(), true
}

func orDefault(d, fallback time.Duration) time.Duration {
	if d <= 0 {
		return fallback
	}
	return d
}

func startOfDay(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}

// dayKeys are the n days up to and including today, oldest first.
func dayKeys(today time.Time, n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = today.AddDate(0, 0, i-(n-1)).Format(time.DateOnly)
	}
	return out
}
