package workspace

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// ResourceQuery narrows a list (GET …/resources).
type ResourceQuery struct {
	// Text is looked for in the titles, addresses, notes and tags, the
	// Turkish letters and the case aside; empty finds all.
	Text     string
	Tag      string
	ModuleID *uuid.UUID
	Kind     ResourceKind
	Archived bool
}

// resourceAccess is what the caller may do on a resource of a scope.
type resourceAccess struct {
	Access
	// add: they may add one of this scope. Its managers always; a member
	// while the Team's setting leaves the library open to them and they are
	// in every Group of the scope, so nobody writes to a Sub-team that is
	// not theirs.
	add bool
	// closed: it is the Team's setting that refuses them.
	closed bool
}

func (s *Service) resourceAccess(ctx context.Context, c *caller, team identity.WorkspaceGroup, scope []string) (resourceAccess, error) {
	a, err := s.recordAccess(ctx, c, team, scope)
	if err != nil {
		return resourceAccess{}, err
	}
	out := resourceAccess{Access: a, add: a.Manage}
	if a.Manage || !a.InScope {
		return out, nil
	}
	for _, id := range scope {
		one, err := s.recordAccess(ctx, c, team, []string{id})
		if err != nil {
			return resourceAccess{}, err
		}
		if !one.InScope {
			return out, nil
		}
	}
	out.closed = !SettingsOf(team.Attributes).MemberResources
	out.add = !out.closed
	return out, nil
}

// refused is why the caller may not write: the setting, or their access.
func (a resourceAccess) refused() error {
	if a.closed {
		return problem(http.StatusForbidden, CodeResourcesClosed, "the Team keeps its library to its managers")
	}
	return ErrForbidden
}

// ownLimit bounds how many the caller adds: a member's limit, 0 (none) for a
// manager.
func (a resourceAccess) ownLimit() int {
	if a.Manage {
		return 0
	}
	return MaxOwnResources
}

// edits reports whether the caller changes r: its scope's manager, or who
// added it while they still may add. What a manager archived only a manager
// brings back: a member takes back their own archive alone.
func (a resourceAccess) edits(c *caller, r Resource) bool {
	own := func(id *uuid.UUID) bool { return id != nil && *id == c.id }
	return a.Manage || a.add && own(r.AddedBy.UserID) && (r.ArchivedAt == nil || own(r.archivedBy))
}

// sees reports whether the caller reads r: the people of its scope; an
// archived one only who may take the archive back, and Privileged readers.
func (a resourceAccess) sees(c *caller, r Resource) bool {
	return a.Read && (r.ArchivedAt == nil || c.privRead || a.edits(c, r))
}

func viewOfResource(c *caller, r Resource, a resourceAccess) ResourceView {
	return ResourceView{Resource: r, Can: map[string]bool{"edit": a.edits(c, r)}}
}

// ListResources lists the resources of groupID the caller reads, the newest
// first.
func (s *Service) ListResources(ctx context.Context, p authz.Principal, groupID string, q ResourceQuery) ([]ResourceView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, err
	}
	q.Text, q.Tag = strings.TrimSpace(q.Text), strings.TrimPrefix(strings.TrimSpace(q.Tag), "#")
	all, err := s.store.ListResources(ctx, uuid.MustParse(team.ID), q)
	if err != nil {
		return nil, err
	}
	out := []ResourceView{}
	decided := map[string]resourceAccess{}
	for _, r := range all {
		key := strings.Join(r.Scope, ",")
		a, ok := decided[key]
		if !ok {
			if a, err = s.resourceAccess(ctx, c, team, r.Scope); err != nil {
				return nil, err
			}
			decided[key] = a
		}
		if a.sees(c, r) {
			r.Note = nil
			out = append(out, viewOfResource(c, r, a))
		}
	}
	return out, s.nameAuthors(ctx, out)
}

