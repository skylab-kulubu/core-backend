// Package consoleaudit brings the changes made in Keycloak's own console
// into core's Team audit record and its privilege notice
// (docs/console-audit.md).
//
// core reads Keycloak's admin event store (GET …/admin-events,
// view-events) every Interval, from where it stopped. Each event of a write
// made by anyone but core's own service account becomes one finished row of
// team_audit_records (via console), written once per event; a new row of a
// Privileged Group's membership or of a Group's role mappings goes to the
// privilege notice and the membership mail, as the same change made in the
// panel does. A person's password set, credential removed or sign-in account
// linked or removed there is told to them (Config.Accounts) and is no row.
// Nothing is undone: the console stays the emergency door, and this is its
// detection.
package consoleaudit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
)

// ResourceTypes are the admin events of the record.
var ResourceTypes = []string{
	"GROUP", "GROUP_MEMBERSHIP", "REALM_ROLE_MAPPING", "CLIENT_ROLE_MAPPING",
	"CLIENT", "CLIENT_ROLE", "REALM_ROLE",
}

// accountResource are the events of a person's account, asked for with
// Config.Accounts only.
const accountResource = "USER"

const (
	// DefaultInterval is how often the store is read.
	DefaultInterval = time.Minute
	// MinInterval and MaxInterval bound KEYCLOAK_CONSOLE_AUDIT_INTERVAL.
	MinInterval = 15 * time.Second
	MaxInterval = 10 * time.Minute
	// PageSize is how many events one read asks for; MaxPages bounds the
	// reads of one pass that bring an event it had not handled (the next pass
	// goes on). One that brings none is not counted: the overlap alone may
	// hold more than MaxPages.
	PageSize = 200
	MaxPages = 10
	// Overlap is how far back of the cursor each pass reads again. Keycloak
	// stamps an admin event when the change is made, before its
	// transaction commits: an event that commits after a later one has been
	// read would fall behind the cursor. Rows are written once per event
	// (keycloak_event_id), so reading it again writes and mails nothing.
	Overlap = 2 * time.Minute
	// Retention is how long Keycloak keeps admin events (ADR-0062): a
	// cursor older than RetentionWarn may have missed some.
	Retention     = 30 * 24 * time.Hour
	RetentionWarn = 29 * 24 * time.Hour
	// PasswordWindow is how long before an account's update its password may
	// have been set to be that update's. Keycloak stamps both within the one
	// request, by the same clock. An update is looked at once it is this old:
	// what else happened to the password at that moment is known by then.
	PasswordWindow = 10 * time.Second
	// MaxPasswordChecks is how many people's passwords one pass looks at for
	// their accounts' updates, each once however many updates they have; the
	// next pass goes on with the others. MaxFailedChecks is how many of those
	// reads may fail before the pass leaves the rest to the next one.
	MaxPasswordChecks = 200
	MaxFailedChecks   = 3
	// maxCheckAge is the oldest update looked at: an older change is not told
	// (securitynotice).
	maxCheckAge = 24 * time.Hour
	// maxCursorIDs bounds the ids kept for the cursor's millisecond.
	maxCursorIDs = 1000
	// passTimeout bounds one pass.
	passTimeout = 2 * time.Minute
)

// Source reads Keycloak's admin events (identity.Keycloak).
type Source interface {
	AdminEvents(ctx context.Context, fromMillis int64, max int, resourceTypes []string) ([]identity.AdminEvent, error)
	// ServiceAccountSubject is core's own subject: its events are skipped.
	ServiceAccountSubject(ctx context.Context) (uuid.UUID, error)
	// ClientIDOf names a client by its Keycloak UUID; ClientInfoOf reads a
	// client by its client id.
	ClientIDOf(ctx context.Context, clientUUID string) (string, error)
	ClientInfoOf(ctx context.Context, clientID string) (identity.ClientInfo, error)
	// GetGroup reads a Group by id, for its path.
	GetGroup(ctx context.Context, idOrPath string) (identity.Group, error)
	// AccountCredentials are a person's credentials, for when their password
	// was set; PasswordSetByPerson is whether they set it themselves between
	// from and to.
	AccountCredentials(ctx context.Context, id uuid.UUID) ([]identity.AccountCredential, error)
	PasswordSetByPerson(ctx context.Context, id uuid.UUID, from, to time.Time) (bool, error)
}

var _ Source = (*identity.Keycloak)(nil)

// Cursor is where the reader stands: the newest event time it has read
// (epoch milliseconds) and the ids it has read at that time.
type Cursor struct {
	Time int64
	IDs  []string
	// AccountsSince is when Config.Accounts came to be told, in epoch
	// milliseconds; 0 while it is not. Time does not say it: it stays at the
	// last event of a quiet week.
	AccountsSince int64
}

// advance is c past e.
func (c Cursor) advance(e identity.AdminEvent) Cursor {
	switch {
	case e.Time > c.Time:
		c.Time, c.IDs = e.Time, []string{e.ID}
	case e.Time == c.Time && !slices.Contains(c.IDs, e.ID) && len(c.IDs) < maxCursorIDs:
		c.IDs = append(slices.Clone(c.IDs), e.ID)
	}
	return c
}

