package accessreview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/season"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	// CheckInterval is how often the job looks for work.
	CheckInterval = time.Hour
	// compareEvery is how often an open review's items are compared with
	// Keycloak: a look a day.
	compareEvery = 23 * time.Hour
	// RetryAfter is how soon the job looks again after a look that failed or
	// found another replica at work, so that a review started or closed by
	// hand does not wait an hour. It doubles up to the interval.
	RetryAfter = time.Minute
	runTimeout = 15 * time.Minute
)

// ErrLocked: another replica's job holds the lock.
var ErrLocked = errors.New("accessreview: another run holds the lock")

// Wake has the job look now, rather than at its next hour.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Maintain runs the job at start, every interval, when it is woken and
// sooner after a look that did not go through, until ctx is cancelled;
// nothing while the mode is off.
func (s *Service) Maintain(ctx context.Context, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	if !s.On() {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		retry := s.config.RetryAfter
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-timer.C:
			}
			runCtx, cancel := context.WithTimeout(ctx, runTimeout)
			err := s.Run(runCtx)
			cancel()
			if err != nil && !errors.Is(err, ErrLocked) && ctx.Err() == nil {
				s.count(func() { s.failures++ })
				s.logf("access reviews: run: %s", errorCode(err))
			}
			s.Refresh(ctx)
			if err == nil {
				retry = s.config.RetryAfter
				timer.Reset(interval)
				continue
			}
			timer.Reset(min(retry, interval))
			retry = min(2*retry, interval)
		}
	}()
	return done
}

func (s *Service) count(update func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update()
}

// Run does what is due, once: starts the season's review, opens the one
// whose first day has come, compares an open one with Keycloak, queues a
// notice whose day it is, stops the answers after the last moment, carries
// them out and closes the review. Every step is written whole or not at all
// and looks at the row again as it writes, so a run that failed or was cut
// short is taken up by the next.
func (s *Service) Run(ctx context.Context) error {
	if !s.On() {
		return nil
	}
	release, locked, err := s.config.Store.Lock(ctx)
	if err != nil {
		return err
	}
	if !locked {
		return ErrLocked
	}
	defer release()

	review, err := s.config.Store.Running(ctx)
	if errors.Is(err, ErrNotFound) {
		started, serr := s.startYearly(ctx)
		if serr != nil || !started {
			return serr
		}
		review, err = s.config.Store.Running(ctx)
	}
	if err != nil {
		return err
	}
	now := s.now()
	if review.Status == StatusOpening {
		if now.After(review.ClosesAt) {
			// Keycloak could not be read in all that time, or core was down.
			s.logf("access reviews: WARN review=%s closes without ever having opened", review.ID)
			_, err := s.config.Store.Close(ctx, review.ID, StatusOpening, nil, nil, now)
			return err
		}
		if now.Before(review.OpensAt) {
			return nil
		}
		return s.open(ctx, review)
	}
	if review.StatusAt(now) == StatusClosing {
		return s.close(ctx, review)
	}
	var notice Notice
	if s.tells(review) {
		notice = review.noticeAt(now)
	}
	if notice != "" || review.CheckedAt == nil || now.Sub(*review.CheckedAt) >= compareEvery {
		if err := s.compare(ctx, review); err != nil {
			return err
		}
	}
	if notice != "" {
		return s.notify(ctx, review, notice)
	}
	return nil
}

