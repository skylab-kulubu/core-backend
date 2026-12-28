package workspace

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The Team's notices (docs/team-workspace.md "Notices"): a short text its
// Leader leaves in the workspace without anyone's approval, pinned for a
// while when they want it on top. Never read outside the workspace, and its
// text goes to no log, audit row or notification.

// The problem codes of a notice.
const (
	CodeNoticeArchived = "notice_archived"
	CodeTooManyNotices = "too_many_notices"
)

const (
	// MaxNotice bounds a notice's text, in characters.
	MaxNotice = 1000
	// MaxNotices is how many notices a Team keeps, the archived ones aside.
	MaxNotices = 500
	// MaxNoticePin is how far ahead a notice is pinned.
	MaxNoticePin = 366 * 24 * time.Hour
	// noticeLimit is how many notices a list answers.
	noticeLimit = 100
	// WorkNoticeWindow and WorkNoticeLimit bound the notices of "İşlerim":
	// the pinned ones, and those of the last two weeks.
	WorkNoticeWindow = 14 * 24 * time.Hour
	WorkNoticeLimit  = 10
)

// TeamNotice is a Team's notice.
type TeamNotice struct {
	ID          uuid.UUID `json:"id"`
	TeamGroupID uuid.UUID `json:"teamId"`
	// Body is the text, Markdown the client sanitizes.
	Body string `json:"body"`
	// PinnedUntil: the notice comes first until then; null when it is not
	// pinned. One in the past pins nothing.
	PinnedUntil *time.Time `json:"pinnedUntil"`
	// Pinned: it is pinned now.
	Pinned bool     `json:"pinned"`
	Scope  []string `json:"scope"`
	// Author is who wrote it; null once their account is being erased or is
	// erased ("Silinmiş kullanıcı").
	Author     *StatusAuthor `json:"author"`
	CreatedAt  time.Time     `json:"createdAt"`
	UpdatedAt  time.Time     `json:"updatedAt"`
	ArchivedAt *time.Time    `json:"archivedAt,omitempty"`

	createdBy *uuid.UUID
}

// NoticeView is a notice with what the caller may do on it.
type NoticeView struct {
	TeamNotice
	// Can: edit (change, archive, take the archive back).
	Can map[string]bool `json:"can"`
}

// WorkNotice is a notice in "İşlerim", with its Team.
type WorkNotice struct {
	NoticeView
	Team TeamRef `json:"team"`
}

// NoticeInput is a notice written: a field left out keeps the stored value.
type NoticeInput struct {
	// Body is the text, 1 to 1 000 characters: a new notice needs it.
	// Sağlık bilgisi yazma.
	Body *string `json:"body"`
	// PinnedUntil pins the notice until then, at most a year ahead; null
	// takes the pin off.
	PinnedUntil Nullable[time.Time] `json:"pinnedUntil"`
	Scope       *[]string           `json:"scope"`
	// Archived archives a stored notice or takes the archive back.
	Archived *bool `json:"archived"`
}

// applyTo writes in's text and pin over base and checks them.
func (in NoticeInput) applyTo(base TeamNotice, now time.Time) (TeamNotice, error) {
	out := base
	if in.Body != nil {
		out.Body = cleanText(*in.Body, true)
		switch {
		case out.Body == "":
			return TeamNotice{}, fieldRequired("body")
		case utf8.RuneCountInString(out.Body) > MaxNotice:
			return TeamNotice{}, fieldTooLong("body", MaxNotice)
		}
	}
	if in.PinnedUntil.Set {
		out.PinnedUntil = nil
		if until := in.PinnedUntil.Value; until != nil {
			at := until.UTC().Truncate(time.Microsecond)
			if !at.After(now) || at.Sub(now) > MaxNoticePin {
				return TeamNotice{}, fieldInvalid("pinnedUntil", "pinnedUntil is ahead, by a year at most")
			}
			out.PinnedUntil = &at
		}
	}
	return out, nil
}

