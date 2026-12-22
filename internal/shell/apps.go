package shell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"golang.org/x/sync/singleflight"
)

// ErrUnavailable is a person's access to one or more apps that could not be
// read. Those apps are left out of the answer; it never means the person may
// not open them.
var ErrUnavailable = errors.New("shell: apps unavailable")

const (
	// DefaultTTL is how long one person's answer is kept.
	DefaultTTL = time.Minute
	// DefaultFailureTTL is how long an answer with a failure is kept, so
	// that Keycloak is not asked on every request while it is down.
	DefaultFailureTTL = 10 * time.Second
	// DefaultTimeout is how long a request waits for a person's apps. The
	// products wait about two seconds for the whole answer (docs/shell.md),
	// so core answers before that.
	DefaultTimeout = 1500 * time.Millisecond
	// DefaultReadTimeout bounds one read of a person's apps, every app
	// together. Shorter than DefaultTimeout, so that a slow rule is cut off
	// and the apps already decided are answered, not only everyone's.
	DefaultReadTimeout = 1400 * time.Millisecond
	// sweepSize is the number of remembered people at which a new answer
	// first drops the expired ones.
	sweepSize = 1024
)

// Directory reads, with core's own service account, what the access rules
// need (identity.Keycloak): the roles of a client a person holds in effect,
// their Groups and their Club e-mail. A client or person Keycloak does not
// know is identity.ErrNotFound.
type Directory interface {
	EffectiveClientRoles(ctx context.Context, userID uuid.UUID, clientID string) ([]string, error)
	GroupsForUser(ctx context.Context, userID uuid.UUID) ([]identity.Group, error)
	ClubEmail(ctx context.Context, userID uuid.UUID) (string, error)
}

// PanelRule says whether a person has a page in the admin panel (Panel).
type PanelRule interface {
	Opens(ctx context.Context, p authz.Principal) (bool, error)
}

// Options tune Launcher. Zero values take the defaults.
type Options struct {
	TTL        time.Duration
	FailureTTL time.Duration
	// Timeout is how long For waits; ReadTimeout bounds the read, and is
	// Timeout less a fifteenth when only Timeout is given.
	Timeout     time.Duration
	ReadTimeout time.Duration
	// LeaderSubgroups name a Team's Leader groups (authz.Policy's); empty
	// is authz.DefaultLeaderSubgroups.
	LeaderSubgroups []string
	// Modules pin the versions of the apps' runtime modules; nil is none.
	Modules *ModulePins
	Now     func() time.Time
}

// Launcher answers the apps of the catalogue on one deployment a person may
// open, in the catalogue's order, read with core's own service account from
// Keycloak: the same effective client roles and Groups a token of theirs
// would carry (directly, through their Groups and the Groups above them,
// through composite roles). Nothing is read from the caller's token, so a
// product's token answers the same as the panel's.
//
// An answer is kept a minute per person (`sub`); one with a failure is kept
// ten seconds. Requests of one person that arrive while their apps are being
// read share that read. An app whose rule cannot be read is left out and the
// answer carries ErrUnavailable, a remembered one too.
//
// An app of the answer carries its runtime module as pinned now
// (Options.Modules), a remembered answer too: the module is no part of what
// is kept per person.
type Launcher struct {
	apps       []entry
	dir        Directory
	panel      PanelRule
	ttl        time.Duration
	failureTTL time.Duration
	timeout    time.Duration
	readFor    time.Duration
	leaders    []string
	modules    *ModulePins
	now        func() time.Time

	mu      sync.Mutex
	entries map[uuid.UUID]cached
	reads   singleflight.Group
}

type cached struct {
	answer
	expires time.Time
}

type answer struct {
	apps []App
	err  error
}

// New answers from the catalogue's apps on env with dir and panel. Without
// dir only the apps everyone sees are answered (Keycloak is not
// configured); without panel nobody sees a panel app.
func New(catalogue Catalogue, env Environment, dir Directory, panel PanelRule, options Options) *Launcher {
	l := &Launcher{
		apps:       catalogue.on(env),
		dir:        dir,
		panel:      panel,
		ttl:        options.TTL,
		failureTTL: options.FailureTTL,
		timeout:    options.Timeout,
		readFor:    options.ReadTimeout,
		leaders:    options.LeaderSubgroups,
		modules:    options.Modules,
		now:        options.Now,
		entries:    map[uuid.UUID]cached{},
	}
	if l.ttl <= 0 {
		l.ttl = DefaultTTL
	}
	if l.failureTTL <= 0 {
		l.failureTTL = DefaultFailureTTL
	}
	switch {
	case l.timeout <= 0 && l.readFor <= 0:
		l.timeout, l.readFor = DefaultTimeout, DefaultReadTimeout
	case l.timeout <= 0:
		l.timeout = l.readFor + l.readFor/14
	case l.readFor <= 0:
		l.readFor = l.timeout - l.timeout/15
	}
	if len(l.leaders) == 0 {
		l.leaders = authz.DefaultLeaderSubgroups()
	}
	if l.now == nil {
		l.now = time.Now
	}
	return l
}

