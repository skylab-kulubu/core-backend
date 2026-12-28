package commpref

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// AddressClosureTimeout is the most the screen waits for the sender's answer,
// the reading of the person's addresses included.
const AddressClosureTimeout = time.Second

// AddressClosures is the sender's record of the addresses News mail was closed
// to from a mail's own link (mail.SkyNotify). It is the only record of them:
// core asks, and keeps nothing.
type AddressClosures interface {
	// NewsAddressClosure is when News mail was last closed to the account
	// whose mail goes to primary and whose other verified addresses are others;
	// zero while it is open.
	NewsAddressClosure(ctx context.Context, primary string, others []string) (time.Time, error)
}

// AddressReader reads a person's own addresses (identity.AccountDirectory).
type AddressReader interface {
	AccountUser(ctx context.Context, id uuid.UUID) (identity.AccountUser, error)
	LinkedIdentities(ctx context.Context, id uuid.UUID) ([]identity.LinkedIdentity, error)
}

type addressClosures struct {
	accounts    AddressReader
	sender      AddressClosures
	ytuProvider string
	logf        func(string, ...any)
}

// SetAddressClosures makes the screen show a News switch off while the
// person's address is closed at the sender; without it the screen shows their
// choices alone. ytuProvider is the YTÜ identity provider's alias.
func (s *Service) SetAddressClosures(accounts AddressReader, sender AddressClosures, ytuProvider string, logf func(string, ...any)) {
	s.closures = &addressClosures{accounts: accounts, sender: sender, ytuProvider: ytuProvider, logf: logf}
}

// addressClosed asks when News mail was last closed to person's own
// addresses, beside the reads the screen needs anyway. The answer waits for
// it, AddressClosureTimeout at most; zero when it is open or not known: the
// screen is then the person's choices alone.
func (s *Service) addressClosed(ctx context.Context, person uuid.UUID) (answer func() time.Time) {
	if s.closures == nil {
		return func() time.Time { return time.Time{} }
	}
	ctx, cancel := context.WithTimeout(ctx, AddressClosureTimeout)
	read := make(chan time.Time, 1)
	go func() {
		defer cancel()
		at, err := s.closures.read(ctx, person)
		if err != nil {
			// The error's text could name an address, so it is left out.
			s.closures.logf(`{"event":"news_address_closure_unknown","level":"warn","timeout":%t}`, ctx.Err() != nil)
			at = time.Time{}
		}
		read <- at
	}()
	return func() time.Time {
		select {
		case at := <-read:
			return at
		case <-ctx.Done():
			// The read cancels ctx after it answered, too.
			select {
			case at := <-read:
				return at
			default:
				return time.Time{}
			}
		}
	}
}

func (c *addressClosures) read(ctx context.Context, person uuid.UUID) (time.Time, error) {
	account, err := c.accounts.AccountUser(ctx, person)
	if err != nil {
		return time.Time{}, err
	}
	primary := identity.NormalizeAddress(account.Email)
	if primary == "" || !account.EmailVerified {
		// No News mail goes to an address that is not proven.
		return time.Time{}, nil
	}
	links, err := c.accounts.LinkedIdentities(ctx, person)
	if err != nil {
		return time.Time{}, err
	}
	others := []string{}
	for _, address := range identity.ProvenAddresses(account, links, c.ytuProvider) {
		if address != primary {
			others = append(others, address)
		}
	}
	return c.sender.NewsAddressClosure(ctx, primary, others)
}

// closeNews turns off the News switches of out that are on, but whose mail the
// address record keeps back: closed at closedAt, and not turned on by the
// person since (turnedOnAt, the time the audience gives the sender). The
// person's choice stays in Explicit, the master switch as it is.
func closeNews(out *Screen, settings []Setting, closedAt time.Time) {
	if closedAt.IsZero() {
		return
	}
	apply := func(cells ChannelCells, c Category) {
		cell, ok := cells[ChannelEmail]
		if !ok || !cell.Enabled || turnedOnAt(settings, []string{c.String()}).After(closedAt) {
			return
		}
		cell.Enabled, cell.Effective, cell.From = false, false, ""
		cells[ChannelEmail] = cell
	}
	apply(out.Club.Duyuru, Club(KindAnnouncement))
	apply(out.Club.Haber, Club(KindNews))
	var teams func(rows []TeamRow)
	teams = func(rows []TeamRow) {
		for _, row := range rows {
			apply(row.Kinds.Duyuru, Team(row.GroupID, KindAnnouncement))
			apply(row.Kinds.Haber, Team(row.GroupID, KindNews))
			teams(row.Children)
		}
	}
	teams(out.Teams)
	teams(out.Following)
}