// ErrLocked is a pass another core holds.
var ErrLocked = errors.New("consoleaudit: another core reads")

// Store keeps the cursor (PostgresStore keeps it in console_audit_cursor).
type Store interface {
	// Locked runs fn while it holds the reader's lock, ErrLocked without.
	Locked(ctx context.Context, fn func(ctx context.Context) error) error
	// Load is the cursor, false before the first pass.
	Load(ctx context.Context) (Cursor, bool, error)
	Save(ctx context.Context, c Cursor) error
}

// AccountNotices tells a person what an administrator changed on their
// account in Keycloak's console (securitynotice.Notices). The same event
// again has no second effect, and is answered true; on an error it is asked
// again.
type AccountNotices interface {
	ConsoleChanged(ctx context.Context, event string, person uuid.UUID, change identity.AccountChange, at time.Time) (again bool, err error)
}

// Config is what the reader needs. Membership, Terms and Roles may be nil
// (the membership mail, the management terms and the privilege notice off):
// the rows are written all the same.
type Config struct {
	Source Source
	Store  Store
	Audit  teamaudit.ConsoleRecorder
	// Membership tells the membership mail and the privilege notice of a
	// membership change; Terms the management membership terms (no mail of
	// its own on a change). Roles is the privilege notice of a role mapping.
	Membership identity.MembershipNotifier
	Terms      identity.MembershipNotifier
	Roles      identity.GroupRolesNotifier
	// Accounts tells a person of their password set, of a credential of
	// theirs removed and of a sign-in account linked or removed; nil when that
	// is off, and their events are not read. Only what comes after it was
	// turned on is told.
	Accounts AccountNotices
	// AutomationClients are the confidential clients of the club's realm
	// whose service accounts reconcile it (account-center-config), by
	// client id (resolved to Keycloak's internal id with view-clients; a
	// public client or one without a service account is refused). Their changes are recorded as keycloak:reconcile
	// and send no mail. Never a public client such as
	// admin-cli: people sign in through it too.
	AutomationClients []string
	Interval          time.Duration
	Now               func() time.Time
	Logf              func(string, ...any)
}

// accountNotice is what a person is to be told of an event.
type accountNotice struct {
	event  string
	person uuid.UUID
	change identity.AccountChange
	at     int64
	// update is an account's update: told only if it set the password.
	update bool
}

// passwordEvent is an event that may have set a person's password: a reset,
// or an update of their account.
type passwordEvent struct {
	id    string
	at    int64
	reset bool
}

// Service reads the console's changes.
type Service struct {
	cfg  Config
	self uuid.UUID

	// automation are AutomationClients' internal ids, resolved on the
	// first pass that reads events.
	automation []string

	// recent are the events this process handled lately, by id, with their
	// time: the overlap reads them again each pass, and they are skipped
	// here without asking the database.
	recent map[string]int64
	// read is how far this process has read, and waiting the changes of an
	// account read and not told yet. The stored cursor stays at the oldest
	// of them, so that another process reads it again; this one reads on
	// from read.
	read    Cursor
	waiting []accountNotice
	// passwords are the password events of each person that recent holds,
	// core's own resets too.
	passwords map[uuid.UUID][]passwordEvent

	mu      sync.Mutex
	events  map[string]int
	passes  map[string]int
	gaps    int
	direct  int
	updates int
	lastOK  time.Time
	lagSecs float64
}

// ResourceTypes are the admin events s reads.
func (s *Service) ResourceTypes() []string {
	if s.cfg.Accounts == nil {
		return ResourceTypes
	}
	return append(slices.Clone(ResourceTypes), accountResource)
}

// NewService checks cfg.
func NewService(cfg Config) (*Service, error) {
	if cfg.Source == nil || cfg.Store == nil || cfg.Audit == nil {
		return nil, errors.New("consoleaudit: source, store and audit are required")
	}
	if cfg.Interval == 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Service{cfg: cfg, recent: map[string]int64{}, passwords: map[uuid.UUID][]passwordEvent{}, events: map[string]int{}, passes: map[string]int{}}, nil
}

// Outcomes of one event (skylab_console_audit_events_total).
const (
	outcomeRecorded      = "recorded"
	outcomeAccountNotice = "account_notice"
	outcomeDuplicate     = "duplicate"
	outcomeSkippedSelf   = "skipped_self"
	outcomeSkippedError  = "skipped_error"
	outcomeUnsupported   = "unsupported"
	outcomeWriteFailed   = "write_failed"
	outcomeUnchecked     = "unchecked"
	passOK, passFailed   = "ok", "failed"
	passLocked           = "locked"
	clientConsoleMaster  = "keycloak:master"
	clientConsoleRealm   = "keycloak:realm"
	clientReconcile      = "keycloak:reconcile"
	unknownGroupPath     = "/"
	compositesPathSuffix = "/composites"
)