// Catalogue is every app on the deployment, whoever may open it, in order.
func (l *Launcher) Catalogue() []App {
	out := make([]App, 0, len(l.apps))
	for _, e := range l.apps {
		out = append(out, e.app)
	}
	return out
}

// For answers the apps the person may open, never nil, and whether the
// answer was remembered rather than read now. err (ErrUnavailable) says that
// some apps could not be read and are missing; the list is still the answer
// to give. It names nobody.
func (l *Launcher) For(ctx context.Context, userID uuid.UUID) (apps []App, remembered bool, err error) {
	if l == nil {
		return []App{}, false, nil
	}
	apps, remembered, err = l.appsOf(ctx, userID)
	modules := l.modules.current(ctx)
	for i := range apps {
		if m, ok := modules[apps[i].ID]; ok {
			apps[i].Module = &m
		}
	}
	return apps, remembered, err
}

// appsOf is For without the runtime modules. The slice is the caller's own.
func (l *Launcher) appsOf(ctx context.Context, userID uuid.UUID) ([]App, bool, error) {
	l.mu.Lock()
	if e, ok := l.entries[userID]; ok && l.now().Before(e.expires) {
		l.mu.Unlock()
		return slices.Clone(e.apps), true, e.err
	}
	l.mu.Unlock()

	read := l.reads.DoChan(userID.String(), func() (any, error) {
		return l.read(userID), nil
	})
	wait := time.NewTimer(l.timeout)
	defer wait.Stop()
	select {
	case result := <-read:
		a := result.Val.(answer)
		return slices.Clone(a.apps), false, a.err
	case <-wait.C:
		return l.everyonesApps(), false, fmt.Errorf("%w: no answer within %s", ErrUnavailable, l.timeout)
	case <-ctx.Done():
		return l.everyonesApps(), false, fmt.Errorf("%w: %v", ErrUnavailable, ctx.Err())
	}
}

// everyonesApps are the apps that need no read: the answer while the
// person's reads are late.
func (l *Launcher) everyonesApps() []App {
	out := []App{}
	for _, e := range l.apps {
		if e.access.Everyone {
			out = append(out, e.app)
		}
	}
	return out
}

// read decides every app at once, for everyone waiting. It is not bound to
// the request that started it, only to its own timeout.
func (l *Launcher) read(userID uuid.UUID) answer {
	ctx, cancel := context.WithTimeout(context.Background(), l.readFor)
	defer cancel()
	person := &personReads{dir: l.dir, userID: userID}
	opens := make([]bool, len(l.apps))
	failures := make([]error, len(l.apps))
	var wg sync.WaitGroup
	for i, e := range l.apps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opens[i], failures[i] = l.opens(ctx, person, e.access)
		}()
	}
	wg.Wait()

	out := []App{}
	failed := 0
	var first error
	for i, e := range l.apps {
		if failures[i] != nil {
			failed++
			if first == nil {
				first = failures[i]
			}
			continue
		}
		if opens[i] {
			out = append(out, e.app)
		}
	}
	a := answer{apps: out}
	ttl := l.ttl
	if failed > 0 {
		// The directory's errors name nobody (identity.Keycloak).
		a.err = fmt.Errorf("%w: %d of %d apps: %v", ErrUnavailable, failed, len(l.apps), first)
		ttl = l.failureTTL
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) >= sweepSize {
		now := l.now()
		for id, e := range l.entries {
			if !now.Before(e.expires) {
				delete(l.entries, id)
			}
		}
	}
	l.entries[userID] = cached{answer: a, expires: l.now().Add(ttl)}
	return a
}

