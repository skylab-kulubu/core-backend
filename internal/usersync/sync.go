package usersync

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// Directory is Keycloak's account list, read a page at a time.
type Directory interface {
	UsersPage(ctx context.Context, first, max int) ([]identity.Person, error)
}

// Accounts opens a person's row and gives it a Sky number (user.Service).
type Accounts interface {
	Ensure(ctx context.Context, id uuid.UUID, profile user.Profile) (user.User, bool, error)
}

// Mailer sends the Welcome mail under idempotencyKey and says what became of
// it (mail.SkyNotify).
type Mailer interface {
	Welcome(ctx context.Context, idempotencyKey string, u user.User) mail.WelcomeOutcome
}

// State is what the sync needs to know of a row.
type State struct {
	Email, FirstName, LastName, SchoolEmail, SkyNumber string
	// Active is account_state = 'active'; the sync leaves any other row as
	// it is.
	Active bool
	// Welcomed is welcome_sent_at set.
	Welcomed bool
}

// Rows is core's users table as the sync reads and marks it.
type Rows interface {
	// Lock takes the sync's database lock without waiting: false when
	// another core's pass holds it. release gives it back.
	Lock(ctx context.Context) (release func(), ok bool, err error)
	// States reads the rows of ids; a person without a row is missing.
	States(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]State, error)
	// Now is the database's clock, which users.updated_at is set by.
	Now(ctx context.Context) (time.Time, error)
	// Follow writes p, what Keycloak holds of the person, to the active row
	// where it differs, and answers the row after it; ok false when nothing
	// was written. A blank in p never replaces a value. A value is replaced
	// only in a row nobody wrote since readAt, when the pass began to read
	// Keycloak; a blank in the row is filled either way.
	Follow(ctx context.Context, id uuid.UUID, p Profile, readAt time.Time) (after Profile, ok bool, err error)
	// TryWelcome readies the Welcome mail of an active row that is not
	// marked and has an e-mail: it notes the row's first try
	// (welcome_tried_at, and a random welcome_try_id, the mail's key at
	// SkyNotify) when there is none, and answers the row and the try. ok false when the row cannot take the mail (marked, no e-mail,
	// not active).
	TryWelcome(ctx context.Context, id uuid.UUID) (u user.User, try WelcomeTry, ok bool, err error)
	// MarkWelcome marks the row welcomed (welcome_sent_at) and forgets its
	// try.
	MarkWelcome(ctx context.Context, id uuid.UUID) error
	// ForgetWelcomeTry takes back the first try at, after it surely left
	// nothing at SkyNotify, so the next one starts the key's time afresh.
	ForgetWelcomeTry(ctx context.Context, id uuid.UUID, at time.Time) error
	// ExpireWelcomeTries marks every unmarked row whose first try is at or
	// before before, whatever its state, and forgets the try; it answers how
	// many.
	ExpireWelcomeTries(ctx context.Context, before time.Time) (int, error)
}

// Profile is what Keycloak owns of a person and core keeps a copy of.
type Profile struct {
	Email, FirstName, LastName, SchoolEmail string
}

// profileOf is the person's Profile, a value of only spaces read as none.
func profileOf(p identity.Person) Profile {
	value := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return ""
		}
		return s
	}
	return Profile{Email: value(p.Email), FirstName: value(p.FirstName), LastName: value(p.LastName), SchoolEmail: value(p.SchoolEmail)}
}

// wholeName is p without the names when Keycloak has one of them blank and the
// row, before, does not: the two are one name, and "Ali Veli" with no last
// name put over "Ali" "Veli" would read "Ali Veli Veli".
func (p Profile) wholeName(before Profile) Profile {
	if (p.FirstName == "" && before.FirstName != "") || (p.LastName == "" && before.LastName != "") {
		p.FirstName, p.LastName = "", ""
	}
	return p
}

