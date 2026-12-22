package teaminvite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

const (
	// The queue's times are the membership mail's (internal/teammail).
	giveUpAfter  = teammail.GiveUpAfter
	lease        = 2 * time.Minute
	retryFirst   = teammail.RetryFirst
	retryMax     = 30 * time.Minute
	sendTimeout  = 45 * time.Second
	writeTimeout = 5 * time.Second
	maxSends     = 200
	// pollInterval is how often the worker looks at the queue.
	pollInterval = 15 * time.Second
	// ExpiryInterval is how often Maintain ends the invitations whose last
	// day has passed: their addresses go within the hour.
	ExpiryInterval = time.Hour
	dateLayout     = "02.01.2006"
)

func backoff(failures int) time.Duration {
	wait := retryFirst
	for i := 1; i < failures && wait < retryMax; i++ {
		wait *= 2
	}
	return min(wait, retryMax)
}

// Pass drops the mails past 72 hours, then sends the due ones until none is
// due. A failed send waits for its backoff; the error is the store's.
func (s *Service) Pass(ctx context.Context) error {
	store := s.config.Store
	expired, err := store.DropMailsBefore(ctx, s.now().Add(-giveUpAfter))
	if err != nil {
		return err
	}
	s.counts.mail(mailExpired, expired)
	outbox.GaveUp(outbox.TeamInvitations, outbox.Expired, expired)
	for range maxSends {
		m, err := store.ClaimMail(ctx, s.now(), lease)
		if err != nil || m == nil {
			return err
		}
		outcome := s.deliver(ctx, *m)
		if outcome == "" {
			return ctx.Err()
		}
		s.counts.mail(outcome, 1)
		if outcome == mailRejected {
			outbox.GaveUp(outbox.TeamInvitations, outbox.Refused, 1)
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		now := s.now()
		switch outcome {
		case mailFailed:
			err = store.RetryMail(writeCtx, *m, now.Add(backoff(m.Attempts+1)))
		case mailSent:
			err = store.CompleteMail(writeCtx, *m, &now)
		case mailSkippedTeamGone:
			err = store.Void(writeCtx, m.ID, now)
		default:
			err = store.CompleteMail(writeCtx, *m, nil)
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// deliver sends one mail and names the outcome; "" when the worker is
// stopping and the lease will run out.
func (s *Service) deliver(parent context.Context, m Mail) string {
	ctx, cancel := context.WithTimeout(parent, sendTimeout)
	defer cancel()
	failed := func() string {
		if parent.Err() != nil {
			return ""
		}
		return mailFailed
	}
	group, err := s.config.Groups.GetGroup(ctx, m.GroupID.String())
	if errors.Is(err, identity.ErrNotFound) {
		return mailSkippedTeamGone
	}
	if err != nil {
		return failed()
	}
	name := s.config.People.DisplayName(ctx, m.InviterID)
	key, digest, err := newDeclineKey()
	if err != nil {
		return failed()
	}
	// Written last, before the send: an invitation taken back meanwhile
	// sends nothing. A try whose answer was lost may have gone; the next
	// one's key replaces its.
	open, err := s.config.Store.SetDeclineToken(ctx, m, digest)
	if err != nil {
		return failed()
	}
	if !open {
		return mailSkippedClosed
	}
	center := s.config.Settings.AccountCenterURL
	err = s.config.Mail.TeamInvitation(ctx, m.Email, mail.TeamInvitation{
		InviterName: name, TeamName: teammail.GroupName(group), ExpiresAt: m.ExpiresAt.In(istanbul).Format(dateLayout),
		InvitationsURL: center + "/davetler",
		// After the "#": no server or proxy ever logs the key.
		DeclineURL: center + "/davet/reddet#t=" + key,
		NoticeURL:  s.config.Settings.NoticeURL, YTULogin: identity.IsSchoolDomain(m.Email),
	})
	var refused *mail.SendError
	switch {
	case err == nil:
		return mailSent
	case errors.As(err, &refused) && refused.Permanent():
		return mailRejected
	}
	return failed()
}

// newDeclineKey is a decline link's key, 32 random bytes in unpadded
// base64url, and the SHA-256 of that text, the only form core keeps
// (DeclineDigest).
func newDeclineKey() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	return key, DeclineDigest(key), nil
}

// DeclineDigest is how team_invitations.decline_token_sha256 holds a decline
// link's key.
func DeclineDigest(key string) []byte {
	digest := sha256.Sum256([]byte(key))
	return digest[:]
}

// Work sends the mails until ctx is cancelled: a pass at once and every
// pollInterval. The channel closes once it has stopped. Off, it starts
// nothing.
func (s *Service) Work(ctx context.Context) <-chan struct{} {
	if !s.Enabled() {
		done := make(chan struct{})
		close(done)
		return done
	}
	return loop(ctx, pollInterval, func() {
		if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			s.logf("team invitation mail: queue: %s", errorCode(err))
		}
	})
}

// Maintain ends the invitations whose last day has passed, at once and every
// interval until ctx is cancelled, whether or not the invitations are on: an
// address never outlives its invitation. Every replica may run it.
func (s *Service) Maintain(ctx context.Context, interval time.Duration) <-chan struct{} {
	return loop(ctx, interval, func() {
		n, err := s.config.Store.Expire(ctx, s.now())
		switch {
		case err != nil && ctx.Err() == nil:
			s.logf("team invitations: expiry: %s", errorCode(err))
		case n > 0:
			s.logf("team invitations: %d expired", n)
		}
	})
}

func loop(ctx context.Context, interval time.Duration, pass func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			pass()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
