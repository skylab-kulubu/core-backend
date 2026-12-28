package accessreview

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

const (
	// PanelPath is the panel's page of the reviews, under Config.PanelURL.
	PanelPath = "/access-reviews"
	// mailLimit is how long a mail is tried: SkyNotify may have forgotten
	// its key after that, and a try could mail twice.
	mailLimit = mailoutbox.MailKeyLimit
	mailLease = 2 * time.Minute
	mailFirst = time.Minute
	mailMax   = 30 * time.Minute
	// mailEvery is how often the queue is looked at.
	mailEvery = time.Minute
	keyPrefix = "core-access-review:"
	dayLayout = "02.01.2006"
)

// Send drops the mails nobody took in time and sends the due ones, until
// none is due. One that failed waits longer each time.
func (s *Service) Send(ctx context.Context) error {
	dropped, err := s.config.Store.DropMails(ctx, s.now().Add(-mailLimit))
	if err != nil {
		return err
	}
	for notice, n := range dropped {
		s.logf("access reviews: WARN notice=%s mails given up=%d", notice, n)
		s.mailed(notice, "expired", n)
		outbox.GaveUp(outbox.AccessReviewMails, outbox.Expired, n)
	}
	if s.config.Mode != ModeApply {
		return nil
	}
	for ctx.Err() == nil {
		m, err := s.config.Store.ClaimMail(ctx, s.now(), mailLease)
		if err != nil || m == nil {
			return err
		}
		if err := s.sendOne(ctx, *m); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Service) sendOne(ctx context.Context, m Mail) error {
	result, cause := s.deliver(ctx, m)
	if ctx.Err() != nil {
		// Its lease runs out and it goes again under the same key.
		return ctx.Err()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if result == "" {
		s.logf("access reviews: notice=%s mail not taken, tried again: %v", m.Notice, cause)
		return s.config.Store.RetryMail(writeCtx, m, s.now().Add(min(mailFirst<<min(m.Attempts, 10), mailMax)))
	}
	if result == "refused" {
		s.logf("access reviews: WARN notice=%s mail refused: %v", m.Notice, cause)
		outbox.GaveUp(outbox.AccessReviewMails, outbox.Refused, 1)
	}
	s.mailed(m.Notice, result, 1)
	return s.config.Store.DoneMail(writeCtx, m)
}

// deliver sends one mail and says how it ended: sent, skipped, refused, or
// nothing for another try.
func (s *Service) deliver(parent context.Context, m Mail) (string, error) {
	if s.config.Mail == nil || m.Notice != NoticeSummary && !m.Open {
		// It asks for answers the review takes no more.
		return "skipped", nil
	}
	ctx, cancel := context.WithTimeout(parent, mailoutbox.SendTimeout)
	defer cancel()
	err := s.config.Mail.AccessReview(ctx, keyPrefix+m.ID.String(), mail.AccessReview{
		Person: m.Person, Notice: string(m.Notice), ClosesAt: m.ClosesAt.In(istanbul).Format(dayLayout), URL: s.page, AccessReviewCounts: m.Content,
	})
	var refused *mail.SendError
	switch {
	case err == nil:
		return "sent", nil
	case errors.Is(err, mail.ErrTemplateUnconfigured):
		return "skipped", err
	case errors.As(err, &refused) && refused.KeyReused():
		// The try before was taken.
		return "sent", nil
	case errors.As(err, &refused) && refused.Permanent():
		return "refused", err
	}
	return "", err
}

type mailResult struct {
	notice Notice
	result string
}

// mailResults are how a mail ends, as /v1/metrics lists them.
var mailResults = []string{"sent", "skipped", "refused", "expired"}

func (s *Service) mailed(notice Notice, result string, n int) {
	s.count(func() { s.mails[mailResult{notice, result}] += int64(n) })
}

// Work sends the mails until ctx is cancelled; nothing while the mode is
// off. In dry-run it only drops those left from apply.
func (s *Service) Work(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if !s.On() {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(mailEvery)
		defer ticker.Stop()
		for {
			if err := s.Send(ctx); err != nil && ctx.Err() == nil {
				s.logf("access reviews: mail queue: %s", errorCode(err))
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

// panelPage is the page the mails link to, empty without an origin. origin
// is a bare https one, or http on this machine: the link must not lead
// elsewhere.
func panelPage(origin string) (string, error) {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		return "", nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" ||
		u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")) {
		return "", errors.New("accessreview: PANEL_URL must be the panel's https origin, e.g. https://admin.example")
	}
	return origin + PanelPath, nil
}