// Pass reads what Keycloak has from the cursor on, at most MaxPages pages of
// new events, and then tells the people whose accounts changed. It fails while
// one of them cannot be told; what it read is recorded all the same. An
// account's update whose password cannot be read only waits.
// The first pass sets the cursor to now: what came before is not read.
func (s *Service) Pass(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	err := s.cfg.Store.Locked(ctx, s.pass)
	switch {
	case errors.Is(err, ErrLocked):
		s.countPass(passLocked)
		return nil
	case err != nil:
		s.countPass(passFailed)
		return err
	}
	s.countPass(passOK)
	return nil
}

func (s *Service) pass(ctx context.Context) error {
	now := s.cfg.Now()
	cursor, ok, err := s.cfg.Store.Load(ctx)
	if err != nil {
		return fmt.Errorf("consoleaudit: cursor: %w", err)
	}
	accountsSince := int64(0)
	if s.cfg.Accounts != nil {
		accountsSince = now.UnixMilli()
	}
	if !ok {
		s.cfg.Logf("keycloak console audit: first pass; changes from now on are read (%s)", now.UTC().Format(time.RFC3339))
		s.read, s.waiting = Cursor{}, nil
		return s.cfg.Store.Save(ctx, Cursor{Time: now.UnixMilli(), AccountsSince: accountsSince})
	}
	if (cursor.AccountsSince == 0) != (accountsSince == 0) {
		// Just turned on, or off. Kept before anything is read: a Keycloak
		// that is down does not move it.
		cursor.AccountsSince = accountsSince
		if err := s.cfg.Store.Save(ctx, cursor); err != nil {
			return fmt.Errorf("consoleaudit: cursor: %w", err)
		}
	}
	if s.self == uuid.Nil {
		self, err := s.cfg.Source.ServiceAccountSubject(ctx)
		if err != nil {
			return fmt.Errorf("consoleaudit: core's own subject: %w", err)
		}
		s.self = self
	}
	if s.automation == nil {
		ids, err := s.automationIDs(ctx)
		if err != nil {
			// Read nothing rather than mail a reconciler's changes.
			return err
		}
		s.automation = ids
	}
	if age := now.Sub(time.UnixMilli(cursor.Time)); age > RetentionWarn {
		s.count(func() { s.gaps++ })
		s.cfg.Logf("keycloak console audit: WARN the last event read is %d days old; Keycloak keeps %d days, so changes may have been missed", int(age.Hours()/24), int(Retention.Hours()/24))
	}
	if cursor.Time >= s.read.Time {
		s.read = cursor
	}
	s.read.AccountsSince = cursor.AccountsSince
	if err := errors.Join(s.readEvents(ctx), s.tellAccounts(ctx)); err != nil {
		return err
	}
	s.count(func() {
		s.lastOK = now
		s.lagSecs = max(0, now.Sub(time.UnixMilli(s.read.Time)).Seconds())
	})
	return nil
}

// save stores where a process that knows nothing of this one has to read from.
func (s *Service) save(ctx context.Context) error {
	c := s.read
	for _, w := range s.waiting {
		if w.at < c.Time {
			c.Time, c.IDs = w.at, nil
		}
	}
	if err := s.cfg.Store.Save(ctx, c); err != nil {
		return fmt.Errorf("consoleaudit: cursor: %w", err)
	}
	return nil
}

// readEvents handles the events from s.read on.
func (s *Service) readEvents(ctx context.Context) error {
	// Read PasswordWindow further back than the overlap: the overlap's first
	// update of an account may follow the event that set the password.
	overlap := s.read.Time - Overlap.Milliseconds()
	from := max(0, overlap-PasswordWindow.Milliseconds())
	handled := map[string]bool{}
	for pages := 0; pages < MaxPages; {
		events, err := s.cfg.Source.AdminEvents(ctx, from, PageSize, s.ResourceTypes())
		if err != nil {
			return fmt.Errorf("consoleaudit: read: %w", err)
		}
		fresh := false
		for _, e := range events {
			if handled[e.ID] {
				continue
			}
			handled[e.ID] = true
			if _, done := s.recent[e.ID]; done {
				continue
			}
			fresh = true
			if err := s.handle(ctx, e, overlap); err != nil {
				// The cursor stays at or before e: the next pass reads it
				// again.
				return errors.Join(err, s.save(ctx))
			}
			s.recent[e.ID] = e.Time
			s.read = s.read.advance(e)
		}
		if err := s.save(ctx); err != nil {
			return err
		}
		if fresh {
			pages++
		}
		if len(events) < PageSize {
			break
		}
		next := events[len(events)-1].Time
		if next <= from {
			// A full page all at one millisecond: step past it rather than
			// read the same page for ever.
			s.cfg.Logf("keycloak console audit: WARN more than %d events at one millisecond; stepping past it", PageSize)
			next = from + 1
		}
		from = next
	}
	s.forget()
	return nil
}

// forget drops what the overlap can no longer reach, but for the password
// events of a person whose update waits.
func (s *Service) forget() {
	before := s.read.Time - 2*Overlap.Milliseconds()
	for id, at := range s.recent {
		if at < before {
			delete(s.recent, id)
		}
	}
	waits := map[uuid.UUID]bool{}
	for _, w := range s.waiting {
		if w.update {
			waits[w.person] = true
		}
	}
	for person, events := range s.passwords {
		if waits[person] {
			continue
		}
		events = slices.DeleteFunc(events, func(e passwordEvent) bool { return e.at < before })
		if len(events) == 0 {
			delete(s.passwords, person)
			continue
		}
		s.passwords[person] = events
	}
}

