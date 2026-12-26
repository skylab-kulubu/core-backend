package commpref

import (
	"context"

	"github.com/google/uuid"
)

// TeamMembers are the enabled accounts in a Team or a management Group
// (authz.MemberPath), for a count: from the directory of the recipient
// question however old it is, which starts a new read when it is not fresh.
// Only the first question after a start waits for one.
func (r *Recipients) TeamMembers(ctx context.Context) ([]uuid.UUID, error) {
	if r == nil || r.dir == nil || r.groups == nil {
		return nil, errNoDirectory
	}
	now := r.now()
	r.mu.Lock()
	index, age := r.current, now.Sub(r.readAt)
	r.mu.Unlock()
	switch {
	case index == nil:
		var err error
		if index, err = r.index(ctx); err != nil {
			return nil, err
		}
	case age >= AddressDirectoryFresh:
		r.startRead(now)
	}
	out := make([]uuid.UUID, 0, len(index.members))
	for id := range index.members {
		if index.enabled[id] {
			out = append(out, id)
		}
	}
	return out, nil
}
