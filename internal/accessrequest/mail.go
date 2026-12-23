package accessrequest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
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
		out, err := s.handle(ctx, *m)
		if err != nil {
			if ctx.Err() != nil {
				// Stopping: the lease runs out.
				return ctx.Err()
			}
			out = outcome{result: mailFailed}
		}
		s.counts.mail(out.result, 1)
		if out.result == mailRejected {
			outbox.GaveUp(outbox.AccessRequestMails, outbox.Refused, 1)
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		if out.result == mailFailed {
			err = store.RetryMail(writeCtx, *m, s.now().Add(backoff(m.Attempts+1)))
		} else {
			now, quiet := s.now(), time.Time{}
			if out.result == mailSent {
				quiet = now.Add(digestEvery)
			}
			err = store.CompleteMail(writeCtx, *m, out, now, quiet)
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// outcome is what became of a mail.
type outcome struct {
	result string
	// approvers were found: each has a row in place of the mail's.
	approvers []uuid.UUID
	// moved are the rows whose recipient may not decide any more: the
	// approvers are found again.
	moved []uuid.UUID
	// told are the requests an approver has been told of.
	told []uuid.UUID
}

// handle sends m, or finds whom it goes to when it names nobody yet. An
// error is a failure to try again.
func (s *Service) handle(ctx context.Context, m Mail) (outcome, error) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if m.turn != nil {
		return s.digest(ctx, m)
	}
	if m.RecipientID != nil {
		result, err := s.answer(ctx, m, m.Rows[0])
		return outcome{result: result}, err
	}
	r, err := s.config.Store.Get(ctx, m.Rows[0].RequestID)
	if errors.Is(err, ErrNotFound) {
		return outcome{result: mailSkippedClosed}, nil
	}
	if err != nil {
		return outcome{}, err
	}
	teams, err := s.teams(ctx)
	if err != nil {
		return outcome{}, err
	}
	waiting, err := s.waiting(ctx, []Request{r}, teams)
	if err != nil {
		return outcome{}, err
	}
	if len(waiting) == 0 {
		return outcome{result: mailSkippedClosed}, nil
	}
	approvers, found, err := s.approvers(ctx, r, teams, m.Attempts >= leaderTries)
	if err != nil {
		return outcome{}, err
	}
	s.counts.approver(found)
	if found == approversUnread || found == approversNone {
		s.logf("access request mail: approvers of group %s: %s", r.GroupID, found)
	}
	return outcome{result: mailExpanded, approvers: approvers}, nil
}

// waiting are those of open that still want an answer: not those that ended,
// whose person has joined another way or whose account is not active, nor
// those whose Team is protected now or gone.
func (s *Service) waiting(ctx context.Context, open []Request, teams map[string]identity.RequestTeam) ([]Request, error) {
	if len(open) == 0 {
		return nil, nil
	}
	people := requesters(open)
	accounts, err := s.config.Accounts.Accounts(ctx, people)
	if err != nil {
		return nil, err
	}
	people = slices.DeleteFunc(people, func(id uuid.UUID) bool { return !isActive(accounts[id]) })
	groups := make([][]identity.Group, len(people))
	reads, readCtx := errgroup.WithContext(ctx)
	reads.SetLimit(groupReads)
	for i, id := range people {
		reads.Go(func() (err error) {
			groups[i], err = s.groupsOf(readCtx, id)
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	var out []Request
	for _, r := range open {
		i := slices.Index(people, r.RequesterID)
		if i < 0 {
			continue
		}
		if r, err = s.current(ctx, r, teams, groups[i]); err != nil {
			return nil, err
		}
		if r.StatusAt(s.now()) == StatusPending {
			out = append(out, r)
		}
	}
	return out, nil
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

// boards are the Privileged roots of the board (YK).
func (c MailConfig) boards() []string {
	return slices.DeleteFunc(slices.Clone(c.PrivilegedRoots), func(root string) bool { return !strings.HasSuffix(root, "/YK") })
}

// decides tells which requests a person in groups may decide: all as one of
// the board, else those to a Team they lead and to the Teams under it. Never
// their own.
func (s *Service) decides(id uuid.UUID, groups []identity.Group, teams map[string]identity.RequestTeam) func(Request) bool {
	config, board, led := s.config.Mail, false, []string{}
	for _, g := range groups {
		board = board || slices.ContainsFunc(config.boards(), func(root string) bool { return strings.HasPrefix(g.Path+"/", root+"/") })
		if team, sub := path.Split(g.Path); config.LeadersDecide && slices.Contains(config.LeaderSubgroups, sub) {
			led = append(led, team)
		}
	}
	return func(r Request) bool {
		at := cmp.Or(teams[r.GroupID.String()].Group.Path, r.GroupPath) + "/"
		return r.RequesterID != id && (board || slices.ContainsFunc(led, func(team string) bool { return strings.HasPrefix(at, team) }))
	}
}

// digest writes to an approver about every request that waits for them, when
// one of m's does. Those of m they may not decide any more go to the
// approvers of now.
func (s *Service) digest(ctx context.Context, m Mail) (outcome, error) {
	teams, err := s.teams(ctx)
	if err != nil {
		return outcome{}, err
	}
	to, skipped, err := s.recipient(ctx, *m.RecipientID)
	if err != nil {
		return outcome{}, err
	}
	groups, err := s.groupsOf(ctx, *m.RecipientID)
	if err != nil {
		return outcome{}, err
	}
	decides := s.decides(*m.RecipientID, groups, teams)
	theirs := func(r Request) bool { return skipped == "" && decides(r) }
	row := func(r Request) int {
		return slices.IndexFunc(m.Rows, func(row MailRow) bool { return row.RequestID == r.ID })
	}
	open, err := s.config.Store.Waiting(ctx, s.now())
	if err != nil {
		return outcome{}, err
	}
	waiting, err := s.waiting(ctx, slices.DeleteFunc(open, func(r Request) bool { return row(r) < 0 && !theirs(r) }), teams)
	if err != nil {
		return outcome{}, err
	}

	var out outcome
	var told []uuid.UUID
	notice, due := noticeReminder, false
	for _, r := range waiting {
		if theirs(r) {
			told = append(told, r.ID)
		}
		for _, row := range m.Rows {
			switch {
			case row.RequestID != r.ID:
			case !theirs(r):
				out.moved = append(out.moved, row.ID)
			default:
				due = true
				if row.Notice == noticeNew {
					notice = noticeNew
				}
			}
		}
	}
	if !due {
		switch {
		case len(out.moved) == 0:
			out.result = mailSkippedClosed
		case skipped != "":
			out.result = skipped
		default:
			out.result = mailMoved
		}
		return out, nil
	}
	first := slices.MinFunc(slices.DeleteFunc(waiting, func(r Request) bool { return !theirs(r) }), func(a, b Request) int {
		return cmp.Or(a.ExpiresAt.Compare(b.ExpiresAt), a.CreatedAt.Compare(b.CreatedAt))
	})
	in := mail.AccessRequest{Notice: notice, Waiting: len(told),
		RequesterName: s.config.Mail.People.DisplayName(ctx, first.RequesterID), ExpiresAt: first.ExpiresAt.In(istanbul).Format(dateLayout)}
	if s.config.Mail.PanelURL != "" {
		in.RequestsURL = s.config.Mail.PanelURL + panelPath
	}
	var before bool
	if out.result, before, err = s.send(ctx, m, to, first, in); out.result == mailSent && !before {
		out.told = told
	}
	return out, err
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
	to, skipped, err := s.recipient(ctx, *m.RecipientID)
	if err != nil || skipped != "" {
		return skipped, err
	}
	result, _, err := s.send(ctx, m, to, r, mail.AccessRequest{Notice: row.Notice, RequestsURL: s.config.Mail.AccountCenterURL + centerPath})
	return result, err
}

// recipient is who has the id, or the result of a mail that cannot go to
// them.
func (s *Service) recipient(ctx context.Context, id uuid.UUID) (to teammail.Recipient, skipped string, err error) {
	to, skip, err := s.config.Mail.People.Recipient(ctx, id)
	switch {
	case err != nil:
		return to, "", err
	case skip == teammail.SkipNoEmail:
		return to, mailSkippedNoEmail, nil
	case skip != "":
		return to, mailSkippedInactive, nil
	}
	return to, "", nil
}

// send posts in to m's recipient, naming r's Team. before: an earlier try
// had gone, with what it said then.
func (s *Service) send(ctx context.Context, m Mail, to teammail.Recipient, r Request, in mail.AccessRequest) (result string, before bool, err error) {
	config := s.config.Mail
	group, err := config.Directory.GetGroup(ctx, r.GroupID.String())
	if errors.Is(err, identity.ErrNotFound) {
		group, err = identity.Group{Path: r.GroupPath}, nil
	}
	if err != nil {
		return "", false, err
	}
	in.TeamName = teammail.GroupName(group)
	err = config.Mailer.AccessRequest(ctx, "core:access-request:"+m.key()+":v1", to.Email, to.FullName, in)
	var refused *mail.SendError
	switch {
	case err == nil:
		return mailSent, false, nil
	case errors.As(err, &refused) && refused.KeyReused():
		// An earlier try went, its answer was lost, and a name or the count
		// read since differs. The person has it.
		return mailSent, true, nil
	case errors.As(err, &refused) && refused.Permanent():
		return mailRejected, false, nil
	}
	return "", false, err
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
	for _, root := range s.config.Mail.boards() {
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
	for at := teams[r.GroupID.String()].Group.Path; byPath[at] != ""; at = path.Dir(at) {
		ids, err := s.leadersOf(ctx, byPath[at], r.RequesterID)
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
