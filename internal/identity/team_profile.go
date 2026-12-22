package identity

import (
	"context"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/teamcode"
)

// A Team's profile, as its Group's attributes keep it: its names and short
// description in Turkish and English, and the Media id of its logo.
const (
	TeamAttrDisplayNameTr = "display_name_tr"
	TeamAttrDisplayNameEn = "display_name_en"
	TeamAttrDescriptionTr = "description_tr"
	TeamAttrDescriptionEn = "description_en"
	TeamAttrLogo          = "logo_media_id"
)

// MaxGroupAttribute is the most characters (not bytes) one attribute value
// of a Group may have: Keycloak keeps it in a varchar(255) and answers a
// longer one with a server error.
const MaxGroupAttribute = 255

// The most characters a profile's name and description may have.
const (
	MaxProfileName        = 64
	MaxProfileDescription = MaxGroupAttribute
)

// GroupAttributeError is an attribute value longer than MaxGroupAttribute.
// It is an ErrInvalid.
type GroupAttributeError struct{ Attribute string }

func (e *GroupAttributeError) Error() string {
	return "identity: group attribute " + e.Attribute + " is too long"
}

func (e *GroupAttributeError) Unwrap() error { return ErrInvalid }

// checkAttributes refuses attrs when Keycloak cannot store one of their
// values, naming the first by name.
func checkAttributes(attrs map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		if utf8.RuneCountInString(attrs[name]) > MaxGroupAttribute {
			return &GroupAttributeError{Attribute: name}
		}
	}
	return nil
}

// TeamProfile is what a Team's page and lists say of it
// (docs/team-delegation.md "Team profile"). A text the Team has none of is
// empty; the logo's fields are left out without one.
type TeamProfile struct {
	DisplayNameTr string     `json:"displayNameTr"`
	DisplayNameEn string     `json:"displayNameEn"`
	DescriptionTr string     `json:"descriptionTr"`
	DescriptionEn string     `json:"descriptionEn"`
	LogoMediaID   *uuid.UUID `json:"logoMediaId,omitempty"`
	TeamLogo
} //	@name	TeamProfile

// TeamProfileChange is what a profile write changes: a nil field keeps the
// stored value, an empty one clears it (uuid.Nil removes the logo). It is
// the whole list of what the route writes: no other attribute has a field.
type TeamProfileChange struct {
	DisplayNameTr *string
	DisplayNameEn *string
	DescriptionTr *string
	DescriptionEn *string
	LogoMediaID   *uuid.UUID
}

// The reasons of a TeamProfileError.
const (
	ProfileTooLong           = "too_long"
	ProfileInvalidCharacters = "invalid_characters"
)

// TeamProfileError is a profile text that cannot be stored: Field names it
// as the body does, Max is the most characters it may have (with
// ProfileTooLong). It is an ErrInvalid.
type TeamProfileError struct {
	Field  string
	Reason string
	Max    int
}

func (e *TeamProfileError) Error() string {
	return "identity: team profile: " + e.Field + " " + e.Reason
}

func (e *TeamProfileError) Unwrap() error { return ErrInvalid }

// checked is the change over attrs, the Group's own, with the blanks around
// its texts gone, or why one of them cannot be stored. A text that is the
// stored one keeps it as it is, whatever rule it predates: a form that sends
// the whole profile is not refused for a field nobody changed.
func (c TeamProfileChange) checked(attrs map[string]string) (TeamProfileChange, error) {
	for _, field := range []struct {
		name, attr string
		value      **string
		max        int
	}{
		{"displayNameTr", TeamAttrDisplayNameTr, &c.DisplayNameTr, MaxProfileName},
		{"displayNameEn", TeamAttrDisplayNameEn, &c.DisplayNameEn, MaxProfileName},
		{"descriptionTr", TeamAttrDescriptionTr, &c.DescriptionTr, MaxProfileDescription},
		{"descriptionEn", TeamAttrDescriptionEn, &c.DescriptionEn, MaxProfileDescription},
	} {
		if *field.value == nil {
			continue
		}
		text := strings.TrimSpace(**field.value)
		if text != "" && text == strings.TrimSpace(attrs[field.attr]) {
			*field.value = nil
			continue
		}
		if utf8.RuneCountInString(text) > field.max {
			return c, &TeamProfileError{Field: field.name, Reason: ProfileTooLong, Max: field.max}
		}
		if !utf8.ValidString(text) || strings.ContainsFunc(text, notProfileText) {
			return c, &TeamProfileError{Field: field.name, Reason: ProfileInvalidCharacters}
		}
		*field.value = &text
	}
	return c, nil
}

