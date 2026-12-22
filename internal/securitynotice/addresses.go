package securitynotice

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

const (
	addressPage = 500
	// maxTold bounds the people one comparison tells. More at once is a
	// change of the realm (a migration, an attribute core no longer
	// reads), not of so many people's accounts.
	maxTold = 50
	// holdFor is how long an administrator's change through core is held
	// from the comparison while it is being written.
	holdFor = 2 * time.Minute
)

// record is what account_security_addresses holds of a person's addresses:
// the Primary e-mail, which a notice may go to, and a digest of the Personal
// one, which is only compared.
type record struct {
	primary        string
	personalDigest string
}

func recordOf(person uuid.UUID, a identity.AccountAddresses) record {
	r := record{primary: identity.NormalizeAddress(a.Primary)}
	if personal := identity.NormalizeAddress(a.Personal); personal != "" {
		sum := sha256.Sum256([]byte(person.String() + "|" + personal))
		r.personalDigest = hex.EncodeToString(sum[:])
	}
	return r
}

// changeTo is what a person whose addresses went from r to after is told.
func (r record) changeTo(after record) change {
	primary := r.primary != after.primary
	switch {
	case r.personalDigest == after.personalDigest:
		return primaryEmailChanged
	case r.personalDigest == "" && primary:
		return primaryChangedPersonalAdded
	case r.personalDigest == "":
		return personalEmailAdded
	case after.personalDigest == "" && primary:
		return primaryChangedPersonalRemove
	case after.personalDigest == "":
		return personalEmailRemoved
	case primary:
		return primaryAndPersonalChanged
	}
	return personalEmailChanged
}

// addressChange is one person whose addresses are not the recorded ones.
type addressChange struct {
	person        uuid.UUID
	before, after record
	// quiet is why the person is not told: a sign-up, or a disabled
	// account, whose old address still is. Empty when they are.
	quiet reason
}

// tells reports whether somebody is told c: the person, or the address a
// disabled account's Primary e-mail was.
func (c addressChange) tells() bool {
	return c.quiet == "" || c.quiet == disabled && c.before.primary != c.after.primary
}

// TellAddressChanges compares every account's Primary and Personal e-mail
// with the ones recorded and tells the people whose changed. It is a step of
// the user sync's pass, under its lock (usersync.AddressNotices): Keycloak's
// events say that an account changed, not what its addresses were. A person
// core has no record of is recorded and not told, so the first comparison
// tells nobody.
func (n *Notices) TellAddressChanges(ctx context.Context) {
	if err := n.compare(ctx); err != nil && ctx.Err() == nil {
		n.comparisonFailed()
		n.logf("WARN account security notices: the e-mail addresses were not compared (%s)", errorClass(err))
	}
}

func (n *Notices) compare(ctx context.Context) error {
	var started time.Time
	var last *time.Time
	if err := n.pool.QueryRow(ctx, `SELECT now(), (SELECT finished_at FROM account_security_comparison)`).Scan(&started, &last); err != nil {
		return err
	}
	if last != nil {
		n.comparisonEnded(*last)
	}
	var changes []addressChange
	for first := 0; ; first += addressPage {
		page, err := n.directory.AddressHoldersPage(ctx, first, addressPage)
		if err != nil {
			return errKeycloak
		}
		found, err := n.compared(ctx, page.Holders)
		if err != nil {
			return err
		}
		changes = append(changes, found...)
		if page.Rows < addressPage {
			break
		}
	}
	told := 0
	for _, c := range changes {
		if c.tells() {
			told++
		}
	}
	var silent reason
	switch {
	case last == nil || started.Sub(*last) >= maxAge:
		silent = tooOld
	case told > maxTold:
		silent = massChange
		n.logf("WARN account security notices: the addresses of %d people changed at once: recorded, nobody told", told)
	}
	for _, c := range changes {
		if err := n.addressesChanged(ctx, c, silent, started); err != nil {
			return err
		}
	}
	var ended time.Time
	if err := n.pool.QueryRow(ctx, `
		INSERT INTO account_security_comparison (finished_at) VALUES (now())
		ON CONFLICT (only_row) DO UPDATE SET finished_at = EXCLUDED.finished_at
		RETURNING finished_at`).Scan(&ended); err != nil {
		return err
	}
	n.comparisonEnded(ended)
	return nil
}

// errKeycloak stands for Keycloak's own error, whose text may name a person.
var errKeycloak = errors.New("keycloak")