// opens decides one app's access rule for the person.
func (l *Launcher) opens(ctx context.Context, person *personReads, access Access) (ok bool, err error) {
	// A panic here would end the whole process: it runs in a goroutine of
	// its own.
	defer func() {
		if r := recover(); r != nil {
			ok, err = false, fmt.Errorf("the read panicked: %v", r)
		}
	}()
	switch {
	case access.Everyone:
		return true, nil
	case l.dir == nil:
		return false, nil
	case access.Panel:
		if l.panel == nil {
			return false, nil
		}
		p, err := person.principal(ctx)
		if err != nil {
			return false, err
		}
		return l.panel.Opens(ctx, p)
	case access.Client != "":
		roles, err := person.clientRoles(ctx, access.Client)
		if err != nil {
			return false, err
		}
		if holdsOneOf(roles, access.Roles) {
			return true, nil
		}
		if access.Leaders {
			groups, err := person.groupPaths(ctx)
			if err != nil {
				return false, err
			}
			if authz.IsAnyLeader(authz.Principal{Groups: groups}, l.leaders) {
				return true, nil
			}
		}
		if !access.ClubEmail {
			return false, nil
		}
		address, err := person.clubEmail(ctx)
		return address != "", err
	}
	return false, nil
}

// holdsOneOf says whether held has one of wanted; no wanted is any role.
func holdsOneOf(held, wanted []string) bool {
	if len(wanted) == 0 {
		return len(held) > 0
	}
	for _, role := range wanted {
		if slices.Contains(held, role) {
			return true
		}
	}
	return false
}

// personReads are one read's Keycloak answers about the person, each asked
// once however many apps need it. Something Keycloak does not know (the
// client, the person) is nothing held.
type personReads struct {
	dir    Directory
	userID uuid.UUID

	mu     sync.Mutex
	roles  map[string]*onceRead[[]string]
	groups onceRead[[]string]
	club   onceRead[string]
}

type onceRead[T any] struct {
	once  sync.Once
	value T
	err   error
}

// do reads once; a read that panics is an error for every app that waits
// on it, never a value.
func (r *onceRead[T]) do(read func() (T, error)) (T, error) {
	r.once.Do(func() {
		defer func() {
			if p := recover(); p != nil {
				var zero T
				r.value, r.err = zero, fmt.Errorf("the read panicked: %v", p)
			}
		}()
		r.value, r.err = read()
	})
	return r.value, r.err
}

// known turns "Keycloak does not know it" into nothing held.
func known[T any](value T, err error) (T, error) {
	var zero T
	if errors.Is(err, identity.ErrNotFound) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	return value, nil
}

func (r *personReads) clientRoles(ctx context.Context, client string) ([]string, error) {
	r.mu.Lock()
	if r.roles == nil {
		r.roles = map[string]*onceRead[[]string]{}
	}
	read, ok := r.roles[client]
	if !ok {
		read = &onceRead[[]string]{}
		r.roles[client] = read
	}
	r.mu.Unlock()
	return read.do(func() ([]string, error) {
		return known(r.dir.EffectiveClientRoles(ctx, r.userID, client))
	})
}

func (r *personReads) groupPaths(ctx context.Context) ([]string, error) {
	return r.groups.do(func() ([]string, error) {
		groups, err := known(r.dir.GroupsForUser(ctx, r.userID))
		if err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(groups))
		for _, g := range groups {
			if g.Path == "" {
				// A Group without its path cannot be decided on: refuse
				// rather than decide on part of the person's Groups.
				return nil, errors.New("shell: a group without its path")
			}
			paths = append(paths, g.Path)
		}
		return paths, nil
	})
}

func (r *personReads) clubEmail(ctx context.Context) (string, error) {
	return r.club.do(func() (string, error) {
		return known(r.dir.ClubEmail(ctx, r.userID))
	})
}

// principal is the person as a token of theirs would stand for them now:
// their Groups and core's client roles they hold in effect
// (identity.PrincipalFor's reads, without its account check: nobody is
// refused here, a person Keycloak does not know holds nothing).
func (r *personReads) principal(ctx context.Context) (authz.Principal, error) {
	var (
		groups, roles       []string
		groupsErr, rolesErr error
		wg                  sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		groups, groupsErr = r.groupPaths(ctx)
	}()
	go func() {
		defer wg.Done()
		roles, rolesErr = r.clientRoles(ctx, authn.ResourceAudience)
	}()
	wg.Wait()
	if err := errors.Join(groupsErr, rolesErr); err != nil {
		return authz.Principal{}, err
	}
	return authz.Principal{ID: r.userID.String(), Groups: groups, Roles: roles}, nil
}
