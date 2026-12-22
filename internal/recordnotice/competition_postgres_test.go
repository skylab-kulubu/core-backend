package recordnotice_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competitor"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestCompetitionEntries(t *testing.T) {
	o := newOutbox(t)
	ada, bob, leader := o.person("Ada", "Lovelace"), o.person("Bob", "Test"), o.person("Leyla", "Test")
	store := competitor.NewPostgresStore(o.pool)
	svc := competitor.NewService(store, event.NewPostgresStore(o.pool), authz.NewAuthorizer(authz.DefaultPolicy()))
	lead := authz.Principal{ID: leader.String(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}
	first, second := uuid.New(), uuid.New()
	o.exec(`INSERT INTO events (id, name, location, owner_team, start_date) VALUES ($1, 'GECEKODU', 'Davutpaşa', 'WEBLAB', '2099-04-12 07:00:00+00')`, first)
	o.exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'ARGE Günü', '', 'WEBLAB')`, second)

	enter := func(by authz.Principal, who, eventID uuid.UUID) uuid.UUID {
		t.Helper()
		c, err := svc.Create(t.Context(), by, competitor.CreateInput{UserID: who, EventID: eventID})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	remove := func(by authz.Principal, id uuid.UUID) {
		t.Helper()
		if err := svc.Delete(t.Context(), by, id); err != nil {
			t.Fatal(err)
		}
	}
	reinstate := func(by authz.Principal, id uuid.UUID) {
		t.Helper()
		if _, err := svc.Reinstate(t.Context(), by, id); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(id, who, eventID uuid.UUID, score float64) {
		t.Helper()
		if _, err := svc.Update(t.Context(), lead, id, competitor.UpdateInput{UserID: who, EventID: eventID, Score: &score}); err != nil {
			t.Fatal(err)
		}
	}
	told := func(typ string, who, eventID uuid.UUID) notice {
		vars := map[string]any{"EventId": eventID.String(), "EventName": "GECEKODU", "EventDate": "12.04.2099 10:00", "Venue": "Davutpaşa", "OwnerTeam": "WEBLAB", "Theme": "", "EventBannerUrl": ""}
		if eventID == second {
			vars["EventName"], vars["EventDate"], vars["Venue"] = "ARGE Günü", "", ""
		}
		return notice{typ: typ, person: who, vars: vars}
	}
	added, removed := mail.CompetitionEntryAddedType, mail.CompetitionEntryRemovedType

	remove(lead, enter(lead, bob, second))
	o.told("off")

	store.NotifyEntries(true)
	id := enter(lead, ada, first)
	o.told("entered", told(added, ada, first))
	edit(id, ada, first, 10)
	o.told("scored")
	remove(lead, id)
	remove(lead, id)
	o.told("removed", told(removed, ada, first))
	reinstate(lead, id)
	reinstate(lead, id)
	o.told("brought back", told(added, ada, first))

	remove(lead, id)
	reinstate(lead, id)
	o.told("removed and brought back at once")
	reinstate(lead, id)
	remove(lead, id)
	reinstate(lead, id)
	remove(lead, id)
	o.told("the last of several", told(removed, ada, first))
	reinstate(lead, id)
	o.pass()

	edit(id, bob, first, 10)
	o.told("given to another", told(added, bob, first))
	edit(id, bob, first, 20)
	o.told("scored again")

	self := authz.Principal{ID: ada.String()}
	own := enter(self, ada, first)
	remove(self, own)
	reinstate(self, own)
	o.told("their own")
	remove(lead, own)
	o.exec(`UPDATE events SET status = 'cancelled' WHERE id = $1`, first)
	o.told("cancelled meanwhile")

	over := uuid.New()
	o.exec(`INSERT INTO events (id, name, location, owner_team, start_date) VALUES ($1, 'Geçen yıl', '', 'WEBLAB', now() - interval '1 year')`, over)
	past := enter(lead, ada, over)
	o.told("entered for a result")
	remove(lead, past)
	o.told("removed from an Event that has ended")

	enter(lead, ada, second)
	if _, err := user.NewPostgresStore(o.pool).RequestDeletion(t.Context(), ada, nil); err != nil {
		t.Fatal(err)
	}
	o.told("the person is being erased")
}