// notProfileText reports a character no profile text holds: a control
// character, a line break, one that turns the writing direction, or an angle
// bracket (a profile is plain text, never HTML).
func notProfileText(r rune) bool {
	return r == '<' || r == '>' || r == '\u2028' || r == '\u2029' || r == utf8.RuneError ||
		unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
}

// writeTo sets the changed fields in attrs; the other attributes stay. A
// cleared field loses its attribute.
func (c TeamProfileChange) writeTo(attrs map[string]string) {
	set := func(attr string, value *string) {
		switch {
		case value == nil:
		case *value == "":
			delete(attrs, attr)
		default:
			attrs[attr] = *value
		}
	}
	set(TeamAttrDisplayNameTr, c.DisplayNameTr)
	set(TeamAttrDisplayNameEn, c.DisplayNameEn)
	set(TeamAttrDescriptionTr, c.DescriptionTr)
	set(TeamAttrDescriptionEn, c.DescriptionEn)
	if c.LogoMediaID != nil {
		logo := ""
		if *c.LogoMediaID != uuid.Nil {
			logo = c.LogoMediaID.String()
		}
		set(TeamAttrLogo, &logo)
	}
}

// SetTeamProfile writes a Team's profile: Privileged on any Team, a Leader
// (team delegation on) on a Team they manage (authz.Policy.Manages: their
// own and those below it), never on a protected Group. The Group is read,
// the change merged into its attributes and the whole written back under the
// Team code lock, so the attributes that stay Privileged's
// (public_listing, public_leaders, team_door_scan) and a write that landed
// meanwhile are kept. A logo is a Media the caller uploaded themselves,
// whoever they are (media.TeamLogos.Check); one the Team already has may be
// sent again by anyone who manages it. The change is a team.profile row of
// the Team audit record, a refusal a denied row; a change of nothing writes
// neither. Only a Team has a profile (not a Leader group, an area or a
// root): 400 (ErrInvalid).
func (s *service) SetTeamProfile(ctx context.Context, p authz.Principal, groupRef string, change TeamProfileChange) (TeamProfile, error) {
	if change == (TeamProfileChange{}) {
		return TeamProfile{}, ErrInvalid
	}
	apply := func(ctx context.Context, g Group) (TeamProfile, error) {
		if !s.isTeam(g.Path) {
			return TeamProfile{}, ErrInvalid
		}
		change, err := change.checked(g.Attributes)
		if err != nil {
			return TeamProfile{}, err
		}
		attrs := maps.Clone(g.Attributes)
		if attrs == nil {
			attrs = map[string]string{}
		}
		change.writeTo(attrs)
		if named := teamLogoID(attrs); change.LogoMediaID != nil && named != uuid.Nil && named == teamLogoID(g.Attributes) {
			// The logo the Team has: linked again if an earlier write of it
			// ended without an answer. The change asks nothing new of it,
			// so it is not refused for it.
			if err := s.linkLogo(ctx, g.ID, named); err != nil {
				log.Printf("identity: team logos: group %s: its logo is not linked again: %v", g.ID, err)
			} else {
				s.settleLogo(ctx, g.ID, named)
			}
		}
		if maps.Equal(attrs, g.Attributes) {
			return s.teamProfile(ctx, g), nil
		}
		// The names are in the kept Owner team tree and the managed tree.
		defer s.forgetTeamTree()
		defer s.delegation.ForgetAll()
		updated, err := s.withLogo(ctx, p, g, attrs, func() (Group, error) {
			// Attributes only: no name is sent, so the one Keycloak has
			// stays.
			return s.dir.UpdateGroup(withAuditAction(ctx, teamaudit.ActionTeamProfile), Group{ID: g.ID, Path: g.Path, Attributes: attrs})
		})
		if err != nil {
			return TeamProfile{}, err
		}
		return s.teamProfile(ctx, updated), nil
	}
	var out TeamProfile
	if err := s.allow(p, authz.TypeGroup, authz.Update); err == nil {
		err := s.codes.Locked(ctx, func(ctx context.Context, _ teamcode.Records) error {
			g, err := s.dir.GetGroup(ctx, groupRef)
			if err != nil {
				return err
			}
			out, err = apply(ctx, g)
			return err
		})
		return out, err
	}
	err := s.delegatedWrite(ctx, p, teamaudit.ActionTeamProfile, groupRef, uuid.Nil, authz.Policy.Manages,
		func(ctx context.Context, m authz.TeamManager, target authz.ManagedGroup, g Group) error {
			d := s.delegation.policy.Manages(m, target)
			if !d.Allowed {
				s.deny(ctx, teamaudit.ActionTeamProfile, target.Group, uuid.Nil, d, d.Refusal)
				return decisionError(d)
			}
			var err error
			out, err = apply(asLeader(ctx, d), g)
			return err
		})
	return out, err
}

