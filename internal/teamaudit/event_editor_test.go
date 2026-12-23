package teamaudit

import (
	"testing"

	"github.com/google/uuid"
)

// An event editor's row: the Ticket actions an Event's editor takes
// without being Privileged or a Leader (a GECEKODU member, an Event's
// Co-organizer, docs/co-organizers.md), a resend and a link renewal among
// them; never a Team's own action.
func TestEventEditorBasisActions(t *testing.T) {
	t.Parallel()
	for _, action := range []Action{ActionTicketCancel, ActionTicketRestore, ActionTicketPromote, ActionTicketImport, ActionTicketImportPreview, ActionTicketExport, ActionRaffleDraw, ActionRaffleForfeit, ActionEventMessageSend, ActionEventMessageCancel, ActionTicketResend, ActionTicketLinkRenew} {
		r := Record{
			Actor:   Actor{ID: uuid.New(), Basis: BasisEventEditor, ViaGroupID: uuid.NewString(), Client: "core-frontend"},
			Action:  action,
			GroupID: uuid.NewString(), GroupPath: "/UYELER/ARGE/WEBLAB",
			After: &State{EventID: uuid.NewString(), TicketID: uuid.NewString()},
		}
		if _, bad := r.normalize(); bad != "" {
			t.Errorf("%s: %s", action, bad)
		}
	}
	r := validRecord()
	r.Actor.Basis, r.Actor.ViaGroupID = BasisEventEditor, uuid.NewString()
	if _, bad := r.normalize(); bad != "invalid_basis" {
		t.Errorf("member.add as an event editor: %q", bad)
	}
}

func TestClubEventMessageBasis(t *testing.T) {
	for _, a := range []Action{ActionEventMessageSend, ActionEventMessageCancel} {
		r := Record{Actor: Actor{ID: uuid.New(), Basis: BasisEventEditor}, Action: a, After: &State{EventID: uuid.NewString()}}
		if _, bad := r.normalize(); bad != "" {
			t.Fatalf("club message: %s", bad)
		}
		r.Actor.ViaGroupID = uuid.NewString()
		if _, bad := r.normalize(); bad == "" {
			t.Fatal("club message via invented group")
		}
		r.Actor.ViaGroupID = ""
		r.GroupPath = "/UYELER/ARGE/WEBLAB"
		if _, bad := r.normalize(); bad == "" {
			t.Fatal("path without team")
		}
		r.GroupID = uuid.NewString()
		if _, bad := r.normalize(); bad == "" {
			t.Fatal("team editor without via")
		}
		r.GroupID, r.GroupPath = "", ""
		r.Action = ActionRaffleDraw
		if _, bad := r.normalize(); bad == "" {
			t.Fatal("unrelated action gained a groupless basis")
		}
	}
}
