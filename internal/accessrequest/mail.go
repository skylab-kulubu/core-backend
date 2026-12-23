package accessrequest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
	"github.com/skylab-kulubu/core-backend/internal/teammail"
)

const (
	// ReminderAfter is when the approvers are reminded of a request that
	// still waits.
	ReminderAfter = 7 * 24 * time.Hour

	// The queue's times are the membership mail's (internal/teammail).
	giveUpAfter  = teammail.GiveUpAfter
	lease        = 2 * time.Minute
	retryFirst   = teammail.RetryFirst
	retryMax     = 30 * time.Minute
	sendTimeout  = 45 * time.Second
	writeTimeout = 5 * time.Second
	maxSends     = 200
	pollInterval = 15 * time.Second
	dateLayout   = "02.01.2006"

	// leaderTries is how many failed reads of a Team's Leaders send the mail
	// to the board instead.
	leaderTries = 3
	// leadersTimeout leaves time to read the board within sendTimeout.
	leadersTimeout = 20 * time.Second

	// The pages the mails open.
	panelPath  = "/my-teams/requests"
	centerPath = "/permissions"
)

// The notices of the mails: new and reminder go to the approvers, denied and
// expired to the person.
const (
	noticeNew      = "new"
	noticeReminder = "reminder"
	noticeDenied   = "denied"
	noticeExpired  = "expired"
)

// Mail is a mail of access_request_mails.
type Mail struct {
	ID, RequestID uuid.UUID
	// RecipientID is nil until the approvers have been found.
	RecipientID *uuid.UUID
	Notice      string
	Attempts    int
	ClaimedAt   time.Time
}

// Mailer posts the mails (mail.SkyNotify).
type Mailer interface {
	AccessRequestConfigured() bool
	AccessRequest(ctx context.Context, idempotencyKey, recipient, fullName string, in mail.AccessRequest) error
}

// People reads who a mail goes to (teammail.DirectoryPeople).
type People interface {
	Recipient(ctx context.Context, id uuid.UUID) (teammail.Recipient, teammail.SkipReason, error)
	DisplayName(ctx context.Context, id uuid.UUID) string
}

// MailConfig is what the mails need.
type MailConfig struct {
	Mailer    Mailer
	People    People
	Directory teammail.RosterDirectory
	// LeadersDecide: team delegation is on. Off, only the board is written
	// to.
	LeadersDecide bool
	// LeaderSubgroups name a Team's Leader groups; PrivilegedRoots has the
	// board's (YK).
	LeaderSubgroups, PrivilegedRoots []string
	// PanelURL is the panel's origin, empty for a mail without a link;
	// AccountCenterURL the Account center's.
	PanelURL, AccountCenterURL string
}

func (c MailConfig) check() error {
	switch {
	case c.Mailer == nil || !c.Mailer.AccessRequestConfigured():
		return fmt.Errorf("%s=on needs SkyNotify and SKYNOTIFY_ACCESS_REQUEST_TEMPLATE_KEY: an approver learns of a request by mail", ModeEnv)
	case c.People == nil || c.Directory == nil || c.AccountCenterURL == "":
		return errors.New("accessrequest: no people, directory or Account center for the mails")
	}
	return nil
}

func backoff(failures int) time.Duration {
	wait := retryFirst
	for i := 1; i < failures && wait < retryMax; i++ {
		wait *= 2
	}
	return min(wait, retryMax)
}

// maintainMails gives up on the mails past 72 hours, also while the requests
// are off, and queues the reminders that are due while they are on.
func (s *Service) maintainMails(ctx context.Context) error {
	now := s.now()
	dropped, err := s.config.Store.DropMailsBefore(ctx, now.Add(-giveUpAfter))
	if err != nil {
		return err
	}
	s.counts.mail(mailExpired, dropped)
	outbox.GaveUp(outbox.AccessRequestMails, outbox.Expired, dropped)
	if !s.Enabled() {
		return nil
	}
	_, err = s.config.Store.Remind(ctx, now, now.Add(-ReminderAfter))
	return err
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
			s.logf("access request mail: queue: %s", errorCode(err))
		}
	})
}

