package media

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// teamLogoOwner is the owner type of a Team logo's Media attachment; the
// owner id is the id of the Team's Keycloak Group.
const teamLogoOwner = "group"

// AttachedMedia is a Media attachment with the Media it links.
type AttachedMedia struct {
	Attachment Attachment
	Media      Media
}

// TeamLogo is a Team's logo as an answer shows it.
type TeamLogo struct {
	URL   string
	Sizes map[string]ImageAddress
}

// TeamLogos links Team logos (docs/team-delegation.md "Team profile"). The
// Group's attribute names the Team's logo; the Media attachment TeamLogos
// writes beside it keeps the Media. The two live in two systems, so a Team
// shows a logo only when both name the same Media (Shown).
type TeamLogos struct {
	store     Store
	addresses Addresses
}

// NewTeamLogos is the TeamLogos over the Media in store.
func NewTeamLogos(store Store, addresses Addresses) *TeamLogos {
	return &TeamLogos{store: store, addresses: addresses}
}

// Check refuses, with a *LinkRefusal, a Media that uploader may not make a
// Team's logo: one that cannot be linked or that someone else uploaded (both
// ErrNotLinkable, so the refusal tells nothing about another person's
// Media), one of another purpose, or an image that is not square.
func (l *TeamLogos) Check(ctx context.Context, mediaID, uploader uuid.UUID) error {
	m, err := checkLink(ctx, l.store, mediaID, authz.ProductCore, RoleTeamLogo, func(m Media) (bool, error) {
		return uploader != uuid.Nil && m.UploadedBy == uploader, nil
	})
	if err != nil {
		return err
	}
	if m.Width <= 0 || m.Width != m.Height {
		return &LinkRefusal{Err: ErrNotSquare, MediaID: mediaID, Role: RoleTeamLogo}
	}
	return nil
}

// Attach links the Media to the Group as its logo, or finds it linked. A
// Media that went away since Check is refused as Check does.
func (l *TeamLogos) Attach(ctx context.Context, groupID string, mediaID uuid.UUID) error {
	_, _, err := l.store.Attach(ctx, Attachment{MediaID: mediaID, Role: RoleTeamLogo,
		Owner: Owner{Service: authz.ProductCore, Type: teamLogoOwner, ID: groupID}})
	if errors.Is(err, ErrNotLinkable) {
		return &LinkRefusal{Err: ErrNotLinkable, MediaID: mediaID, Role: RoleTeamLogo}
	}
	return err
}

// Keep unlinks every logo of the Group but mediaID; uuid.Nil keeps none. A
// logo nothing else links is detached and purged 30 days later, as any other
// Media.
func (l *TeamLogos) Keep(ctx context.Context, groupID string, mediaID uuid.UUID) error {
	return l.detach(ctx, []string{groupID}, func(id uuid.UUID) bool { return id != mediaID })
}

// Forget removes every logo of Groups that are gone.
func (l *TeamLogos) Forget(ctx context.Context, groupIDs []string) error {
	return l.detach(ctx, groupIDs, func(uuid.UUID) bool { return true })
}

func (l *TeamLogos) detach(ctx context.Context, groupIDs []string, which func(mediaID uuid.UUID) bool) error {
	linked, err := l.store.AttachedTo(ctx, teamLogoOwner, RoleTeamLogo, groupIDs)
	if err != nil {
		return err
	}
	for _, link := range linked {
		if !which(link.Attachment.MediaID) {
			continue
		}
		if err := l.store.Detach(ctx, link.Attachment.MediaID, link.Attachment.ID, authz.ProductCore); err != nil {
			return err
		}
	}
	return nil
}

// Shown returns, by Group id, the logos that may be shown of those named
// (the Group's id to the Media its attribute names): the ones linked to that
// very Group, of the logo purpose, that have a public address. One read
// answers them all.
func (l *TeamLogos) Shown(ctx context.Context, named map[string]uuid.UUID) (map[string]TeamLogo, error) {
	out := make(map[string]TeamLogo, len(named))
	if len(named) == 0 {
		return out, nil
	}
	ids := make([]string, 0, len(named))
	for id := range named {
		ids = append(ids, id)
	}
	linked, err := l.store.AttachedTo(ctx, teamLogoOwner, RoleTeamLogo, ids)
	if err != nil {
		return nil, err
	}
	for _, link := range linked {
		m := link.Media
		if named[link.Attachment.Owner.ID] != m.ID || m.Purpose != PurposeTeamLogo {
			continue
		}
		sizes := l.addresses.LinkedSizes(LinkedImageOf(m))
		if sizes == nil {
			continue
		}
		out[link.Attachment.Owner.ID] = TeamLogo{URL: l.addresses.Object(m.Key), Sizes: sizes}
	}
	return out, nil
}