// handle writes e's row and, for a new one, tells the notifiers. An error
// is a row that could not be written: the reading stops before e. What a
// person is to be told waits for tellAccounts. An account's update from before
// overlap was looked at already: it only says what may have set a password.
func (s *Service) handle(ctx context.Context, e identity.AdminEvent, overlap int64) error {
	own := e.AuthUserID != "" && e.AuthUserID == s.self.String()
	if e.Error == "" && e.ResourceType == accountResource {
		s.notePassword(e, own)
	}
	switch {
	case e.Error != "":
		s.countEvent(outcomeSkippedError)
		return nil
	case own:
		// core's own write: its row names the person already.
		s.countEvent(outcomeSkippedSelf)
		return nil
	case e.ResourceType == accountResource:
		person, change, ok := accountChange(e)
		if !ok || e.Time < s.read.AccountsSince {
			s.countEvent(outcomeUnsupported)
			return nil
		}
		update := e.OperationType == "UPDATE"
		if update && e.Time < overlap {
			s.countEvent(outcomeDuplicate)
			return nil
		}
		s.waiting = append(s.waiting, accountNotice{event: e.ID, person: person, change: change, at: e.Time, update: update})
		return nil
	}
	actor, err := uuid.Parse(e.AuthUserID)
	if err != nil || actor == uuid.Nil {
		s.countEvent(outcomeUnsupported)
		s.cfg.Logf("keycloak console audit: an admin event without an author (%s %s) is not recorded", e.ResourceType, e.OperationType)
		return nil
	}
	c, ok := s.classify(ctx, e)
	if !ok {
		s.countEvent(outcomeUnsupported)
		return nil
	}
	automation := e.AuthClientID != "" && slices.Contains(s.automation, e.AuthClientID)
	c.record.Actor = teamaudit.Actor{ID: actor, Basis: teamaudit.BasisConsole, Client: clientConsoleRealm}
	switch {
	case automation:
		c.record.Actor.Client = clientReconcile
	case e.AuthRealmID != "" && e.AuthRealmID != e.RealmID:
		c.record.Actor.Client = clientConsoleMaster
	}
	c.record.Via = teamaudit.ViaConsole
	at := time.UnixMilli(e.Time).UTC()
	wrote, err := s.cfg.Audit.RecordConsole(ctx, c.record, at, e.ID)
	if err != nil {
		s.countEvent(outcomeWriteFailed)
		return fmt.Errorf("consoleaudit: record: %w", err)
	}
	if !wrote {
		s.countEvent(outcomeDuplicate)
		return nil
	}
	s.countEvent(outcomeRecorded)
	s.notify(ctx, c, actor.String(), at, automation)
	return nil
}

// notePassword keeps e when it may have set a person's password. core's own
// updates of an account never do.
func (s *Service) notePassword(e identity.AdminEvent, own bool) {
	person, change, ok := accountChange(e)
	reset := e.OperationType == "ACTION"
	if !ok || change != identity.AccountChangePassword || (own && !reset) {
		return
	}
	s.passwords[person] = append(s.passwords[person], passwordEvent{id: e.ID, at: e.Time, reset: reset})
}

// tellAccounts tells the people whose password was set, whose credential was
// removed or whose sign-in account was linked or removed. One who cannot be
// told keeps waiting, and nobody else does for them. A reconciler's change is
// told as anybody's: none touches a person's ways to sign in, so one that does
// is not its work.
func (s *Service) tellAccounts(ctx context.Context) error {
	if len(s.waiting) == 0 {
		s.count(func() { s.updates = 0 })
		return nil
	}
	// unread is a password's time that could not be read: the update waits,
	// and the pass is no failed one for it.
	var failed, unread error
	// left could not be told, later is not looked at in this pass, rest was
	// not reached.
	var left, later, rest []accountNotice
	checks := passwordChecks{times: map[uuid.UUID]time.Time{}}
	unchecked := 0
	for i, w := range s.waiting {
		answer, err := told, error(nil)
		if w.update {
			answer, err = s.checkUpdate(ctx, w, &checks)
		}
		switch {
		case err != nil:
			if unread == nil {
				unread = err
			}
			left = append(left, w)
		case answer == askLater:
			later = append(later, w)
		case answer == tooLate:
			s.countEvent(outcomeUnchecked)
			unchecked++
		case answer == notTold:
			s.countEvent(outcomeUnsupported)
		default:
			again, tellErr := s.cfg.Accounts.ConsoleChanged(ctx, w.event, w.person, w.change, time.UnixMilli(w.at).UTC())
			switch {
			case tellErr != nil:
				s.countEvent(outcomeWriteFailed)
				if failed == nil {
					failed = tellErr
				}
				left = append(left, w)
			case again:
				s.countEvent(outcomeDuplicate)
			default:
				s.countEvent(outcomeAccountNotice)
			}
		}
		if ctx.Err() != nil {
			rest = s.waiting[i+1:]
			failed = ctx.Err()
			break
		}
	}
	if unchecked > 0 {
		s.cfg.Logf("keycloak console audit: WARN %d update(s) of an account were not looked at within %s; if one set a password, its person is not told", unchecked, maxCheckAge)
	}
	// Whoever was not reached comes first in the next pass, and whoever failed
	// last: the ones that took this one's time would take that one's too.
	s.waiting = slices.Concat(rest, later, left)
	waiting := 0
	for _, w := range s.waiting {
		if w.update {
			waiting++
		}
	}
	s.count(func() { s.updates = waiting })
	if unread != nil {
		s.cfg.Logf("keycloak console audit: WARN %d update(s) of an account wait to be looked at: %v", waiting, unread)
	}
	if failed != nil {
		failed = fmt.Errorf("consoleaudit: account notice, %d waiting: %w", len(s.waiting), failed)
	}
	return errors.Join(failed, s.save(ctx))
}

