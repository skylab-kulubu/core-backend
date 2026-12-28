// Package securitynotice tells a person that their account changed: their
// password, a passkey, an authenticator app, a linked sign-in account or an
// e-mail address, whether they changed it or an administrator did
// (docs/account-security-notices.md).
//
// A change reaches it one of four ways: an event of Keycloak's
// (CredentialChanged, SignInAccountChanged), the user sync's comparison of the addresses
// (TellAddressChanges), core's own administrator writes (AccountChanged) and
// an administrator's in Keycloak's console (ConsoleChanged). Each queues a
// mail_outbox row of kind security_notice, which DeliverMail sends.
package securitynotice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/keycloakevents"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/events"
)

const (
	// signUpWindow is how long after an account was opened its changes are
	// part of the sign-up and not told.
	signUpWindow = 15 * time.Minute
	// maxAge is the oldest change told.
	maxAge = 24 * time.Hour
)

// Directory reads accounts from Keycloak.
type Directory interface {
	AccountUser(ctx context.Context, id uuid.UUID) (identity.AccountUser, error)
	AddressHoldersPage(ctx context.Context, first, max int) (identity.AddressHolderPage, error)
}

// Notices queues the notices and sends them.
type Notices struct {
	pool      *pgxpool.Pool
	directory Directory
	sky       *mail.SkyNotify
	on        bool
	logf      func(string, ...any)
	now       func() time.Time
	istanbul  *time.Location
	counters
}

// New needs everything it takes; the error says what is missing. on is
// whether changes are told; off, the notices queued before are still sent.
// Only the metrics read it: the caller does not register what tells.
func New(pool *pgxpool.Pool, directory Directory, sky *mail.SkyNotify, on bool, logf func(string, ...any)) (*Notices, error) {
	switch {
	case pool == nil:
		return nil, errors.New("no database")
	case directory == nil:
		return nil, errors.New("Keycloak is not configured")
	case sky == nil || sky.URLMissing || strings.TrimSpace(sky.BaseURL) == "" || sky.Tokens == nil:
		return nil, errors.New("SkyNotify is not configured")
	}
	istanbul, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		return nil, err
	}
	return &Notices{pool: pool, directory: directory, sky: sky, on: on, logf: logf, now: time.Now, istanbul: istanbul}, nil
}

// credentialChanges are what a credential event is told as, by the
// credential's type: added (or, for a password, set) and removed.
var credentialChanges = map[string]struct{ added, removed change }{
	keycloakevents.CredentialPassword:    {added: passwordSet},
	keycloakevents.CredentialOTP:         {authenticatorAdded, authenticatorRemoved},
	keycloakevents.CredentialPasskey:     {passkeyAdded, passkeyRemoved},
	keycloakevents.CredentialSecurityKey: {securityKeyAdded, securityKeyRemoved},
}

// CredentialChanged queues, in the event's transaction tx, what a credential
// event of at says about person. A repeat of the event never gets here
// (consumed_events). No error names the person.
func (n *Notices) CredentialChanged(ctx context.Context, tx pgx.Tx, person uuid.UUID, credential string, removed bool, at time.Time) error {
	what := credentialChanges[credential].added
	if removed {
		what = credentialChanges[credential].removed
	}
	if what == "" {
		n.notTold(otherCredential)
		return nil
	}
	return n.eventFound(ctx, tx, person, what, at)
}

// SignInAccountChanged queues, in the event's transaction tx, that a sign-in
// account of an identity provider was linked to person's account, or removed.
// A repeat of the event never gets here (consumed_events). No error names the
// person.
func (n *Notices) SignInAccountChanged(ctx context.Context, tx pgx.Tx, person uuid.UUID, removed bool, at time.Time) error {
	what := signInAccountLinked
	if removed {
		what = signInAccountRemoved
	}
	return n.eventFound(ctx, tx, person, what, at)
}