// teamProfile is g's profile, its logo with its addresses.
func (s *service) teamProfile(ctx context.Context, g Group) TeamProfile {
	out := TeamProfile{
		DisplayNameTr: g.Attributes[TeamAttrDisplayNameTr], DisplayNameEn: g.Attributes[TeamAttrDisplayNameEn],
		DescriptionTr: g.Attributes[TeamAttrDescriptionTr], DescriptionEn: g.Attributes[TeamAttrDescriptionEn],
		TeamLogo: s.teamLogos(ctx, g)[g.ID],
	}
	if id := teamLogoID(g.Attributes); id != uuid.Nil {
		out.LogoMediaID = &id
	}
	return out
}

// teamLogoID is the Media attrs name as the logo; uuid.Nil when they name
// none, or no id.
func teamLogoID(attrs map[string]string) uuid.UUID {
	id, err := uuid.Parse(strings.TrimSpace(attrs[TeamAttrLogo]))
	if err != nil {
		return uuid.Nil
	}
	return id
}

// teamLogos are the logos of the Groups that have one core may show, by
// Group id. The public lists come from Keycloak alone and are answered
// without a logo when core's own Media cannot be read.
func (s *service) teamLogos(ctx context.Context, groups ...Group) map[string]TeamLogo {
	if s.logos == nil {
		return nil
	}
	named := map[string]uuid.UUID{}
	for _, g := range groups {
		if id := teamLogoID(g.Attributes); id != uuid.Nil {
			named[g.ID] = id
		}
	}
	shown, err := s.logos.Shown(ctx, named)
	if err != nil {
		log.Printf("identity: team logos: not shown: %v", err)
		return nil
	}
	out := make(map[string]TeamLogo, len(shown))
	for id, logo := range shown {
		out[id] = TeamLogo{LogoURL: logo.URL, LogoSizes: logo.Sizes}
	}
	return out
}

// withLogo runs write, which writes attrs over those of g, and moves the
// Team's logo with them. g was read inside the Team code lock, which the
// caller holds. A logo other than g's must be the caller's own upload
// (media.TeamLogos.Check), whoever the caller is; it is linked to the Group
// before the write, so the attribute never names a Media nothing keeps, and
// the logos the Group no longer names are unlinked after it.
func (s *service) withLogo(ctx context.Context, p authz.Principal, g Group, attrs map[string]string, write func() (Group, error)) (Group, error) {
	was, named := teamLogoID(g.Attributes), teamLogoID(attrs)
	if raw := strings.TrimSpace(attrs[TeamAttrLogo]); named == uuid.Nil && raw != "" && raw != strings.TrimSpace(g.Attributes[TeamAttrLogo]) {
		return Group{}, ErrInvalid
	}
	if named == was {
		return write()
	}
	if named != uuid.Nil {
		if s.logos == nil {
			return Group{}, ErrInvalid
		}
		uploader, err := uuid.Parse(p.ID)
		if err != nil {
			return Group{}, ErrForbidden
		}
		if err := s.logos.Check(ctx, named, uploader); err != nil {
			return Group{}, err
		}
		if err := s.linkLogo(ctx, g.ID, named); err != nil {
			return Group{}, err
		}
		attrs[TeamAttrLogo] = named.String()
	}
	updated, err := write()
	if err != nil {
		// Refused, or without an answer: the Group says which logo it has.
		// One that cannot be read keeps both links; the next logo write
		// settles them.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logoSettleTimeout)
		defer cancel()
		if fresh, readErr := s.dir.GetGroup(ctx, g.ID); readErr == nil {
			s.settleLogo(ctx, g.ID, teamLogoID(fresh.Attributes))
		}
		return Group{}, err
	}
	s.settleLogo(ctx, g.ID, named)
	return updated, nil
}

// logoSettleTimeout bounds what a logo write tidies up after its answer is
// known.
const logoSettleTimeout = 5 * time.Second

func (s *service) linkLogo(ctx context.Context, groupID string, mediaID uuid.UUID) error {
	if s.logos == nil {
		return nil
	}
	return s.logos.Attach(ctx, groupID, mediaID)
}

// settleLogo unlinks the Group's logos other than the one it names. The
// write stands without it: a link left behind only keeps a Media the next
// logo write unlinks.
func (s *service) settleLogo(ctx context.Context, groupID string, named uuid.UUID) {
	if s.logos == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logoSettleTimeout)
	defer cancel()
	if err := s.logos.Keep(ctx, groupID, named); err != nil {
		log.Printf("identity: team logos: group %s keeps an old logo's link: %v", groupID, err)
	}
}