// answer is what checkUpdate says of an account's update.
type answer int

const (
	// told: it set the password.
	told answer = iota
	notTold
	// askLater: the next pass looks at it.
	askLater
	// tooLate: it was not looked at within maxCheckAge.
	tooLate
)

// passwordChecks are one pass's reads of when people's passwords were set:
// zero for a person without one.
type passwordChecks struct {
	times  map[uuid.UUID]time.Time
	failed int
}

// checkUpdate reports whether the account's update w set the password, by when
// the password was set. The first event since then is the one that set it, so
// one password is told once; the person's own change is told as theirs.
func (s *Service) checkUpdate(ctx context.Context, w accountNotice, checks *passwordChecks) (answer, error) {
	switch age := s.cfg.Now().Sub(time.UnixMilli(w.at)); {
	case age > maxCheckAge:
		return tooLate, nil
	case age < PasswordWindow:
		return askLater, nil
	}
	set, read := checks.times[w.person]
	if !read {
		if checks.failed >= MaxFailedChecks || len(checks.times) >= MaxPasswordChecks {
			return askLater, nil
		}
		var err error
		if set, err = s.passwordTime(ctx, w.person); err != nil {
			checks.failed++
			return askLater, err
		}
		checks.times[w.person] = set
	}
	if set.IsZero() || !s.setPassword(w, set.UnixMilli()) {
		return notTold, nil
	}
	if checks.failed >= MaxFailedChecks {
		return askLater, nil
	}
	own, err := s.cfg.Source.PasswordSetByPerson(ctx, w.person, set, set.Add(PasswordWindow))
	switch {
	case err != nil:
		checks.failed++
		return askLater, fmt.Errorf("the person's own changes could not be read: %w", err)
	case own:
		return notTold, nil
	}
	return told, nil
}

// passwordTime is when person's password was set; zero without one, or without
// the account.
func (s *Service) passwordTime(ctx context.Context, person uuid.UUID) (time.Time, error) {
	credentials, err := s.cfg.Source.AccountCredentials(ctx, person)
	if errors.Is(err, identity.ErrNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("the credentials could not be read: %w", err)
	}
	for _, c := range credentials {
		if c.Type == "password" && c.CreatedAt != nil {
			return *c.CreatedAt, nil
		}
	}
	return time.Time{}, nil
}

// setPassword reports whether the password set at that millisecond is w's: set
// within PasswordWindow before it, with no other event of the person's in
// between that may have set it.
func (s *Service) setPassword(w accountNotice, set int64) bool {
	if set > w.at || w.at-set > PasswordWindow.Milliseconds() {
		return false
	}
	return !slices.ContainsFunc(s.passwords[w.person], func(e passwordEvent) bool {
		if e.at < set {
			return false
		}
		return e.at < w.at || (e.at == w.at && (e.reset || e.id < w.event))
	})
}

// accountChange is whose account e changed and how: users/{user}/reset-password
// or users/{user}/credentials/{credential}, both of an ACTION, a CREATE or
// DELETE of users/{user}/federated-identity/{provider}, or an UPDATE of
// users/{user}, which is a password's change if it set one (checkUpdate).
// False: another event of an account.
func accountChange(e identity.AdminEvent) (uuid.UUID, identity.AccountChange, bool) {
	parts := strings.Split(strings.Trim(e.ResourcePath, "/"), "/")
	if len(parts) < 2 || parts[0] != "users" {
		return uuid.Nil, "", false
	}
	person, err := uuid.Parse(parts[1])
	switch {
	case err != nil:
		return uuid.Nil, "", false
	case e.OperationType == "UPDATE" && len(parts) == 2:
		return person, identity.AccountChangePassword, true
	case e.OperationType == "CREATE" && len(parts) == 4 && parts[2] == "federated-identity":
		return person, identity.AccountChangeIdentityLinked, true
	case e.OperationType == "DELETE" && len(parts) == 4 && parts[2] == "federated-identity":
		return person, identity.AccountChangeIdentityRemoved, true
	case e.OperationType != "ACTION":
		return uuid.Nil, "", false
	case len(parts) == 3 && parts[2] == "reset-password":
		return person, identity.AccountChangePassword, true
	case len(parts) == 4 && parts[2] == "credentials":
		return person, identity.RemovedCredentialChange(e.CredentialType), true
	}
	return uuid.Nil, "", false
}