// eventFound queues what a user event of at says; one without a time is now's.
func (n *Notices) eventFound(ctx context.Context, tx pgx.Tx, person uuid.UUID, what change, at time.Time) error {
	if at.IsZero() {
		at = n.now()
	}
	return n.queueFound(ctx, tx, notice{person: person, change: what, at: at})
}

// The admin events ConsoleChanged has told, in consumed_events.
const (
	consoleConsumer = "core.console-audit"
	consoleSource   = "/keycloak/admin-events"
)

// ConsoleChanged queues what an administrator changed on person's account in
// Keycloak's console, by the admin event of at with that id. The same event
// again changes nothing, whichever core reads it, and is answered true. No
// error names the person.
func (n *Notices) ConsoleChanged(ctx context.Context, event string, person uuid.UUID, what identity.AccountChange, at time.Time) (again bool, err error) {
	return events.NewPostgres(n.pool).Consume(ctx, consoleConsumer, consoleSource, event, func(tx pgx.Tx) error {
		return n.queueFound(ctx, tx, notice{person: person, change: change(what), at: at})
	})
}

// queueFound queues w, a change Keycloak told of after it was made, unless it
// is too old, belongs to a sign-up or is nobody's.
func (n *Notices) queueFound(ctx context.Context, tx pgx.Tx, w notice) error {
	if n.now().Sub(w.at) > maxAge {
		n.notTold(tooOld)
		return nil
	}
	account, err := n.directory.AccountUser(ctx, w.person)
	switch {
	case errors.Is(err, identity.ErrNotFound):
		n.notTold(noAccount)
		return nil
	case err != nil:
		return errors.New("the account could not be read from Keycloak")
	case account.ServiceAccount:
		n.notTold(noAccount)
		return nil
	case signingUp(account.CreatedAt, w.at):
		n.notTold(signUp)
		return nil
	}
	return n.queue(ctx, tx, w)
}

// signingUp reports whether a change of at belongs to the sign-up of an
// account opened at created.
func signingUp(created *time.Time, at time.Time) bool {
	return created != nil && at.Before(created.Add(signUpWindow))
}

// AccountChanged queues what an administrator changed on person's account
// through core, after the change is made. With addresses it also records the
// ones they changed, so that the comparison does not tell them again. It does
// not follow the request's end: the change is made.
func (n *Notices) AccountChanged(ctx context.Context, person uuid.UUID, what identity.AccountChange, addresses *identity.AddressChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	err := pgx.BeginFunc(ctx, n.pool, func(tx pgx.Tx) error {
		now := n.now()
		if err := n.queue(ctx, tx, notice{person: person, change: change(what), at: now}); err != nil {
			return err
		}
		if addresses == nil {
			return nil
		}
		before, after := recordOf(person, addresses.Before), recordOf(person, addresses.After)
		recorded, err := n.recorded(ctx, tx, person, before)
		if err != nil {
			return err
		}
		if err := n.queuePrevious(ctx, tx, person, before, after, now); err != nil {
			return err
		}
		// Keycloak may already have held a change of the person's own that
		// the comparison has not told: the address before that one is told
		// here, and what the administrator left alone stays as recorded, for
		// the comparison to tell.
		if before.primary != after.primary {
			if recorded.primary != "" && recorded.primary != before.primary {
				if err := n.queuePrevious(ctx, tx, person, recorded, after, now); err != nil {
					return err
				}
			}
			recorded.primary = after.primary
		}
		if before.personalDigest != after.personalDigest {
			recorded.personalDigest = after.personalDigest
		}
		return n.record(ctx, tx, person, recorded)
	})
	if err != nil {
		n.notTold(notQueued)
		n.logf("ERROR account security notices: an administrator's change was not queued (%s)", errorClass(err))
	}
}

// writeTimeout bounds what an administrator's request waits for a notice.
const writeTimeout = 5 * time.Second

// notice is an account_security_notices row.
type notice struct {
	person uuid.UUID
	change change
	// previous is the address the Primary e-mail was, on the notice that
	// goes to it.
	previous string
	at       time.Time
}

