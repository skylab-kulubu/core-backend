package commpref

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

// KindTeamWork is a Team's work in its workspace: its tasks' notifications
// (docs/communication-preferences.md "Team work"). It is no News kind:
// Kind.valid refuses it, so no unsubscribe link, audience or recipient
// question takes one, the e-mail master switch leaves it alone and nobody
// follows a Team by it. Its category is the top Team's, whose workspace it
// is. On until the person turns it off.
const KindTeamWork Kind = "calisma"

// teamWorkSwitch reports whether c on ch is a Team's work switch. E-mail
// alone has one; the inbox item is always written.
func teamWorkSwitch(ch Channel, c Category) bool {
	return ch == ChannelEmail && c.Scope == ScopeTeam && c.Kind == KindTeamWork && groupIDPattern.MatchString(c.GroupID)
}

// parseTeamWork reads "team:<groupId>:calisma"; false for any other text.
func parseTeamWork(raw string) (Category, bool) {
	rest, team := strings.CutPrefix(raw, string(ScopeTeam)+":")
	id, work := strings.CutSuffix(rest, ":"+string(KindTeamWork))
	return Team(id, KindTeamWork), team && work
}

// hasTeamWork reports whether a person with membership m has the switch of
// team id: they are in it, or in a team below it, and it is a top team.
func (t *Tree) hasTeamWork(m Membership, id string) bool {
	node, ok := t.teams[id]
	return ok && node.ParentID == "" && m.Teams[id]
}

func teamWorkCells(settings []Setting, groupID string) ChannelCells {
	return ChannelCells{ChannelEmail: onUnlessOff(ExplicitOf(settings, ChannelEmail), Team(groupID, KindTeamWork))}
}

// TeamWorkChannels are the channels each of people lets the work of the top
// Team groupID reach them on, in SkyNotify's names: email, or none; everyone
// asked is in the answer. While the phone's switches are on (phone.go) push is
// there too, for the Team's tasks alone. The inbox is not in it: it has no
// switch. One
// query, no Keycloak read, whether preferences are on or off. When it cannot
// be read nobody's answer is guessed.
func (s *Service) TeamWorkChannels(ctx context.Context, groupID string, people []uuid.UUID) (map[uuid.UUID][]string, error) {
	settings, err := s.store.ListPeople(ctx, people)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]string, len(people))
	for _, person := range people {
		out[person] = []string{}
		if teamWorkCells(settings[person], groupID)[ChannelEmail].Effective {
			out[person] = []string{string(ChannelEmail)}
		}
		if s.phone && pushCell(settings[person], Team(groupID, KindTeamWork)).Effective {
			out[person] = append(out[person], string(ChannelPush))
		}
	}
	return out, nil
}
