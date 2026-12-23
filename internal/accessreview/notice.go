package accessreview

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Notice is a mail of a review. Each goes once a review to each person.
type Notice string

const (
	// NoticeOpened, NoticeReminder and NoticeClosing go to the reviewers
	// with something left to answer; NoticeClosing to the backup ones too.
	NoticeOpened   Notice = "opened"
	NoticeReminder Notice = "reminder"
	// NoticeEscalated tells the backup reviewers what is still unanswered.
	NoticeEscalated Notice = "escalated"
	NoticeClosing   Notice = "closing"
	// NoticeSummary tells ADMIN and YK how a closed review ended.
	NoticeSummary Notice = "summary"
)

// Notices are every notice, in the order they go.
var Notices = []Notice{NoticeOpened, NoticeReminder, NoticeEscalated, NoticeClosing, NoticeSummary}

// morningHour is when the day's mails go, in Istanbul: a review opens and
// closes at midnight.
const morningHour = 9

// morning is at, or nine o'clock of its Istanbul day when at is earlier.
func morning(at time.Time) time.Time {
	local := at.In(istanbul)
	if local.Hour() >= morningHour {
		return at
	}
	y, m, d := local.Date()
	return time.Date(y, m, d, morningHour, 0, 0, 0, istanbul).UTC()
}

type dated struct {
	notice Notice
	at     time.Time
}

// calendar is when an open review's notices go: for a yearly one when it
// opened and 14, 7 and 3 days before its last day; for a manual one when it
// opened, halfway, at three quarters and on its last day.
func (r Review) calendar() []dated {
	out := []dated{{NoticeOpened, morning(*r.OpenedAt)}}
	if r.Kind == KindYearly {
		before := func(days int) time.Time {
			return morning(startOfDay(r.ClosesAt.In(istanbul).AddDate(0, 0, -days)))
		}
		return append(out, dated{NoticeReminder, before(14)}, dated{NoticeEscalated, before(7)}, dated{NoticeClosing, before(3)})
	}
	length := r.ClosesAt.Sub(r.OpensAt)
	return append(out, dated{NoticeReminder, morning(r.OpensAt.Add(length / 2))}, dated{NoticeEscalated, morning(r.OpensAt.Add(length * 3 / 4))},
		dated{NoticeClosing, morning(startOfDay(r.ClosesAt))})
}

// noticeAt is the notice due at now; empty when none is. Of several the
// later one goes alone, and one whose day had passed when the review opened
// does not go.
func (r Review) noticeAt(now time.Time) Notice {
	var due Notice
	calendar := r.calendar()
	for _, d := range calendar {
		if !now.Before(d.at) && (d.notice == NoticeOpened || d.at.After(calendar[0].at)) {
			due = d.notice
		}
	}
	if slices.Index(Notices, due) <= slices.Index(Notices, r.LastNotice) {
		return ""
	}
	return due
}

// Mail is a row of access_review_mails: who is told what. Content are counts
// and Teams' names; nobody is named.
type Mail struct {
	ID       uuid.UUID
	ReviewID uuid.UUID
	Notice   Notice
	Person   uuid.UUID
	Content  mail.AccessReviewCounts
	// DueAt is when it may go first.
	DueAt     time.Time
	Attempts  int
	ClaimedAt time.Time
	// ClosesAt and Open are the review's when it was claimed.
	ClosesAt time.Time
	Open     bool
}

// tells reports whether review's people are told anything: only of one whose
// answers count, while the mode is apply.
func (s *Service) tells(review Review) bool {
	return s.config.Mode == ModeApply && !review.DryRun && s.config.Mail != nil && s.config.Mail.AccessReviewConfigured()
}

// staff are the reviewers of a review's items, read from Keycloak once for a
// notice.
type staff struct {
	s      *Service
	groups map[string]identity.Group
	found  map[string][]uuid.UUID
}

func (s *Service) staff(ctx context.Context) (*staff, error) {
	groups, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	out := &staff{s: s, groups: make(map[string]identity.Group, len(groups)), found: map[string][]uuid.UUID{}}
	for _, g := range groups {
		out.groups[g.Path] = g
	}
	return out, nil
}

// in are the people directly in the Group at path who can sign in; with
// under, those of every Group below it too. A Group that is not there has
// none.
func (t *staff) in(ctx context.Context, path string, under bool) ([]uuid.UUID, error) {
	if people, ok := t.found[path]; ok {
		return people, nil
	}
	people := []uuid.UUID{}
	for at, g := range t.groups {
		if at != path && !(under && strings.HasPrefix(at, path+"/")) {
			continue
		}
		members, err := t.s.config.Directory.Members(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			if m.Enabled && m.ID != uuid.Nil && m.ID != user.DeletedSubject && !m.IsServiceAccount() && !slices.Contains(people, m.ID) {
				people = append(people, m.ID)
			}
		}
	}
	t.found[path] = people
	return people, nil
}