// Pass sends the due mails until none is due. A failed one waits for its
// backoff; the error is the store's.
func (s *Service) Pass(ctx context.Context) error {
	store := s.config.Store
	for range maxSends {
		m, err := store.ClaimMail(ctx, s.now(), lease)
		if err != nil || m == nil {
			return err
		}
		result, recipients, err := s.handle(ctx, *m)
		if err != nil {
			if ctx.Err() != nil {
				// Stopping: the lease runs out.
				return ctx.Err()
			}
			result = mailFailed
		}
		s.counts.mail(result, 1)
		if result == mailRejected {
			outbox.GaveUp(outbox.AccessRequestMails, outbox.Refused, 1)
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		if result == mailFailed {
			err = store.RetryMail(writeCtx, *m, s.now().Add(backoff(m.Attempts+1)))
		} else {
			err = store.CompleteMail(writeCtx, *m, recipients, s.now())
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// handle sends m, or finds whom it goes to when it names nobody yet. An
// error is a failure to try again.
func (s *Service) handle(ctx context.Context, m Mail) (result string, recipients []uuid.UUID, err error) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	r, err := s.config.Store.Get(ctx, m.RequestID)
	if errors.Is(err, ErrNotFound) {
		return mailSkippedClosed, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	want := map[string]Status{noticeNew: StatusPending, noticeReminder: StatusPending, noticeDenied: StatusDenied, noticeExpired: StatusExpired}[m.Notice]
	if r.StatusAt(s.now()) != want {
		return mailSkippedClosed, nil, nil
	}
	var groups []identity.Group
	if m.RecipientID == nil || want != StatusPending {
		// Who has joined the Team another way needs no answer, nor do its
		// approvers.
		groups, err = s.config.Groups.GroupsForUser(ctx, r.RequesterID)
		if err != nil && !errors.Is(err, identity.ErrNotFound) {
			return "", nil, err
		}
	}
	if m.RecipientID != nil {
		if directlyIn(groups, r) {
			return mailSkippedClosed, nil, nil
		}
		result, err = s.send(ctx, m, r)
		return result, nil, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return "", nil, err
	}
	if r, err = s.current(ctx, r, teams, groups); err != nil {
		return "", nil, err
	}
	accounts, err := s.config.Accounts.Accounts(ctx, []uuid.UUID{r.RequesterID})
	if err != nil {
		return "", nil, err
	}
	if r.Status != StatusPending || !isActive(accounts[r.RequesterID]) {
		return mailSkippedClosed, nil, nil
	}
	recipients, found, err := s.approvers(ctx, r, teams, m.Attempts >= leaderTries)
	if err != nil {
		return "", nil, err
	}
	s.counts.approver(found)
	if found == approversUnread || found == approversNone {
		s.logf("access request mail: approvers of group %s: %s", r.GroupID, found)
	}
	return mailExpanded, recipients, nil
}

func (s *Service) send(ctx context.Context, m Mail, r Request) (string, error) {
	config := s.config.Mail
	to, skip, err := config.People.Recipient(ctx, *m.RecipientID)
	switch {
	case err != nil:
		return "", err
	case skip == teammail.SkipNoEmail:
		return mailSkippedNoEmail, nil
	case skip != "":
		return mailSkippedInactive, nil
	}
	group, err := config.Directory.GetGroup(ctx, r.GroupID.String())
	if errors.Is(err, identity.ErrNotFound) {
		group, err = identity.Group{Path: r.GroupPath}, nil
	}
	if err != nil {
		return "", err
	}
	in := mail.AccessRequest{Notice: m.Notice, TeamName: teammail.GroupName(group), RequestsURL: config.AccountCenterURL + centerPath}
	if r.Status == StatusPending {
		in.RequesterName, in.ExpiresAt, in.RequestsURL = config.People.DisplayName(ctx, r.RequesterID), r.ExpiresAt.In(istanbul).Format(dateLayout), ""
		if config.PanelURL != "" {
			in.RequestsURL = config.PanelURL + panelPath
		}
	}
	err = config.Mailer.AccessRequest(ctx, "core:access-request:"+m.ID.String()+":v1", to.Email, to.FullName, in)
	var refused *mail.SendError
	switch {
	case err == nil, errors.As(err, &refused) && refused.KeyReused():
		// A key reused: an earlier try went, its answer was lost, and a name
		// read since differs. The person has it.
		return mailSent, nil
	case errors.As(err, &refused) && refused.Permanent():
		return mailRejected, nil
	}
	return "", err
}

// approvers are the people r's mail goes to and which of approverResults they
// are: the Leaders of its Team; without one who can be written to, those of
// the nearest Team above it that has one; else the board. unread: the reads
// of the Leaders have failed often enough, so a failure means the board.
func (s *Service) approvers(ctx context.Context, r Request, teams map[string]identity.RequestTeam, unread bool) ([]uuid.UUID, string, error) {
	board := approversBoard
	if s.config.Mail.LeadersDecide {
		readCtx, cancel := context.WithTimeout(ctx, leadersTimeout)
		ids, found, err := s.leaders(readCtx, r, teams)
		cancel()
		switch {
		case err != nil && !unread:
			return nil, "", err
		case err != nil:
			board = approversUnread
		case len(ids) > 0:
			return ids, found, nil
		}
	}
	var ids []uuid.UUID
	for _, root := range s.config.Mail.PrivilegedRoots {
		if !strings.HasSuffix(root, "/YK") {
			continue
		}
		members, err := (teammail.DirectoryRosters{Directory: s.config.Mail.Directory}).MemberIDs(ctx, root)
		if err != nil {
			return nil, "", err
		}
		for _, id := range members {
			if id != r.RequesterID && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, approversNone, nil
	}
	return ids, board, nil
}

func (s *Service) leaders(ctx context.Context, r Request, teams map[string]identity.RequestTeam) ([]uuid.UUID, string, error) {
	byPath := make(map[string]string, len(teams))
	for id, team := range teams {
		byPath[team.Group.Path] = id
	}
	found := approversLeaders
	for path := teams[r.GroupID.String()].Group.Path; byPath[path] != ""; path = path[:strings.LastIndexByte(path, '/')] {
		ids, err := s.leadersOf(ctx, byPath[path], r.RequesterID)
		if err != nil || len(ids) > 0 {
			return ids, found, err
		}
		found = approversAbove
	}
	return nil, "", nil
}

// leadersOf are the people of the Team's Leader groups who can be written to,
// the requester left out.
func (s *Service) leadersOf(ctx context.Context, team string, requester uuid.UUID) ([]uuid.UUID, error) {
	config := s.config.Mail
	children, err := config.Directory.Subgroups(ctx, team)
	if err != nil {
		return nil, err
	}
	var out []uuid.UUID
	for _, child := range children {
		if !slices.Contains(config.LeaderSubgroups, child.Name) {
			continue
		}
		members, err := config.Directory.Members(ctx, child.ID)
		if err != nil {
			return nil, err
		}
		for _, p := range members {
			if p.ID == requester || slices.Contains(out, p.ID) {
				continue
			}
			to, skip, err := config.People.Recipient(ctx, p.ID)
			if err != nil {
				return nil, err
			}
			if skip == "" && !to.ServiceAccount {
				out = append(out, p.ID)
			}
		}
	}
	return out, nil
}