// compared records the holders core has no record of and answers the ones
// whose addresses are not the recorded ones. A holder without an active core
// account is left out: the user sync opens it, or it is being erased. Every
// write of a record locks the users row, so none outlives an erasure.
func (n *Notices) compared(ctx context.Context, holders []identity.AddressHolder) ([]addressChange, error) {
	ids := make([]uuid.UUID, 0, len(holders))
	for _, h := range holders {
		if !h.ServiceAccount {
			ids = append(ids, h.ID)
		}
	}
	rows, err := n.pool.Query(ctx, `
		SELECT u.id, a.primary_email, a.personal_email_digest
		FROM users u LEFT JOIN account_security_addresses a ON a.user_id = u.id
		WHERE u.id = ANY($1::uuid[]) AND u.account_state = 'active'`, ids)
	if err != nil {
		return nil, err
	}
	recorded := make(map[uuid.UUID]*record, len(ids))
	var id uuid.UUID
	var primary, personal *string
	if _, err := pgx.ForEachRow(rows, []any{&id, &primary, &personal}, func() error {
		recorded[id] = nil
		if primary != nil && personal != nil {
			recorded[id] = &record{*primary, *personal}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var changes []addressChange
	var newIDs []uuid.UUID
	var newPrimaries, newPersonals []string
	for _, h := range holders {
		before, active := recorded[h.ID]
		if !active || h.ServiceAccount {
			continue
		}
		after := recordOf(h.ID, identity.AccountAddresses{Primary: h.Email, Personal: h.PersonalEmail})
		switch {
		case before == nil:
			newIDs = append(newIDs, h.ID)
			newPrimaries = append(newPrimaries, after.primary)
			newPersonals = append(newPersonals, after.personalDigest)
		case *before != after:
			c := addressChange{person: h.ID, before: *before, after: after}
			switch {
			case signingUp(h.CreatedAt, n.now()):
				c.quiet = signUp
			case !h.Enabled:
				c.quiet = disabled
			}
			changes = append(changes, c)
		}
	}
	if len(newIDs) > 0 {
		if _, err := n.pool.Exec(ctx, `
			INSERT INTO account_security_addresses (user_id, primary_email, personal_email_digest)
			SELECT p.id, p.primary_email, p.personal FROM unnest($1::uuid[], $2::text[], $3::text[]) AS p (id, primary_email, personal)
			JOIN users u ON u.id = p.id AND u.account_state = 'active'
			FOR SHARE OF u
			ON CONFLICT (user_id) DO NOTHING`, newIDs, newPrimaries, newPersonals); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

// addressesChanged records one person's new addresses and, in the same
// transaction, queues what they are told, unless silent says why nobody is.
// A record written since the comparison started, or held by an
// administrator's change, is newer than what the comparison read: the next
// one sees it.
func (n *Notices) addressesChanged(ctx context.Context, c addressChange, silent reason, started time.Time) error {
	return pgx.BeginFunc(ctx, n.pool, func(tx pgx.Tx) error {
		// The users row first, as an erasure takes them.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR SHARE`, c.person); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE account_security_addresses
			SET primary_email = $2, personal_email_digest = $3, recorded_at = now(), held_until = NULL
			WHERE user_id = $1 AND primary_email = $4 AND personal_email_digest = $5
			  AND recorded_at < $6 AND (held_until IS NULL OR held_until <= now())`,
			c.person, c.after.primary, c.after.personalDigest, c.before.primary, c.before.personalDigest, started)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		now := n.now()
		switch why := cmp.Or(silent, c.quiet); why {
		case "":
			if err := n.queue(ctx, tx, notice{person: c.person, change: c.before.changeTo(c.after), at: now}); err != nil {
				return err
			}
		case disabled:
			n.notTold(why)
		default:
			n.notTold(why)
			return nil
		}
		return n.queuePrevious(ctx, tx, c.person, c.before, c.after, now)
	})
}

// queuePrevious tells the address the Primary e-mail was, when it changed.
// Not when core does not know it, nor when it is the club's: that box is
// shared, and no account mail goes there.
func (n *Notices) queuePrevious(ctx context.Context, tx pgx.Tx, person uuid.UUID, before, after record, at time.Time) error {
	switch {
	case before.primary == after.primary:
		return nil
	case before.primary == "":
		n.notTold(previousUnknown)
		return nil
	case identity.IsClubDomain(before.primary):
		n.notTold(previousShared)
		return nil
	}
	return n.queue(ctx, tx, notice{person: person, change: primaryEmailChanged, previous: before.primary, at: at})
}

// HoldAddresses keeps the comparison from telling the change of person's
// addresses that an administrator is about to write through core. It ends
// with AccountChanged, or by itself: a change that was made and not told is
// then found by the comparison.
func (n *Notices) HoldAddresses(ctx context.Context, person uuid.UUID, held identity.AccountAddresses) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	r := recordOf(person, held)
	if _, err := n.pool.Exec(ctx, `
		INSERT INTO account_security_addresses (user_id, primary_email, personal_email_digest, held_until)
		SELECT id, $2, $3, now() + make_interval(secs => $4) FROM users WHERE id = $1 AND account_state = 'active' FOR SHARE
		ON CONFLICT (user_id) DO UPDATE SET held_until = EXCLUDED.held_until`,
		person, r.primary, r.personalDigest, holdFor.Seconds()); err != nil {
		n.logf("WARN account security notices: an administrator's change was not held (%s)", errorClass(err))
	}
}

// recorded answers what core has recorded of person's addresses, or otherwise
// without a record. The row is locked until tx ends: a comparison that is
// telling a change of them is waited for.
func (n *Notices) recorded(ctx context.Context, tx pgx.Tx, person uuid.UUID, otherwise record) (record, error) {
	var r record
	err := tx.QueryRow(ctx, `
		SELECT primary_email, personal_email_digest FROM account_security_addresses WHERE user_id = $1 FOR UPDATE`,
		person).Scan(&r.primary, &r.personalDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return otherwise, nil
	}
	return r, err
}

// record writes person's addresses in tx and ends the hold on them.
func (n *Notices) record(ctx context.Context, tx pgx.Tx, person uuid.UUID, r record) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO account_security_addresses (user_id, primary_email, personal_email_digest)
		SELECT id, $2, $3 FROM users WHERE id = $1 AND account_state = 'active' FOR SHARE
		ON CONFLICT (user_id) DO UPDATE SET primary_email = EXCLUDED.primary_email,
			personal_email_digest = EXCLUDED.personal_email_digest, recorded_at = now(), held_until = NULL`,
		person, r.primary, r.personalDigest)
	return err
}