// root are the people of the Privileged roots named label.
func (t *staff) root(ctx context.Context, label string) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, path := range t.s.config.Rules.roots(label) {
		people, err := t.in(ctx, path, true)
		if err != nil {
			return nil, err
		}
		out = append(out, people...)
	}
	return out, nil
}

// levels are who answers for item, the nearest first: a Team's Leaders, then
// those of the Teams above it, then YK. Leaders answer nothing while the
// delegation is off.
func (t *staff) levels(ctx context.Context, item Item) ([][]uuid.UUID, error) {
	var out [][]uuid.UUID
	add := func(people []uuid.UUID, err error) error {
		out = append(out, people)
		return err
	}
	switch item.Scope {
	case ScopeTeamMember:
		if t.s.config.Teams.On() {
			for _, team := range t.s.config.Rules.teamsAbove(item.GroupPath) {
				var leaders []uuid.UUID
				for _, name := range t.s.config.Rules.LeaderSubgroups {
					people, err := t.in(ctx, team+"/"+name, false)
					if err != nil {
						return nil, err
					}
					leaders = append(leaders, people...)
				}
				out = append(out, leaders)
			}
		}
		return out, add(t.root(ctx, boardLabel))
	case ScopeAdmin:
		// ADMIN's only member is answered for by YK.
		admins, err := t.root(ctx, adminLabel)
		if err != nil || len(without(admins, item.UserID)) > 0 {
			return [][]uuid.UUID{admins}, err
		}
		return out, add(t.root(ctx, boardLabel))
	}
	if err := add(t.root(ctx, boardLabel)); err != nil {
		return nil, err
	}
	return out, add(t.root(ctx, adminLabel))
}

// of are the first and the backup reviewers of item, its own person left
// out: the nearest level with anyone in it, and the next one above. The last
// level is its own backup; ADMIN's items have none.
func (t *staff) of(ctx context.Context, item Item) (first, backup []uuid.UUID, err error) {
	levels, err := t.levels(ctx, item)
	if err != nil {
		return nil, nil, err
	}
	for _, level := range levels {
		others := without(level, item.UserID)
		if len(others) == 0 {
			continue
		}
		if first != nil {
			return first, others, nil
		}
		first = others
	}
	if item.Scope == ScopeAdmin {
		return first, nil, nil
	}
	return first, first, nil
}

func without(people []uuid.UUID, person uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, id := range people {
		if id != person {
			out = append(out, id)
		}
	}
	return out
}

// notify queues a due notice of an open review for whoever still has
// something to answer; nobody hears of their own item.
func (s *Service) notify(ctx context.Context, review Review, notice Notice) error {
	items, err := s.config.Store.Items(ctx, review.ID, itemQuery{state: StateUndecided})
	if err != nil {
		return err
	}
	team, err := s.staff(ctx)
	if err != nil {
		return err
	}
	waiting := map[uuid.UUID][]SummaryTarget{}
	names := map[string]string{}
	for _, item := range items {
		first, backup, err := team.of(ctx, item)
		if err != nil {
			return err
		}
		told := map[uuid.UUID]bool{}
		if notice != NoticeEscalated {
			for _, person := range first {
				told[person] = true
			}
		}
		if notice == NoticeEscalated || notice == NoticeClosing {
			for _, person := range backup {
				told[person] = true
			}
		}
		for person := range told {
			waiting[person] = append(waiting[person], SummaryTarget{TargetCounts: TargetCounts{Target: item.Target, Counts: Counts{Undecided: 1}}})
		}
	}
	mails := make([]Mail, 0, len(waiting))
	for person, targets := range waiting {
		content := mail.AccessReviewCounts{}
		lines := s.lines(ctx, names, targets, &content)
		if notice == NoticeEscalated {
			content.Items = lines
		}
		mails = append(mails, Mail{ID: uuid.New(), ReviewID: review.ID, Notice: notice, Person: person, Content: content, DueAt: s.now()})
	}
	queued, planned, err := s.config.Store.Notify(ctx, review.ID, notice, mails, s.now())
	if err == nil && planned {
		s.logf("access reviews: review=%s notice=%s mails=%d", review.ID, notice, queued)
	}
	return err
}

// scopeLabels are how a mail names what is outside the Teams.
var scopeLabels = map[Scope]string{
	ScopeRoleGroup:     "Rol grupları",
	ScopeAppAssignment: "Uygulama atamaları",
	ScopeAdmin:         "ADMIN",
}