// startYearly starts the active season's review from its first day on. One
// season has one; one that closed without having opened does not count. A
// season whose end is less than MinDays away has none.
func (s *Service) startYearly(ctx context.Context) (bool, error) {
	seasons, err := s.config.Seasons.List(ctx, true)
	if err != nil {
		return false, err
	}
	var found []season.Season
	for _, item := range seasons {
		if item.Active && item.ArchivedAt == nil && item.EndDate != nil {
			found = append(found, item)
		}
	}
	now := s.now()
	if len(found) != 1 {
		s.warnOnce("season", fmt.Sprintf("%d active seasons with an end, not one: no yearly review opens", len(found)))
		return false, nil
	}
	opens, closes := yearlyWindow(*found[0].EndDate)
	if now.Before(opens) || now.After(closes) {
		s.warnOnce("season", "")
		return false, nil
	}
	reviews, err := s.config.Store.List(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range reviews {
		if r.SeasonID != nil && *r.SeasonID == found[0].ID && r.OpenedAt != nil {
			return false, nil
		}
	}
	if days(now, closes) < MinDays {
		s.warnOnce("season", fmt.Sprintf("the season ends in less than %d days: its review does not open", MinDays))
		return false, nil
	}
	review := Review{
		ID: uuid.New(), Kind: KindYearly, SeasonID: &found[0].ID, Scopes: Scopes(), DryRun: s.config.Mode != ModeApply,
		OpensAt: opens, ClosesAt: closes, CreatedAt: now,
	}
	created, err := s.config.Store.Create(ctx, review)
	if created {
		s.logf("access reviews: review=%s started kind=yearly dry_run=%t closes=%s", review.ID, review.DryRun, closes.Format(time.RFC3339))
	}
	return created, err
}

// warnOnce logs a standing condition of topic when it changes, not at every
// look and every request; an empty message says it is over.
func (s *Service) warnOnce(topic, message string) {
	s.mu.Lock()
	repeated := s.warned[topic] == message
	s.warned[topic] = message
	s.mu.Unlock()
	if !repeated && message != "" {
		s.logf("access reviews: WARN %s", message)
	}
}

// open writes the items of a review whose first day has come. Everything is
// read first: a Group or a role that cannot be read leaves the review
// opening, with nothing written, for the next look. An app Keycloak has no
// client of has no assignment to review: the review opens without it and
// names it.
func (s *Service) open(ctx context.Context, review Review) error {
	groups, err := s.groups(ctx)
	if err != nil {
		return err
	}
	var items []Item
	add := func(target Target, role string, person identity.Person) {
		if person.ID == uuid.Nil || person.ID == user.DeletedSubject || person.IsServiceAccount() {
			return
		}
		items = append(items, Item{Target: target, Role: role, UserID: person.ID})
	}
	for _, g := range groups {
		scope, ok := s.config.Rules.ScopeOf(g.Path)
		if !ok || !slices.Contains(review.Scopes, scope) {
			continue
		}
		id, err := uuid.Parse(g.ID)
		if err != nil {
			return fmt.Errorf("access reviews: a group's id: %w", err)
		}
		members, err := s.config.Directory.Members(ctx, g.ID)
		if err != nil {
			return err
		}
		for _, person := range members {
			add(Target{Scope: scope, GroupID: &id, GroupPath: g.Path}, "", person)
		}
	}
	missing := []string{}
	if slices.Contains(review.Scopes, ScopeAppAssignment) {
		for _, app := range s.config.Apps {
			roles, err := s.rolePeople(ctx, app.Client, app.Roles)
			if errors.Is(err, identity.ErrNoClient) {
				missing = append(missing, app.Client)
				continue
			}
			if err != nil {
				return err
			}
			for _, role := range app.Roles {
				for _, person := range roles[role] {
					add(Target{Scope: ScopeAppAssignment, ClientID: app.Client}, role, person)
				}
			}
		}
	}
	written, opened, err := s.config.Store.Open(ctx, review.ID, items, missing, s.now())
	if err == nil && opened {
		// Its first notice may be due already.
		s.Wake()
		s.logf("access reviews: review=%s opened items=%d groups=%d missing_apps=%d dry_run=%t", review.ID, written, len(groups), len(missing), review.DryRun)
	}
	return err
}

// groups is every Group of Keycloak, or an error when a branch may be
// missing.
func (s *Service) groups(ctx context.Context) ([]identity.Group, error) {
	if complete, ok := s.config.Directory.(interface {
		ListGroupsComplete(ctx context.Context) ([]identity.Group, error)
	}); ok {
		return complete.ListGroupsComplete(ctx)
	}
	return s.config.Directory.ListGroups(ctx)
}

// rolePeople are the people clientID's roles are given to themselves, by
// role, or an error when one of them could not be read; identity.ErrNoClient
// when Keycloak has no such client.
func (s *Service) rolePeople(ctx context.Context, clientID string, roles []string) (map[string][]identity.Person, error) {
	if complete, ok := s.config.Directory.(interface {
		ClientRolePeople(ctx context.Context, clientID string, roles []string) (map[string][]identity.Person, error)
	}); ok {
		people, err := complete.ClientRolePeople(ctx, clientID, roles)
		topic := "app " + clientID
		switch {
		case err == nil:
			s.warnOnce(topic, "")
		case errors.Is(err, identity.ErrNoClient):
			s.warnOnce(topic, fmt.Sprintf("app=%s: Keycloak has no such client, so nobody's roles in it are reviewed", clientID))
		case errors.Is(err, identity.ErrIncompleteRoles):
			s.warnOnce(topic, fmt.Sprintf("app=%s: Keycloak did not show its client or a role's people", clientID))
		}
		return people, err
	}
	out := map[string][]identity.Person{}
	for _, role := range roles {
		_, people, err := s.config.Directory.ClientRoleMappings(ctx, clientID, role)
		if err != nil {
			return nil, err
		}
		out[role] = people
	}
	return out, nil
}

// presence is who Keycloak has in a set of items' Groups and roles.
type presence struct {
	groups map[uuid.UUID]map[uuid.UUID]bool
	roles  map[identity.ClientRole]map[uuid.UUID]bool
	people map[uuid.UUID]identity.Person
	// absent are the clients Keycloak has no more.
	absent []string
}

// lacks reports whether item's Group or role was read without its person.
func (p presence) lacks(item Item) bool {
	if item.GroupID != nil {
		members, read := p.groups[*item.GroupID]
		return read && !members[item.UserID]
	}
	holders, read := p.roles[identity.ClientRole{ClientID: item.ClientID, Role: item.Role}]
	return read && !holders[item.UserID]
}

// read reads the Groups and the roles of items that are not gone. A Group
// Keycloak does not have is left unread, for the caller to judge, and so are
// the roles of a client it does not show. A client it has no more holds
// nobody.
func (s *Service) read(ctx context.Context, items []Item) (presence, error) {
	p := presence{groups: map[uuid.UUID]map[uuid.UUID]bool{}, roles: map[identity.ClientRole]map[uuid.UUID]bool{}, people: map[uuid.UUID]identity.Person{}}
	set := func(people []identity.Person) map[uuid.UUID]bool {
		out := make(map[uuid.UUID]bool, len(people))
		for _, person := range people {
			out[person.ID], p.people[person.ID] = true, person
		}
		return out
	}
	missing := map[uuid.UUID]bool{}
	wanted := map[string][]string{}
	for _, item := range items {
		if item.GoneAt != nil {
			continue
		}
		if item.GroupID == nil {
			if !slices.Contains(wanted[item.ClientID], item.Role) {
				wanted[item.ClientID] = append(wanted[item.ClientID], item.Role)
			}
			continue
		}
		if _, ok := p.groups[*item.GroupID]; ok || missing[*item.GroupID] {
			continue
		}
		members, err := s.config.Directory.Members(ctx, item.GroupID.String())
		if errors.Is(err, identity.ErrNotFound) {
			missing[*item.GroupID] = true
			continue
		}
		if err != nil {
			return presence{}, err
		}
		p.groups[*item.GroupID] = set(members)
	}
	for client, roles := range wanted {
		people, err := s.rolePeople(ctx, client, roles)
		if errors.Is(err, identity.ErrIncompleteRoles) {
			continue
		}
		if errors.Is(err, identity.ErrNoClient) {
			p.absent = append(p.absent, client)
		} else if err != nil {
			return presence{}, err
		}
		for _, role := range roles {
			p.roles[identity.ClientRole{ClientID: client, Role: role}] = set(people[role])
		}
	}
	return p, nil
}

// compare marks the items of an open review whose membership or assignment
// ended, a deleted Group's among them, and follows Groups that were renamed
// or moved. Nothing is written unless all of it was read.
func (s *Service) compare(ctx context.Context, review Review) error {
	groups, err := s.groups(ctx)
	if err != nil {
		return err
	}
	paths := map[uuid.UUID]string{}
	for _, g := range groups {
		if id, err := uuid.Parse(g.ID); err == nil {
			paths[id] = g.Path
		}
	}
	items, err := s.config.Store.Items(ctx, review.ID, itemQuery{})
	if err != nil {
		return err
	}
	present, err := s.read(ctx, items)
	if err != nil {
		return err
	}
	var gone []Item
	moved := map[uuid.UUID]string{}
	for _, item := range items {
		listed := true
		if item.GroupID != nil {
			var path string
			if path, listed = paths[*item.GroupID]; listed && path != item.GroupPath {
				moved[*item.GroupID] = path
			}
		}
		if item.GoneAt == nil && (!listed || present.lacks(item)) {
			gone = append(gone, item)
		}
	}
	if err := s.config.Store.AddMissing(ctx, review.ID, present.absent); err != nil {
		return err
	}
	removed, err := s.endedByReview(ctx, review, gone)
	if err != nil {
		return err
	}
	if err := s.config.Store.Checked(ctx, review.ID, idsOf(gone), removed, moved, s.now()); err != nil {
		return err
	}
	s.applied(OutcomeRemoved, len(removed))
	s.logf("access reviews: review=%s compared items=%d gone=%d moved=%d", review.ID, len(items), len(gone), len(moved))
	return nil
}

// close stops the answers of a review past its last moment, carries out the
// remove ones and ends it with its counts. A trial, and any review that ends
// while the mode is dry-run, takes nobody out. One with a removal left to
// try again stays in closing until then.
func (s *Service) close(ctx context.Context, review Review) error {
	if review.Status == StatusOpen {
		if stopped, err := s.config.Store.StopAnswers(ctx, review.ID, s.now()); err != nil || !stopped {
			return err
		}
		s.logf("access reviews: review=%s takes no more answers", review.ID)
	}
	if s.config.Mode == ModeApply && !review.DryRun {
		if done, err := s.carryOut(ctx, review); err != nil || !done {
			return err
		}
	}
	before, err := s.before(ctx, review)
	if err != nil {
		return err
	}
	counts, err := s.config.Store.Progress(ctx, review.ID, uuid.Nil, nil)
	if err != nil {
		return err
	}
	summary := summarize(counts, before)
	var mails []Mail
	if s.tells(review) {
		if mails, err = s.summaryMails(ctx, review, before); err != nil {
			return err
		}
	}
	closed, err := s.config.Store.Close(ctx, review.ID, StatusClosing, &summary, mails, s.now())
	if err == nil && closed {
		total := Counts{}
		for _, t := range summary.Targets {
			total.add(t.Counts)
		}
		s.logf("access reviews: review=%s closed dry_run=%t kept=%d removed=%d unanswered=%d gone=%d skipped=%d failed=%d not_acted_on=%d", review.ID,
			review.DryRun, total.Keep, total.Removed, total.Undecided, total.Gone, total.Skipped, total.Failed, total.Remove)
	}
	return err
}

func errorCode(err error) string {
	var rule *identity.RoleRuleError
	var refused *identity.DelegationError
	switch {
	case err == nil:
		return "none"
	case errors.As(err, &rule):
		return rule.Code
	case errors.As(err, &refused):
		return refused.Code
	case errors.Is(err, errPaced):
		return "rate_limited"
	case errors.Is(err, identity.ErrPrincipalUnavailable):
		return "reviewer_unread"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, identity.ErrIncompleteGroups), errors.Is(err, identity.ErrIncompleteRoles):
		return "directory_incomplete"
	case errors.Is(err, errNoAdmins):
		return "admin_empty"
	case errors.Is(err, identity.ErrNotFound):
		return "not_found"
	}
	return "error"
}