func (s State) profile() Profile {
	return Profile{Email: s.Email, FirstName: s.FirstName, LastName: s.LastName, SchoolEmail: s.SchoolEmail}
}

// changes reports whether a row that holds before differs from what
// Keycloak has, p.
func (p Profile) changes(before Profile) bool {
	differs := func(keycloak, row string) bool { return keycloak != "" && keycloak != row }
	return differs(p.Email, before.Email) || differs(p.FirstName, before.FirstName) ||
		differs(p.LastName, before.LastName) || differs(p.SchoolEmail, before.SchoolEmail)
}

// WelcomeTry is a row's first try of its Welcome mail: At, its random ID
// (the mail's Idempotency-Key, mail.WelcomeIdempotencyKey: no person in it),
// and whether this call noted it (First) or an earlier try did, which may
// have reached SkyNotify.
type WelcomeTry struct {
	At    time.Time
	ID    uuid.UUID
	First bool
}

const (
	// pageSize is how many accounts one Keycloak read asks for.
	pageSize = 100
	// pageDelay spaces the page reads, opDelay the Keycloak writes a new row
	// takes (Ensure reads and writes the skyNumber attribute): the realm is
	// not hurried for work that can wait.
	pageDelay = 200 * time.Millisecond
	opDelay   = 50 * time.Millisecond
	// maxEnsuresPerPass and maxWelcomesPerPass bound one pass; the rest is
	// the next pass's.
	maxEnsuresPerPass  = 100
	maxWelcomesPerPass = 25
	// wakeGap is the least time between two passes a wake asks for.
	wakeGap = 30 * time.Second
	// sendTimeout bounds one Welcome post (its token request and its post
	// each have core's SkyNotify client timeout as well).
	sendTimeout = 20 * time.Second
)

// Report is what one pass did. It names nobody.
type Report struct {
	// Locked: another core's pass held the lock, so this one did nothing.
	Locked   bool
	Seen     int
	Created  int
	Assigned int
	// Filled rows had blanks filled and nothing replaced. Updated rows had a
	// value replaced: EmailUpdated of them the e-mail, NameUpdated the first
	// or last name.
	Filled       int
	Updated      int
	EmailUpdated int
	NameUpdated  int
	Welcome      map[mail.WelcomeOutcome]int
	Deferred     int
	Errors       int
}

func (r Report) changed() bool {
	if r.Created+r.Assigned+r.Filled+r.Updated+r.Deferred+r.Errors > 0 {
		return true
	}
	for _, n := range r.Welcome {
		if n > 0 {
			return true
		}
	}
	return false
}

// followed counts a row Follow wrote: what it held before and after.
func (r *Report) followed(before, after Profile) {
	replaced := func(before, after string) bool { return before != "" && before != after }
	email := replaced(before.Email, after.Email)
	name := replaced(before.FirstName, after.FirstName) || replaced(before.LastName, after.LastName)
	if email {
		r.EmailUpdated++
	}
	if name {
		r.NameUpdated++
	}
	if email || name || replaced(before.SchoolEmail, after.SchoolEmail) {
		r.Updated++
	} else {
		r.Filled++
	}
}

// GuestLinker links guest Tickets and certificates to the accounts their
// addresses now are (guestlink.Linker, docs/guest-account-links.md): the
// pass's last step, under its lock. It logs its own failures.
type GuestLinker interface {
	LinkGuests(ctx context.Context)
}

// AddressNotices tells the people whose Primary or Personal e-mail changed
// (securitynotice.Notices, docs/account-security-notices.md): a step of the
// pass, under its lock. It logs its own failures.
type AddressNotices interface {
	TellAddressChanges(ctx context.Context)
}