// nameAuthors fills who added the resources.
func (s *Service) nameAuthors(ctx context.Context, views []ResourceView) error {
	ids := make([]uuid.UUID, 0, len(views))
	for _, v := range views {
		if v.AddedBy.UserID != nil {
			ids = append(ids, *v.AddedBy.UserID)
		}
	}
	people, err := s.store.People(ctx, ids)
	if err != nil {
		return err
	}
	for i := range views {
		by := &views[i].AddedBy
		if by.UserID == nil {
			by.Erased = true
			continue
		}
		one := people[*by.UserID]
		by.FirstName, by.LastName, by.Erased = one.FirstName, one.LastName, one.Erased
	}
	return nil
}

// resource is a resource of groupID the caller reads, with their access:
// 404 for any other.
func (s *Service) resource(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (*caller, identity.WorkspaceGroup, Resource, resourceAccess, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Resource{}, resourceAccess{}, err
	}
	r, err := s.store.GetResource(ctx, uuid.MustParse(team.ID), id)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Resource{}, resourceAccess{}, err
	}
	a, err := s.resourceAccess(ctx, c, team, r.Scope)
	if err != nil {
		return nil, identity.WorkspaceGroup{}, Resource{}, resourceAccess{}, err
	}
	if !a.sees(c, r) {
		return nil, identity.WorkspaceGroup{}, Resource{}, resourceAccess{}, ErrNotFound
	}
	return c, team, r, a, nil
}