// queue writes the notice and its mail_outbox row in tx. A person whose
// account core has closed for erasure, or erased, gets none: the lock waits
// for an erasure under way, and one that comes later deletes the notice.
func (n *Notices) queue(ctx context.Context, tx pgx.Tx, w notice) error {
	var state user.AccountState
	err := tx.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1 FOR SHARE`, w.person).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && state != user.AccountActive {
		n.notTold(noAccount)
		return nil
	}
	id := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO account_security_notices (id, user_id, change, previous_email, occurred_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5)`, id, w.person, string(w.change), w.previous, w.at); err != nil {
		return err
	}
	if _, err := mailoutbox.Enqueue(ctx, tx, mailoutbox.KindSecurityNotice, id); err != nil {
		return err
	}
	n.count(w.mailType(), queued)
	return nil
}

func (w notice) mailType() string {
	if w.previous != "" {
		return mail.PrimaryEmailChangedType
	}
	return mail.SecurityAlertType
}

// timeLayout is the templates' OccurredAt, in Istanbul's time.
const timeLayout = "02.01.2006 15:04"

// DeliverMail sends the notice ref (mailoutbox.Deliverer). The account is
// read when it is sent: SkyNotify takes no Notification for a disabled one,
// so such a person gets the e-mail alone.
func (n *Notices) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	typ, err := n.deliver(ctx, ref, key)
	var answer *mail.SendError
	switch {
	case err == nil, errors.As(err, &answer) && answer.KeyReused():
		n.count(typ, sent)
	case errors.Is(err, mailoutbox.ErrNothingToSend), errors.Is(err, mail.ErrTemplateUnconfigured):
		n.count(typ, skipped)
	default:
		n.count(typ, failed)
	}
	return err
}

func (n *Notices) deliver(ctx context.Context, ref uuid.UUID, key string) (typ string, err error) {
	typ = mail.SecurityAlertType
	var w notice
	var state user.AccountState
	err = n.pool.QueryRow(ctx, `
		SELECT n.user_id, n.change, COALESCE(n.previous_email, ''), n.occurred_at, COALESCE(u.account_state, $2)
		FROM account_security_notices n LEFT JOIN users u ON u.id = n.user_id
		WHERE n.id = $1`, ref, string(user.AccountActive)).Scan(&w.person, &w.change, &w.previous, &w.at, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return typ, mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return typ, err
	}
	typ = w.mailType()
	if state != user.AccountActive {
		return typ, mailoutbox.ErrNothingToSend
	}
	account, err := n.directory.AccountUser(ctx, w.person)
	if errors.Is(err, identity.ErrNotFound) {
		return typ, mailoutbox.ErrNothingToSend
	}
	if err != nil {
		// Keycloak's text may name the person.
		return typ, errors.New("the account could not be read from Keycloak")
	}
	out := mail.SecurityNotice{
		Type: typ, Person: w.person, Closed: !account.Enabled, Email: w.previous,
		Variables: map[string]string{"OccurredAt": w.at.In(n.istanbul).Format(timeLayout)},
	}
	if w.previous != "" {
		out.Variables["OldEmail"] = w.previous
		return typ, n.sky.SecurityNotice(ctx, key, out)
	}
	text, ok := texts[w.change]
	if !ok {
		return typ, mailoutbox.ErrNothingToSend
	}
	out.Variables["EventTitle"], out.Variables["EventDetail"] = text.title, text.detail
	if out.Closed {
		// SkyNotify's own rule for a person it writes to: a proven address.
		if account.Email == "" || !account.EmailVerified {
			return typ, mailoutbox.ErrNothingToSend
		}
		out.Email = account.Email
	}
	return typ, n.sky.SecurityNotice(ctx, key, out)
}

// errorClass names a failure without its text, which may quote a value.
func errorClass(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "sqlstate " + pgErr.Code
	}
	return fmt.Sprintf("%T", err)
}
