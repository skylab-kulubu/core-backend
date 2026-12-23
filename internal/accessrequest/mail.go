package accessrequest

import (
	"bytes"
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
	"golang.org/x/sync/errgroup"
)

const (
	// ReminderAfter is when the approvers are reminded of a request that
	// still waits.
	ReminderAfter = 7 * 24 * time.Hour

	// The queue's times are the membership mail's (internal/teammail).
	giveUpAfter = teammail.GiveUpAfter
	// digestEvery is how long an approver is left alone after a mail; what
	// comes meanwhile goes together in the next one.
	digestEvery  = 24 * time.Hour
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

// Mail is one mail and its rows of access_request_mails: to an approver, all
// that are due for them; else one row.
type Mail struct {
	Rows []MailRow
	// RecipientID is nil until the approvers have been found.
	RecipientID *uuid.UUID
	Attempts    int
	ClaimedAt   time.Time
	// turn is the lease of an approver's turn, nil for any other mail.
	turn *time.Time
}

// MailRow is one request of a mail.
type MailRow struct {
	ID, RequestID uuid.UUID
	Notice        string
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
	dropped, err := s.config.Store.DropMailsBefore(ctx, now.Add(-giveUpAfter), now)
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
			now, quiet := s.now(), time.Time{}
			if result == mailSent {
				quiet = now.Add(digestEvery)
			}
			err = store.CompleteMail(writeCtx, *m, recipients, now, quiet)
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
	if m.turn != nil {
		result, err = s.digest(ctx, m)
		return result, nil, err
	}
	row := m.Rows[0]
	if m.RecipientID != nil {
		result, err = s.answer(ctx, m, row)
		return result, nil, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return "", nil, err
	}
	waiting, err := s.waiting(ctx, m.Rows, teams)
	if err != nil {
		return "", nil, err
	}
	if len(waiting) == 0 {
		return mailSkippedClosed, nil, nil
	}
	r := waiting[0]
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

// waiting are the requests of rows that still want an answer, the one whose
// last day comes first first: not those that ended, whose person has joined
// another way or whose account is not active, nor those whose Team is
// protected now or gone.
func (s *Service) waiting(ctx context.Context, rows []MailRow, teams map[string]identity.RequestTeam) ([]Request, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.RequestID)
	}
	open, err := s.config.Store.WaitingOf(ctx, ids, s.now())
	if err != nil || len(open) == 0 {
		return nil, err
	}
	accounts, err := s.config.Accounts.Accounts(ctx, requesters(open))
	if err != nil {
		return nil, err
	}
	open = slices.DeleteFunc(open, func(r Request) bool { return !isActive(accounts[r.RequesterID]) })
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(groupReads)
	for i := range open {
		reads.Go(func() error {
			groups, err := s.groupsOf(readCtx, open[i].RequesterID)
			if err == nil {
				open[i], err = s.current(readCtx, open[i], teams, groups)
			}
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(open, func(r Request) bool { return r.Status != StatusPending }), nil
}

// groupsOf are the Groups a person is directly in, none for one the
// directory does not know.
func (s *Service) groupsOf(ctx context.Context, id uuid.UUID) ([]identity.Group, error) {
	groups, err := s.config.Groups.GroupsForUser(ctx, id)
	if errors.Is(err, identity.ErrNotFound) {
		return nil, nil
	}
	return groups, err
}

// digest writes to an approver about every request that waits for them.
func (s *Service) digest(ctx context.Context, m Mail) (string, error) {
	teams, err := s.teams(ctx)
	if err != nil {
		return "", err
	}
	waiting, err := s.waiting(ctx, m.Rows, teams)
	if err != nil {
		return "", err
	}
	if len(waiting) == 0 {
		return mailSkippedClosed, nil
	}
	first := waiting[0]
	in := mail.AccessRequest{Notice: noticeReminder, Waiting: len(waiting),
		RequesterName: s.config.Mail.People.DisplayName(ctx, first.RequesterID), ExpiresAt: first.ExpiresAt.In(istanbul).Format(dateLayout)}
	if slices.ContainsFunc(m.Rows, func(row MailRow) bool {
		return row.Notice == noticeNew && slices.ContainsFunc(waiting, func(r Request) bool { return r.ID == row.RequestID })
	}) {
		in.Notice = noticeNew
	}
	if s.config.Mail.PanelURL != "" {
		in.RequestsURL = s.config.Mail.PanelURL + panelPath
	}
	return s.send(ctx, m, first, in)
}

// answer tells the person that their request was denied or has expired.
// Neither goes to one who has joined the Team another way, nor the second
// when the Team takes no request any more: it says to ask again.
func (s *Service) answer(ctx context.Context, m Mail, row MailRow) (string, error) {
	r, err := s.config.Store.Get(ctx, row.RequestID)
	if errors.Is(err, ErrNotFound) {
		return mailSkippedClosed, nil
	}
	if err != nil {
		return "", err
	}
	groups, err := s.groupsOf(ctx, r.RequesterID)
	if err != nil {
		return "", err
	}
	if directlyIn(groups, r) {
		return mailSkippedClosed, nil
	}
	if row.Notice == noticeExpired {
		teams, err := s.teams(ctx)
		if err != nil {
			return "", err
		}
		team, known := teams[r.GroupID.String()]
		closed := !team.Listed || team.Protected
		if !known {
			if closed, err = s.config.Teams.WorkspaceGroupGone(ctx, r.GroupID.String()); err != nil {
				return "", err
			}
		}
		if closed {
			return mailSkippedClosed, nil
		}
	}
	return s.send(ctx, m, r, mail.AccessRequest{Notice: row.Notice, RequestsURL: s.config.Mail.AccountCenterURL + centerPath})
}

// send posts in to m's recipient, naming r's Team.
func (s *Service) send(ctx context.Context, m Mail, r Request, in mail.AccessRequest) (string, error) {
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
	in.TeamName = teammail.GroupName(group)
	err = config.Mailer.AccessRequest(ctx, "core:access-request:"+m.key()+":v1", to.Email, to.FullName, in)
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

// key names m by its rows, so that every try has the same one.
func (m Mail) key() string {
	ids := m.ids()
	if len(ids) == 1 {
		return ids[0].String()
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	var all []byte
	for _, id := range ids {
		all = append(all, id[:]...)
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, all).String()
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