// automationIDs are AutomationClients (client ids of the club's realm) as
// Keycloak's internal ids. Each must be a confidential client with a
// service account: a public one (admin-cli) is one people sign in through,
// and their changes must be mailed. A client Keycloak does not know, or
// one that is not such, is an error: the pass reads nothing until the
// setting is fixed.
func (s *Service) automationIDs(ctx context.Context) ([]string, error) {
	out := []string{}
	for _, client := range s.cfg.AutomationClients {
		info, err := s.cfg.Source.ClientInfoOf(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("consoleaudit: the automation client %q: %w", client, err)
		}
		if info.Public || !info.ServiceAccounts {
			return nil, fmt.Errorf("consoleaudit: the automation client %q is not a confidential client with a service account (public %t, service account %t)", client, info.Public, info.ServiceAccounts)
		}
		out = append(out, info.ID)
	}
	return out, nil
}

// change is an event made a row, with what its notice needs.
type change struct {
	record  teamaudit.Record
	group   identity.Group
	added   []identity.ClientRole
	removed []identity.ClientRole
	// add is a membership change's direction.
	add bool
}

// notify tells of a new row. A reconciler's change (automation) is told to
// the management terms only: it sends no mail.
func (s *Service) notify(ctx context.Context, c change, actor string, at time.Time, automation bool) {
	switch c.record.Action {
	case teamaudit.ActionMemberAdd, teamaudit.ActionMemberRemove:
		if c.group.Path == unknownGroupPath {
			return
		}
		notifier := identity.JoinMembershipNotifiers(s.cfg.Membership, s.cfg.Terms)
		if automation {
			notifier = s.cfg.Terms
		}
		if notifier == nil {
			return
		}
		notifier.MembershipChanged(ctx, identity.MembershipChange{
			UserID: c.record.TargetUserID, Group: c.group, Added: c.add, ActorID: actor, Console: true, At: at,
		})
	case teamaudit.ActionGroupRoles:
		if automation || s.cfg.Roles == nil || c.group.Path == unknownGroupPath {
			return
		}
		s.cfg.Roles.GroupRolesChanged(ctx, identity.GroupRolesChange{
			Group: c.group, Added: c.added, Removed: c.removed, ActorID: actor, Console: true, At: at,
		})
	case teamaudit.ActionUserRoles:
		if automation {
			// The reconcilers map service accounts' roles by design.
			return
		}
		// The groups-only model has no direct role: told in the log until
		// the notice has a template for it (docs/console-audit.md).
		s.count(func() { s.direct++ })
		s.cfg.Logf("keycloak console audit: WARN a role was %s a person directly in Keycloak's console (%d added, %d removed); see the audit record",
			map[bool]string{true: "mapped to", false: "unmapped from"}[len(c.added) > 0], len(c.added), len(c.removed))
	}
}

// classify makes e a row. False: an event the record does not keep.
func (s *Service) classify(ctx context.Context, e identity.AdminEvent) (change, bool) {
	parts := strings.Split(strings.Trim(e.ResourcePath, "/"), "/")
	op := e.OperationType
	switch e.ResourceType {
	case "GROUP_MEMBERSHIP":
		// users/{user}/groups/{group}
		if len(parts) != 4 || parts[0] != "users" || parts[2] != "groups" || (op != "CREATE" && op != "DELETE") {
			return change{}, false
		}
		user, err := uuid.Parse(parts[1])
		if err != nil {
			return change{}, false
		}
		group := s.group(ctx, parts[3], e.Representation)
		action := teamaudit.ActionMemberAdd
		if op == "DELETE" {
			action = teamaudit.ActionMemberRemove
		}
		return change{
			record: teamaudit.Record{Action: action, GroupID: group.ID, GroupPath: group.Path, TargetUserID: user},
			group:  group, add: op == "CREATE",
		}, true
	case "REALM_ROLE_MAPPING", "CLIENT_ROLE_MAPPING":
		// users|groups/{id}/role-mappings/realm, …/role-mappings/clients/{client}
		if len(parts) < 4 || parts[2] != "role-mappings" || (op != "CREATE" && op != "DELETE") {
			return change{}, false
		}
		clientUUID := ""
		if len(parts) >= 5 && parts[3] == "clients" {
			clientUUID = parts[4]
		}
		roles := s.roles(ctx, e.Representation, clientUUID)
		if len(roles) == 0 {
			return change{}, false
		}
		names := roleNames(roles)
		state := &teamaudit.State{Roles: names, Operation: op, ResourceType: e.ResourceType}
		c := change{}
		if op == "CREATE" {
			c.added = roles
			c.record.After = state
		} else {
			c.removed = roles
			c.record.Before = state
		}
		switch parts[0] {
		case "groups":
			group := s.group(ctx, parts[1], "")
			state.ID, state.Path = group.ID, group.Path
			c.group = group
			c.record.Action, c.record.GroupID, c.record.GroupPath = teamaudit.ActionGroupRoles, group.ID, group.Path
			return c, group.ID != ""
		case "users":
			user, err := uuid.Parse(parts[1])
			if err != nil {
				return change{}, false
			}
			c.record.Action, c.record.TargetUserID = teamaudit.ActionUserRoles, user
			return c, true
		}
		return change{}, false
	case "GROUP":
		// groups/{id}; groups/{parent}/children with the child in the
		// representation (a Sub-group made or moved); groups (moved to
		// the top).
		id := representedID(e.Representation)
		if id == "" {
			id = lastUUID(parts)
		}
		if id == "" {
			return change{}, false
		}
		group := s.group(ctx, id, e.Representation)
		state := &teamaudit.State{ID: group.ID, Path: group.Path, Code: group.Name, Operation: op, ResourceType: e.ResourceType}
		r := teamaudit.Record{GroupID: group.ID, GroupPath: group.Path}
		switch op {
		case "CREATE":
			r.Action, r.After = teamaudit.ActionTeamCreate, state
		case "UPDATE":
			r.Action, r.After = teamaudit.ActionGroupAttributes, state
		case "DELETE":
			r.Action, r.Before = teamaudit.ActionTeamDelete, state
		default:
			return change{}, false
		}
		return change{record: r, group: group}, true
	case "CLIENT":
		// clients/{client}
		if len(parts) < 2 || parts[0] != "clients" {
			return change{}, false
		}
		state := &teamaudit.State{ID: parts[1], Operation: op, ResourceType: e.ResourceType}
		state.Client = representedClientID(e.Representation)
		if state.Client == "" {
			state.Client = s.clientID(ctx, parts[1])
		}
		if len(parts) > 2 {
			// A sub-resource of the client (its scopes, its secret …):
			// its kind is kept, never its content.
			state.Kind = cleanSegment(parts[2])
		}
		return change{record: teamaudit.Record{Action: teamaudit.ActionKeycloakClient, After: state}}, true
	case "CLIENT_ROLE", "REALM_ROLE":
		return s.roleChange(ctx, e, parts)
	}
	return change{}, false
}