// Worker runs the sync.
type Worker struct {
	dir      Directory
	accounts Accounts
	rows     Rows
	mailer   Mailer
	config   Config
	logf     func(string, ...any)
	// addresses and guests are the pass's last steps; nil for none.
	addresses AddressNotices
	guests    GuestLinker
	wake      chan struct{}
	// pageDelay, opDelay and wakeGap are the package's; tests shorten them.
	pageDelay, opDelay, wakeGap, sendTimeout time.Duration
	now                                      func() time.Time

	mu          sync.Mutex
	passes      map[string]int64
	changes     map[string]int64
	welcome     map[mail.WelcomeOutcome]int64
	errors      int64
	deferred    int64
	lastSuccess time.Time
}

// New builds the worker. mailer may be nil: the rows and Sky numbers are
// kept and no Welcome mail is sent or marked.
func New(dir Directory, accounts Accounts, rows Rows, mailer Mailer, config Config, logf func(string, ...any)) *Worker {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Worker{
		dir: dir, accounts: accounts, rows: rows, mailer: mailer, config: config, logf: logf,
		wake:      make(chan struct{}, 1),
		pageDelay: pageDelay, opDelay: opDelay, wakeGap: wakeGap, sendTimeout: sendTimeout, now: time.Now,
		passes:  map[string]int64{},
		changes: map[string]int64{},
		welcome: map[mail.WelcomeOutcome]int64{},
	}
}

// SetAddressNotices makes a a step of every pass that read Keycloak.
func (w *Worker) SetAddressNotices(a AddressNotices) { w.addresses = a }

// SetGuestLinker makes l the last step of every pass that read Keycloak.
func (w *Worker) SetGuestLinker(l GuestLinker) { w.guests = l }

// Wake asks for a pass soon (not sooner than wakeGap after the last). It
// never blocks, and a nil worker ignores it.
func (w *Worker) Wake() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run passes once at once, then at every Interval and on a wake, until ctx
// ends; the channel closes when it has stopped.
func (w *Worker) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(w.config.Interval)
		defer ticker.Stop()
		for {
			started := w.now()
			w.pass(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-w.wake:
				if wait := w.wakeGap - w.now().Sub(started); wait > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
				}
			}
		}
	}()
	return done
}

// pass runs Pass and logs and counts it.
func (w *Worker) pass(ctx context.Context) {
	report, err := w.Pass(ctx)
	if ctx.Err() != nil {
		return
	}
	w.record(report, err)
	switch {
	case err != nil:
		w.logf(`{"event":"user_sync_failed","level":"warn","stage":%q,"seen":%d,"errors":%d}`, stageOf(err), report.Seen, report.Errors)
	case report.changed():
		w.logf(`{"event":"user_sync_pass","seen":%d,"created":%d,"sky_number_assigned":%d,"profile_filled":%d,"profile_updated":%d,"email_updated":%d,"name_updated":%d,"welcome_sent":%d,"welcome_refused":%d,"welcome_deferred":%d,"welcome_not_sent":%d,"welcome_unknown":%d,"welcome_expired":%d,"deferred":%d,"errors":%d}`,
			report.Seen, report.Created, report.Assigned, report.Filled, report.Updated, report.EmailUpdated, report.NameUpdated,
			report.Welcome[mail.WelcomeSent], report.Welcome[mail.WelcomeRefused], report.Welcome[mail.WelcomeDeferred], report.Welcome[mail.WelcomeNotSent], report.Welcome[mail.WelcomeUnknown], report.Welcome[mail.WelcomeExpired],
			report.Deferred, report.Errors)
	}
}

// stageError says where a pass stopped; only the stage reaches the log.
type stageError struct {
	stage string
	err   error
}

func (e *stageError) Error() string { return e.stage + ": " + e.err.Error() }
func (e *stageError) Unwrap() error { return e.err }

func stageOf(err error) string {
	var s *stageError
	if errors.As(err, &s) {
		return s.stage
	}
	return "unknown"
}