// GetResource reads one resource, with a note's whole text.
func (s *Service) GetResource(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (ResourceView, error) {
	c, _, r, a, err := s.resource(ctx, p, groupID, id)
	if err != nil {
		return ResourceView{}, err
	}
	views := []ResourceView{viewOfResource(c, r, a)}
	return views[0], errors.Join(s.nameAuthors(ctx, views))
}

// CreateResource adds a link, a file or a note for who may add to the
// scope.
func (s *Service) CreateResource(ctx context.Context, p authz.Principal, groupID string, in ResourceInput) (ResourceView, error) {
	c, team, err := s.open(ctx, p, groupID)
	if err != nil {
		return ResourceView{}, err
	}
	a, scope, err := s.addableScope(ctx, c, team, in.Scope)
	if err != nil {
		return ResourceView{}, err
	}
	switch {
	case in.Archived != nil:
		return ResourceView{}, fieldInvalid("archived", "a new resource is not archived")
	case in.Kind == nil:
		return ResourceView{}, fieldRequired("kind")
	case *in.Kind != ResourceLink && *in.Kind != ResourceFile && *in.Kind != ResourceNote:
		return ResourceView{}, fieldInvalid("kind", "kind is link, file or note")
	case *in.Kind == ResourceFile && in.MediaID == nil:
		return ResourceView{}, fieldRequired("mediaId")
	case *in.Kind != ResourceFile && in.MediaID != nil:
		return ResourceView{}, fieldInvalid("mediaId", "only a file has a mediaId")
	}
	now := s.now().UTC()
	r, err := in.applyTo(Resource{ID: uuid.New(), TeamGroupID: uuid.MustParse(team.ID), Kind: *in.Kind, Tags: []string{}, Scope: scope, CreatedAt: now})
	if err != nil {
		return ResourceView{}, err
	}
	if in.ModuleID.Value != nil {
		if err := s.checkModule(ctx, c, team, *in.ModuleID.Value); err != nil {
			return ResourceView{}, err
		}
		r.ModuleID = in.ModuleID.Value
	}
	if in.MediaID != nil {
		if err := s.checkFile(ctx, c, *in.MediaID, media.PurposeTeamResource, media.RoleTeamResource); err != nil {
			return ResourceView{}, err
		}
	}
	seasons, err := s.seasons.List(ctx, false)
	if err != nil {
		return ResourceView{}, err
	}
	r.SeasonID = seasonFor(seasons, now)
	if err := s.store.CreateResource(ctx, r, in.MediaID, a.ownLimit(), c.id); errors.Is(err, errFileTaken) {
		return ResourceView{}, fileInvalid()
	} else if err != nil {
		return ResourceView{}, err
	}
	return s.GetResource(ctx, p, groupID, r.ID)
}

// addableScope reads a request's scope, which the caller must be allowed to
// add to.
func (s *Service) addableScope(ctx context.Context, c *caller, team identity.WorkspaceGroup, requested *[]string) (resourceAccess, []string, error) {
	var wanted []string
	if requested != nil {
		wanted = *requested
	}
	scope, err := s.scopeOf(ctx, team, wanted)
	if err != nil {
		return resourceAccess{}, nil, err
	}
	a, err := s.resourceAccess(ctx, c, team, ids(scope))
	if err != nil {
		return resourceAccess{}, nil, err
	}
	if !a.add {
		return resourceAccess{}, nil, a.refused()
	}
	return a, ids(scope), nil
}

// UpdateResource changes a resource for who may (edits): never its kind or
// its file. An archived one takes only the archive back. What the input
// leaves out stays as it is when written.
func (s *Service) UpdateResource(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ResourceInput) (ResourceView, error) {
	return settled(func() (ResourceView, error) { return s.updateResource(ctx, p, groupID, id, in) })
}

func (s *Service) updateResource(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID, in ResourceInput) (ResourceView, error) {
	c, team, r, a, err := s.resource(ctx, p, groupID, id)
	if err != nil {
		return ResourceView{}, err
	}
	switch {
	case !a.edits(c, r):
		return ResourceView{}, a.refused()
	case r.ArchivedAt != nil && (in.Archived == nil || *in.Archived):
		return ResourceView{}, problem(http.StatusConflict, CodeResourceArchived, "the resource is archived; take the archive back first")
	case in.Kind != nil:
		return ResourceView{}, fieldInvalid("kind", "a resource keeps its kind")
	case in.MediaID != nil:
		return ResourceView{}, fieldInvalid("mediaId", "a resource keeps its file; add another one")
	}
	if in.Scope != nil {
		var scope []string
		if a, scope, err = s.addableScope(ctx, c, team, in.Scope); err != nil {
			return ResourceView{}, err
		}
		in.Scope = &scope
	}
	if in.ModuleID.Value != nil && (r.ModuleID == nil || *r.ModuleID != *in.ModuleID.Value) {
		if err := s.checkModule(ctx, c, team, *in.ModuleID.Value); err != nil {
			return ResourceView{}, err
		}
	}
	if err := s.store.UpdateResource(ctx, r, in, a.ownLimit(), c.id, s.now().UTC()); err != nil {
		return ResourceView{}, err
	}
	return s.GetResource(ctx, p, groupID, id)
}

// ArchiveResource archives a resource (Deletion lifecycle: it stays); an
// archived one stays as it is.
func (s *Service) ArchiveResource(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) error {
	_, err := settled(func() (struct{}, error) {
		c, _, r, a, err := s.resource(ctx, p, groupID, id)
		switch {
		case err != nil:
			return struct{}{}, err
		case !a.edits(c, r):
			return struct{}{}, a.refused()
		case r.ArchivedAt != nil:
			return struct{}{}, nil
		}
		archived := true
		return struct{}{}, s.store.UpdateResource(ctx, r, ResourceInput{Archived: &archived}, 0, c.id, s.now().UTC())
	})
	return err
}

// ResourceFileLink gives a read link of a resource's file to who reads the
// resource.
func (s *Service) ResourceFileLink(ctx context.Context, p authz.Principal, groupID string, id uuid.UUID) (media.ReadLink, error) {
	c, _, r, _, err := s.resource(ctx, p, groupID, id)
	if err != nil {
		return media.ReadLink{}, err
	}
	if r.File == nil || s.files == nil || s.files.Links == nil {
		return media.ReadLink{}, ErrNotFound
	}
	link, err := s.files.Links.IssueCoreReadLink(ctx, r.File.MediaID, media.PurposeTeamResource, c.id)
	if errors.Is(err, media.ErrNotFound) {
		return media.ReadLink{}, ErrNotFound
	}
	return link, err
}

// ValidResourceKind reports whether k is a kind a list is narrowed by.
func ValidResourceKind(k ResourceKind) bool {
	return slices.Contains([]ResourceKind{ResourceLink, ResourceFile, ResourceNote}, k)
}

// beginning is the first characters of a note, for a list.
func beginning(note string) string {
	if utf8.RuneCountInString(note) <= resourceExcerpt {
		return note
	}
	return string([]rune(note)[:resourceExcerpt-1]) + "…"
}