// NoticesOn reports whether the Teams have notices (NoticesEnv).
func (s *Service) NoticesOn() bool { return s.config.Enabled() && s.config.Notices }

// openNotices is open while the Teams have notices, ErrNotFound otherwise.
func (s *Service) openNotices(ctx context.Context, p authz.Principal, groupID string) (*caller, identity.WorkspaceGroup, error) {
	if !s.NoticesOn() {
		return nil, identity.WorkspaceGroup{}, ErrNotFound
	}
	return s.open(ctx, p, groupID)
}

// Notices lists the notices of groupID the caller reads, the pinned ones
// first, then the newest, at most noticeLimit. archived lists the archived
// ones instead, the last archived first: for their managers and Privileged
// readers.
func (s *Service) Notices(ctx context.Context, p authz.Principal, groupID string, archived bool) ([]NoticeView, error) {
	c, team, err := s.openNotices(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	return s.noticesOf(ctx, c, team, archived, noticeLimit)
}

func (s *Service) noticesOf(ctx context.Context, c *caller, team identity.WorkspaceGroup, archived bool, limit int) ([]NoticeView, error) {
	now := s.now().UTC()
	all, err := s.store.ListNotices(ctx, uuid.MustParse(team.ID), archived, now)
	if err != nil {
		return nil, err
	}
	out := []NoticeView{}
	decided := map[string]Access{}
	for _, n := range all {
		key := strings.Join(n.Scope, ",")
		a, ok := decided[key]
		if !ok {
			if a, err = s.recordAccess(ctx, c, team, n.Scope); err != nil {
				return nil, err
			}
			decided[key] = a
		}
		if !seesNotice(c, n, a) {
			continue
		}
		if out = append(out, viewOfNotice(n, a.Manage, now)); len(out) == limit {
			break
		}
	}
	return out, s.noticeAuthors(ctx, out)
}

// seesNotice reports whether the caller reads n: the people of its scope; an
// archived one only its managers and Privileged readers.
func seesNotice(c *caller, n TeamNotice, a Access) bool {
	return a.Read && (n.ArchivedAt == nil || a.Manage || c.privRead)
}

func viewOfNotice(n TeamNotice, edit bool, now time.Time) NoticeView {
	n.Pinned = n.ArchivedAt == nil && n.PinnedUntil != nil && n.PinnedUntil.After(now)
	return NoticeView{TeamNotice: n, Can: map[string]bool{"edit": edit}}
}

// noticeAuthors names who wrote the notices; one being erased is nobody.
func (s *Service) noticeAuthors(ctx context.Context, views []NoticeView) error {
	written := make([]*uuid.UUID, len(views))
	for i, v := range views {
		written[i] = v.createdBy
	}
	authors, err := s.authorsOf(ctx, written)
	if err != nil {
		return err
	}
	for i := range views {
		views[i].Author = authors[i]
	}
	return nil
}

// notice is a notice of groupID the caller reads, with their access: 404 for
// any other.
func (s *Service) notice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, TeamNotice, Access, error) {
	fail := func(err error) (*caller, identity.WorkspaceGroup, TeamNotice, Access, error) {
		return nil, identity.WorkspaceGroup{}, TeamNotice{}, Access{}, err
	}
	c, team, err := s.openNotices(ctx, p, groupID)
	if err != nil {
		return fail(err)
	}
	n, err := s.store.GetNotice(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return fail(err)
	}
	a, err := s.recordAccess(ctx, c, team, n.Scope)
	if err != nil {
		return fail(err)
	}
	if !seesNotice(c, n, a) {
		return fail(ErrNotFound)
	}
	return c, team, n, a, nil
}