// Pass runs one pass. It reads all of Keycloak's accounts first (a page that
// cannot be read stops the pass before anything is written), leaves out
// service accounts, and takes the people in the order Keycloak created them,
// so Sky numbers follow sign-up order. For every enabled person it opens a
// missing row and gives a Sky number (Ensure), brings the row's e-mail, names
// and School e-mail to what Keycloak has (Follow), and sends the Welcome mail
// when the person is owed one. A failure on one person is counted and the pass
// goes on. The next pass picks up whatever was left.
func (w *Worker) Pass(ctx context.Context) (Report, error) {
	report := Report{Welcome: map[mail.WelcomeOutcome]int{}}
	release, ok, err := w.rows.Lock(ctx)
	if err != nil {
		return report, &stageError{"lock", err}
	}
	if !ok {
		report.Locked = true
		return report, nil
	}
	defer release()
	// A try that may have reached SkyNotify and is as old as its key there
	// may live ends as expired whatever became of its person (disabled in
	// Keycloak, being erased, no longer owed): the people below are only
	// those the pass would mail, and such a row would otherwise wait for
	// ever.
	expired, err := w.rows.ExpireWelcomeTries(ctx, w.now().Add(-mail.WelcomeKeyLimit))
	if err != nil {
		return report, &stageError{"database", err}
	}
	if expired > 0 {
		report.Welcome[mail.WelcomeExpired] += expired
		outbox.GaveUp(outbox.UserWelcomes, outbox.Expired, expired)
	}
	// Whoever changes a name or an address writes Keycloak first and core
	// after it. A row written since this moment may therefore be newer than
	// the page its person is on: Follow leaves it to the next pass.
	readAt, err := w.rows.Now(ctx)
	if err != nil {
		return report, &stageError{"database", err}
	}
	people, err := w.readAll(ctx)
	if err != nil {
		return report, err
	}
	states := make(map[uuid.UUID]State, len(people))
	for from := 0; from < len(people); from += pageSize {
		ids := make([]uuid.UUID, 0, pageSize)
		for _, p := range people[from:min(from+pageSize, len(people))] {
			ids = append(ids, p.ID)
		}
		got, err := w.rows.States(ctx, ids)
		if err != nil {
			return report, &stageError{"database", err}
		}
		maps.Copy(states, got)
	}
	welcomes := 0
	for _, p := range people {
		if ctx.Err() != nil {
			return report, &stageError{"stopped", ctx.Err()}
		}
		report.Seen++
		if !p.Enabled {
			continue
		}
		st, has := states[p.ID]
		if has && !st.Active {
			continue
		}
		if !has || st.SkyNumber == "" {
			if report.Created+report.Assigned >= maxEnsuresPerPass {
				report.Deferred++
				continue
			}
			u, _, err := w.accounts.Ensure(ctx, p.ID, user.Profile{
				Email: p.Email, FirstName: p.FirstName, LastName: p.LastName, Username: p.Username, SchoolEmail: p.SchoolEmail,
			})
			w.sleep(ctx, w.opDelay)
			if errors.Is(err, user.ErrAccountBlocked) {
				continue
			}
			if err != nil || u.ID != p.ID {
				report.Errors++
				continue
			}
			if has {
				report.Assigned++
			} else {
				report.Created++
			}
			st = State{Email: u.Email, FirstName: u.FirstName, LastName: u.LastName, SchoolEmail: u.SchoolEmail, SkyNumber: u.SkyNumber, Active: true, Welcomed: st.Welcomed}
		}
		if keycloak := profileOf(p).wholeName(st.profile()); keycloak.changes(st.profile()) {
			after, wrote, err := w.rows.Follow(ctx, p.ID, keycloak, readAt)
			if err != nil {
				report.Errors++
				continue
			}
			if wrote {
				report.followed(st.profile(), after)
				st.Email = after.Email
			} else {
				report.Deferred++
			}
		}
		if !w.owed(p, st) {
			continue
		}
		if welcomes >= maxWelcomesPerPass {
			report.Deferred++
			continue
		}
		welcomes++
		if err := w.sendWelcome(ctx, p.ID, &report); err != nil {
			report.Errors++
		}
	}
	if w.addresses != nil && ctx.Err() == nil {
		w.addresses.TellAddressChanges(ctx)
	}
	// A new account, a verified address: the guest Tickets and
	// certificates of its addresses become its own.
	if w.guests != nil && ctx.Err() == nil {
		w.guests.LinkGuests(ctx)
	}
	return report, nil
}