// roleChange is a client or realm role's own change (created, updated,
// deleted, composites added or removed): clients/{c}/roles/{name}[/composites],
// roles/{name}[/composites], roles-by-id/{id}[/composites].
func (s *Service) roleChange(ctx context.Context, e identity.AdminEvent, parts []string) (change, bool) {
	state := &teamaudit.State{Operation: e.OperationType, ResourceType: e.ResourceType}
	composite := strings.HasSuffix(e.ResourcePath, compositesPathSuffix)
	switch {
	case len(parts) >= 4 && parts[0] == "clients" && parts[2] == "roles":
		state.Client = s.clientID(ctx, parts[1])
		state.Role = parts[3]
	case len(parts) >= 2 && parts[0] == "roles":
		state.Role = parts[1]
	case len(parts) >= 2 && parts[0] == "roles-by-id":
		state.ID = parts[1]
	default:
		return change{}, false
	}
	if composite {
		state.Composites = roleNames(s.roles(ctx, e.Representation, ""))
	} else if state.Role == "" {
		var rep struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(e.Representation), &rep) == nil {
			state.Role = rep.Name
		}
	}
	return change{record: teamaudit.Record{Action: teamaudit.ActionKeycloakRole, After: state}}, true
}

// group is the Group with id: its path from the event's representation,
// else from Keycloak; a Group gone (a deletion) keeps the path unknown.
func (s *Service) group(ctx context.Context, id, representation string) identity.Group {
	var rep struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if representation != "" && json.Unmarshal([]byte(representation), &rep) == nil &&
		strings.HasPrefix(rep.Path, "/") && (rep.ID == "" || rep.ID == id) {
		return identity.Group{ID: id, Name: rep.Name, Path: rep.Path}
	}
	if g, err := s.cfg.Source.GetGroup(ctx, id); err == nil && strings.HasPrefix(g.Path, "/") {
		return g
	}
	return identity.Group{ID: id, Name: rep.Name, Path: unknownGroupPath}
}

// roles are the roles of a role mapping's (or a composite's)
// representation: a client role by its client's id, a realm role with
// none. clientUUID names the client of a mapping's path.
func (s *Service) roles(ctx context.Context, representation, clientUUID string) []identity.ClientRole {
	var reps []struct {
		Name        string `json:"name"`
		ClientRole  bool   `json:"clientRole"`
		ContainerID string `json:"containerId"`
	}
	if json.Unmarshal([]byte(representation), &reps) != nil {
		return nil
	}
	out := make([]identity.ClientRole, 0, len(reps))
	for _, r := range reps {
		if r.Name == "" {
			continue
		}
		// A realm role has no client: ":ROLE", as the notice keeps it.
		role := identity.ClientRole{Role: r.Name}
		if r.ClientRole {
			container := r.ContainerID
			if container == "" {
				container = clientUUID
			}
			role.ClientID = s.clientID(ctx, container)
			if role.ClientID == "" {
				role.ClientID = "?"
			}
		}
		out = append(out, role)
	}
	return out
}