// CreateNotice writes a notice for who manages its scope.
func (s *Service) CreateNotice(ctx context.Context, p authz.Principal, groupID string, in NoticeInput) (NoticeView, error) {
	c, team, err := s.openNotices(ctx, p, groupID)
	if err != nil {
		return NoticeView{}, err
	}
	scope, err := s.managedScope(ctx, c, team, in.Scope)
	if err != nil {
		return NoticeView{}, err
	}
	switch {
	case in.Archived != nil:
		return NoticeView{}, fieldInvalid("archived", "a new notice is not archived")
	case in.Body == nil:
		return NoticeView{}, fieldRequired("body")
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	n, err := in.applyTo(TeamNotice{ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Scope: scope, CreatedAt: now, UpdatedAt: now, createdBy: &c.id}, now)
	if err != nil {
		return NoticeView{}, err
	}
	if err := s.store.CreateNotice(ctx, n); err != nil {
		return NoticeView{}, err
	}
	return s.managedNotice(ctx, n, now)
}

// managedNotice is n just written, for the manager who wrote it.
func (s *Service) managedNotice(ctx context.Context, n TeamNotice, now time.Time) (NoticeView, error) {
	views := []NoticeView{viewOfNotice(n, true, now)}
	err := s.noticeAuthors(ctx, views)
	return views[0], err
}

// UpdateNotice changes a notice for its manager, who must manage a new scope
// too. An archived one takes only the archive back. What the input leaves
// out stays as it is when written.
func (s *Service) UpdateNotice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in NoticeInput) (NoticeView, error) {
	return settled(func() (NoticeView, error) { return s.updateNotice(ctx, p, groupID, id, in) })
}

func (s *Service) updateNotice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in NoticeInput) (NoticeView, error) {
	c, team, n, a, err := s.notice(ctx, p, groupID, id)
	if err != nil {
		return NoticeView{}, err
	}
	switch {
	case !a.Manage:
		return NoticeView{}, ErrForbidden
	case n.ArchivedAt != nil && (in.Archived == nil || *in.Archived):
		return NoticeView{}, problem(http.StatusConflict, CodeNoticeArchived, "the notice is archived; take the archive back first")
	}
	if in.Scope != nil {
		var scope []string
		if scope, err = s.managedScope(ctx, c, team, in.Scope); err != nil {
			return NoticeView{}, err
		}
		in.Scope = &scope
	}
	now := s.now().UTC().Truncate(time.Microsecond)
	written, err := s.store.UpdateNotice(ctx, n, in, c.id, now)
	if err != nil {
		return NoticeView{}, err
	}
	return s.managedNotice(ctx, written, now)
}

// ArchiveNotice archives a notice (Deletion lifecycle: it stays a year); an
// archived one stays as it is.
func (s *Service) ArchiveNotice(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) error {
	_, err := settled(func() (struct{}, error) {
		c, _, n, a, err := s.notice(ctx, p, groupID, id)
		switch {
		case err != nil:
			return struct{}{}, err
		case !a.Manage:
			return struct{}{}, ErrForbidden
		case n.ArchivedAt != nil:
			return struct{}{}, nil
		}
		archived := true
		_, err = s.store.UpdateNotice(ctx, n, NoticeInput{Archived: &archived}, c.id, s.now().UTC().Truncate(time.Microsecond))
		return struct{}{}, err
	})
	return err
}

// workNotices are team's notices for the caller's "İşlerim": those they
// read, pinned now or written in the last WorkNoticeWindow.
func (s *Service) workNotices(ctx context.Context, c *caller, team identity.WorkspaceGroup, now time.Time) ([]WorkNotice, error) {
	if !s.NoticesOn() {
		return nil, nil
	}
	views, err := s.noticesOf(ctx, c, team, false, noticeLimit)
	if err != nil {
		return nil, err
	}
	var out []WorkNotice
	for _, v := range views {
		if v.Pinned || v.CreatedAt.After(now.Add(-WorkNoticeWindow)) {
			out = append(out, WorkNotice{NoticeView: v, Team: refOf(team)})
		}
	}
	return out, nil
}

// orderWorkNotices puts the pinned ones first, then the newest, and keeps
// WorkNoticeLimit of them.
func orderWorkNotices(all []WorkNotice) []WorkNotice {
	slices.SortStableFunc(all, func(a, b WorkNotice) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return all[:min(len(all), WorkNoticeLimit)]
}