// lines adds targets up to a line a Team and a line for each other scope, in
// the order they come, and their sum into total. TeamCount is 0 unless every
// one is a Team's. names keeps the Teams' names between calls.
func (s *Service) lines(ctx context.Context, names map[string]string, targets []SummaryTarget, total *mail.AccessReviewCounts) []mail.AccessReviewLine {
	out := []mail.AccessReviewLine{}
	at := map[string]int{}
	teams, other := 0, false
	for _, t := range targets {
		key := string(t.Scope)
		if t.Scope == ScopeTeamMember {
			key = t.GroupID.String()
		}
		i, ok := at[key]
		if !ok {
			name := scopeLabels[t.Scope]
			if t.Scope == ScopeTeamMember {
				if name = names[key]; name == "" {
					name = s.teamName(ctx, t.Target)
					names[key] = name
				}
				teams++
			}
			other = other || t.Scope != ScopeTeamMember
			i = len(out)
			at[key] = i
			out = append(out, mail.AccessReviewLine{Name: name})
		}
		out[i].Kept += t.Keep
		out[i].Removed += t.Removed
		out[i].Pending += t.Undecided
		out[i].NotApplied += t.notApplied()
		out[i].PendingTwice = out[i].PendingTwice || t.UndecidedTwice
		total.Kept += t.Keep
		total.Removed += t.Removed
		total.Pending += t.Undecided
		total.NotApplied += t.notApplied()
	}
	total.Teams = teams
	if other {
		total.Teams = 0
	}
	return out
}

// teamName is how a mail names a Team: its code below its area and its
// Turkish name, "WEBLAB/AI · Yapay Zekâ".
func (s *Service) teamName(ctx context.Context, t Target) string {
	top := t.GroupPath
	if teams := s.config.Rules.teamsAbove(t.GroupPath); len(teams) > 0 {
		top = teams[len(teams)-1]
	}
	code := t.GroupPath[strings.LastIndex(top, "/")+1:]
	g, err := s.config.Directory.GetGroup(ctx, t.GroupID.String())
	if err != nil {
		return code
	}
	if turkish := strings.TrimSpace(g.Attributes["display_name_tr"]); turkish != "" && turkish != g.Name {
		return code + " · " + turkish
	}
	return code
}

// summaryMails tell ADMIN and YK how a review that closes now ended, in the
// morning. Each reads their own item as unanswered, as in the panel.
func (s *Service) summaryMails(ctx context.Context, review Review, before func(Target) bool) ([]Mail, error) {
	team, err := s.staff(ctx)
	if err != nil {
		return nil, err
	}
	var people []uuid.UUID
	for _, label := range []string{adminLabel, boardLabel} {
		found, err := team.root(ctx, label)
		if err != nil {
			return nil, err
		}
		for _, person := range found {
			if !slices.Contains(people, person) {
				people = append(people, person)
			}
		}
	}
	if len(people) == 0 {
		return nil, errNoAdmins
	}
	names, due := map[string]string{}, morning(s.now())
	out := make([]Mail, len(people))
	for i, person := range people {
		counts, err := s.config.Store.Progress(ctx, review.ID, person, nil)
		if err != nil {
			return nil, err
		}
		targets := summarize(counts, before).Targets
		content := mail.AccessReviewCounts{}
		content.Items = s.lines(ctx, names, targets, &content)
		// Here it is the review's Teams, whatever else it had.
		content.Teams = 0
		for _, t := range targets {
			if t.Scope == ScopeTeamMember {
				content.Teams++
			}
		}
		out[i] = Mail{ID: uuid.New(), ReviewID: review.ID, Notice: NoticeSummary, Person: person, Content: content, DueAt: due}
	}
	return out, nil
}

// summarize is what stays of counts; before says which targets had
// unanswered items in the review before too.
func summarize(counts []targetProgress, before func(Target) bool) Summary {
	out := Summary{Targets: make([]SummaryTarget, 0, len(counts))}
	for _, c := range counts {
		out.Targets = append(out.Targets, SummaryTarget{TargetCounts: c.TargetCounts, UndecidedTwice: c.Undecided > 0 && before(c.Target)})
	}
	return out
}

// before is which targets had unanswered items in the last review before
// this one that asked about them, trials aside.
func (s *Service) before(ctx context.Context, review Review) (func(Target) bool, error) {
	reviews, err := s.config.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	key := func(t Target) string {
		if t.GroupID != nil {
			return t.GroupID.String()
		}
		return t.ClientID
	}
	asked := map[Scope]map[string]bool{}
	// The newest come first.
	for _, r := range reviews {
		if r.ID == review.ID || r.DryRun || r.Summary == nil || r.ClosesAt.After(review.ClosesAt) {
			continue
		}
		for _, scope := range r.Scopes {
			if asked[scope] != nil {
				continue
			}
			asked[scope] = map[string]bool{}
			for _, t := range r.Summary.Targets {
				if t.Scope == scope && t.Undecided > 0 {
					asked[scope][key(t.Target)] = true
				}
			}
		}
	}
	return func(t Target) bool { return asked[t.Scope][key(t)] }, nil
}