// readAll pages through Keycloak, without service accounts, ordered by when
// Keycloak created each account: an account without a creation time first
// (it is the oldest), ties by id.
func (w *Worker) readAll(ctx context.Context) ([]identity.Person, error) {
	var people []identity.Person
	for first := 0; ; first += pageSize {
		page, err := w.dir.UsersPage(ctx, first, pageSize)
		if err != nil {
			return nil, &stageError{"keycloak", err}
		}
		for _, p := range page {
			if p.ServiceAccount || strings.HasPrefix(p.Username, "service-account-") {
				continue
			}
			people = append(people, p)
		}
		if len(page) < pageSize {
			break
		}
		w.sleep(ctx, w.pageDelay)
	}
	slices.SortStableFunc(people, func(a, b identity.Person) int {
		switch {
		case a.CreatedAt == nil && b.CreatedAt == nil:
		case a.CreatedAt == nil:
			return -1
		case b.CreatedAt == nil:
			return 1
		default:
			if c := a.CreatedAt.Compare(*b.CreatedAt); c != 0 {
				return c
			}
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return people, nil
}

// owed: a mailer is configured, the row is not marked and has an e-mail,
// and Keycloak created the account on or after the cutoff. An account
// without a creation time is older than Keycloak's records of it and owed
// nothing.
func (w *Worker) owed(p identity.Person, st State) bool {
	return w.mailer != nil && !st.Welcomed && st.Email != "" &&
		p.CreatedAt != nil && !p.CreatedAt.Before(w.config.WelcomeSince)
}

// sendWelcome sends, then marks: at least once, never twice. The mail goes
// under its try's Idempotency-Key (mail.WelcomeIdempotencyKey), so
// a try after one that may have gone (no answer, or a crash before the mark)
// gets SkyNotify's first answer instead of a second mail. The row notes its
// first try before the post (welcome_tried_at); the tries go on, a pass
// after a pass, until SkyNotify took the mail or refused it for good, which
// marks the row. A first try that surely left nothing at SkyNotify
// (deferred, not_sent, or a pass stopped before the post) takes its note
// back: a fix days later still sends. Once a first try that may have reached
// SkyNotify is older than mail.WelcomeKeyLimit, the key may be gone there
// and another try could mail twice: the row is marked without one (expired).
//
// The post does not end with the pass: a shutdown would otherwise cut a
// request in flight and leave its outcome unknown. It has its own bound.
func (w *Worker) sendWelcome(ctx context.Context, id uuid.UUID, report *Report) error {
	u, try, ok, err := w.rows.TryWelcome(ctx, id)
	if err != nil || !ok {
		return err
	}
	if !try.First && !w.now().Before(try.At.Add(mail.WelcomeKeyLimit)) {
		report.Welcome[mail.WelcomeExpired]++
		outbox.GaveUp(outbox.UserWelcomes, outbox.Expired, 1)
		return w.markWelcome(ctx, id)
	}
	if ctx.Err() != nil {
		return w.forgetTry(ctx, id, try)
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.sendTimeout)
	outcome := w.mailer.Welcome(sendCtx, mail.WelcomeIdempotencyKey(try.ID), u)
	cancel()
	report.Welcome[outcome]++
	switch outcome {
	case mail.WelcomeRefused:
		outbox.GaveUp(outbox.UserWelcomes, outbox.Refused, 1)
		return w.markWelcome(ctx, id)
	case mail.WelcomeSent:
		return w.markWelcome(ctx, id)
	case mail.WelcomeDeferred, mail.WelcomeNotSent:
		return w.forgetTry(ctx, id, try)
	}
	// unknown: the try stays; the next pass sends again under the same key.
	return nil
}

// markWelcome marks the row welcomed. Not with ctx: a pass cut short after
// the post still marks; a mark that fails is the next pass's, whose try gets
// SkyNotify's first answer.
func (w *Worker) markWelcome(ctx context.Context, id uuid.UUID) error {
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return w.rows.MarkWelcome(markCtx, id)
}

// forgetTry takes back a first try this pass noted; an earlier one stays (it
// may have reached SkyNotify). Not with ctx: a pass cut short still takes it
// back.
func (w *Worker) forgetTry(ctx context.Context, id uuid.UUID, try WelcomeTry) error {
	if !try.First {
		return nil
	}
	forgetCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return w.rows.ForgetWelcomeTry(forgetCtx, id, try.At)
}

func (w *Worker) sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (w *Worker) record(report Report, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case err != nil:
		w.passes["failed"]++
	case report.Locked:
		w.passes["locked"]++
	default:
		w.passes["ok"]++
		w.lastSuccess = w.now()
	}
	w.changes["created"] += int64(report.Created)
	w.changes["sky_number_assigned"] += int64(report.Assigned)
	w.changes["profile_filled"] += int64(report.Filled)
	w.changes["profile_updated"] += int64(report.Updated)
	for outcome, n := range report.Welcome {
		w.welcome[outcome] += int64(n)
	}
	w.errors += int64(report.Errors)
	w.deferred += int64(report.Deferred)
}

// Prometheus is the sync's counters in Prometheus' text format. No person
// appears. A nil worker (the sync off) reports enabled 0.
func (w *Worker) Prometheus() string {
	var out strings.Builder
	if w == nil {
		out.WriteString("# TYPE skylab_user_sync_enabled gauge\nskylab_user_sync_enabled 0\n")
		return out.String()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out.WriteString("# TYPE skylab_user_sync_enabled gauge\nskylab_user_sync_enabled 1\n")
	welcomeOn := 0
	if w.mailer != nil {
		welcomeOn = 1
	}
	fmt.Fprintf(&out, "# TYPE skylab_user_sync_welcome_enabled gauge\nskylab_user_sync_welcome_enabled %d\n", welcomeOn)
	out.WriteString("# TYPE skylab_user_sync_passes_total counter\n")
	for _, result := range []string{"ok", "locked", "failed"} {
		fmt.Fprintf(&out, "skylab_user_sync_passes_total{result=%q} %d\n", result, w.passes[result])
	}
	out.WriteString("# TYPE skylab_user_sync_accounts_total counter\n")
	for _, change := range []string{"created", "sky_number_assigned", "profile_filled", "profile_updated"} {
		fmt.Fprintf(&out, "skylab_user_sync_accounts_total{change=%q} %d\n", change, w.changes[change])
	}
	out.WriteString("# TYPE skylab_user_sync_welcome_total counter\n")
	for _, outcome := range mail.WelcomeOutcomes {
		fmt.Fprintf(&out, "skylab_user_sync_welcome_total{outcome=%q} %d\n", outcome, w.welcome[outcome])
	}
	fmt.Fprintf(&out, "# TYPE skylab_user_sync_errors_total counter\nskylab_user_sync_errors_total %d\n", w.errors)
	fmt.Fprintf(&out, "# TYPE skylab_user_sync_deferred_total counter\nskylab_user_sync_deferred_total %d\n", w.deferred)
	last := int64(0)
	if !w.lastSuccess.IsZero() {
		last = w.lastSuccess.Unix()
	}
	fmt.Fprintf(&out, "# TYPE skylab_user_sync_last_success_timestamp_seconds gauge\nskylab_user_sync_last_success_timestamp_seconds %d\n", last)
	return out.String()
}