// clientID names the client with Keycloak UUID id; "" when Keycloak cannot.
func (s *Service) clientID(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	name, err := s.cfg.Source.ClientIDOf(ctx, id)
	if err != nil {
		return ""
	}
	return name
}

// roleNames are roles as "client:role", a realm role ":ROLE", sorted.
func roleNames(roles []identity.ClientRole) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, r.ClientID+":"+r.Role)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// representedID is the id of a representation, "" when it has none.
func representedID(representation string) string {
	var rep struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(representation), &rep) != nil {
		return ""
	}
	if _, err := uuid.Parse(rep.ID); err != nil {
		return ""
	}
	return rep.ID
}

// representedClientID is the clientId of a client's representation.
func representedClientID(representation string) string {
	var rep struct {
		ClientID string `json:"clientId"`
	}
	if json.Unmarshal([]byte(representation), &rep) != nil {
		return ""
	}
	return rep.ClientID
}

// lastUUID is the last path segment that is a UUID.
func lastUUID(parts []string) string {
	for i := len(parts) - 1; i >= 0; i-- {
		if _, err := uuid.Parse(parts[i]); err == nil {
			return parts[i]
		}
	}
	return ""
}

// cleanSegment is a path segment kept as a name: letters, digits, '-'
// and '_' only.
func cleanSegment(seg string) string {
	for _, r := range seg {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return ""
		}
	}
	return seg
}

// Run reads every Interval until ctx ends; the channel closes once it has
// stopped.
func (s *Service) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.cfg.Interval)
		defer ticker.Stop()
		for {
			if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
				s.cfg.Logf("keycloak console audit: pass failed, the next one goes on from the same place: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Service) count(update func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update()
}

func (s *Service) countEvent(outcome string) { s.count(func() { s.events[outcome]++ }) }
func (s *Service) countPass(outcome string)  { s.count(func() { s.passes[outcome]++ }) }

// eventOutcomes and passOutcomes are every label the metrics carry.
var (
	eventOutcomes = []string{outcomeRecorded, outcomeAccountNotice, outcomeDuplicate, outcomeSkippedSelf, outcomeSkippedError, outcomeUnsupported, outcomeWriteFailed, outcomeUnchecked}
	passOutcomes  = []string{passOK, passFailed, passLocked}
)

// Prometheus is the reader's metrics; no person, no path.
func (s *Service) Prometheus() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP skylab_console_audit_enabled Whether core reads Keycloak's console changes (KEYCLOAK_CONSOLE_AUDIT).\n# TYPE skylab_console_audit_enabled gauge\nskylab_console_audit_enabled 1\n")
	b.WriteString("# HELP skylab_console_audit_events_total Keycloak admin events read, by what became of them.\n# TYPE skylab_console_audit_events_total counter\n")
	for _, o := range eventOutcomes {
		fmt.Fprintf(&b, "skylab_console_audit_events_total{outcome=%q} %d\n", o, s.events[o])
	}
	b.WriteString("# HELP skylab_console_audit_pass_total Reads of Keycloak's admin events, by outcome.\n# TYPE skylab_console_audit_pass_total counter\n")
	for _, o := range passOutcomes {
		fmt.Fprintf(&b, "skylab_console_audit_pass_total{outcome=%q} %d\n", o, s.passes[o])
	}
	fmt.Fprintf(&b, "# HELP skylab_console_audit_gap_total Passes that found the cursor older than Keycloak keeps events.\n# TYPE skylab_console_audit_gap_total counter\nskylab_console_audit_gap_total %d\n", s.gaps)
	fmt.Fprintf(&b, "# HELP skylab_console_audit_direct_user_roles_total Roles mapped to or unmapped from a person directly in the console.\n# TYPE skylab_console_audit_direct_user_roles_total counter\nskylab_console_audit_direct_user_roles_total %d\n", s.direct)
	fmt.Fprintf(&b, "# HELP skylab_console_audit_updates_waiting Updates of an account not looked at yet for a password they set, or not told.\n# TYPE skylab_console_audit_updates_waiting gauge\nskylab_console_audit_updates_waiting %d\n", s.updates)
	last := 0.0
	if !s.lastOK.IsZero() {
		last = float64(s.lastOK.Unix())
	}
	fmt.Fprintf(&b, "# HELP skylab_console_audit_last_success_timestamp_seconds When a pass last read to the end.\n# TYPE skylab_console_audit_last_success_timestamp_seconds gauge\nskylab_console_audit_last_success_timestamp_seconds %g\n", last)
	fmt.Fprintf(&b, "# HELP skylab_console_audit_lag_seconds How old the newest event read was at the last good pass.\n# TYPE skylab_console_audit_lag_seconds gauge\nskylab_console_audit_lag_seconds %g\n", s.lagSecs)
	return b.String()
}

// Off is the reader's metrics while it is off.
type Off struct{}

func (Off) Prometheus() string {
	return "# HELP skylab_console_audit_enabled Whether core reads Keycloak's console changes (KEYCLOAK_CONSOLE_AUDIT).\n# TYPE skylab_console_audit_enabled gauge\nskylab_console_audit_enabled 0\n"
}
