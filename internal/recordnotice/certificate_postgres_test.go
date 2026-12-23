package recordnotice_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestRevokedCertificates(t *testing.T) {
	o := newOutbox(t)
	ada, leader := o.person("Ada", "Lovelace"), o.person("Leyla", "Test")
	store := certificate.NewPostgresStore(o.pool)
	eventID := uuid.New()
	o.exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'GECEKODU 2026', 'YTÜ', 'SKYTEAM')`, eventID)
	mine, visitor := uuid.New(), uuid.New()
	o.exec(`INSERT INTO tickets (id, event_id, ticket_type, owner_id) VALUES ($1, $2, 'REGISTERED', $3)`, mine, eventID, ada)
	o.exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ada', 'Konuk', 'konuk@example.test')`, visitor, eventID)
	issue := func(ticketID uuid.UUID, serial string, owner *uuid.UUID, email string) {
		t.Helper()
		if _, err := store.Create(t.Context(), certificate.Certificate{EventID: eventID, TicketID: ticketID, OwnerID: owner, Serial: serial,
			RecipientName: "Ada Konuk", RecipientEmail: email, EventName: "GECEKODU 2026", OwnerTeam: "SKYTEAM"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	revoke := func(serial string, by uuid.UUID) {
		t.Helper()
		if c, err := store.Revoke(t.Context(), serial, by); err != nil || c.RevokedAt == nil || c.Serial != serial {
			t.Fatalf("revoked %+v: %v", c, err)
		}
	}
	told := func(serial string) notice {
		return notice{typ: mail.CertificateRevokedType, vars: map[string]any{"FirstName": "Ada", "EventName": "GECEKODU 2026", "Serial": serial, "OwnerTeam": "SKYTEAM", "Theme": "", "EventBannerUrl": ""}}
	}
	member := func(serial string) notice {
		n := told(serial)
		n.person = ada
		return n
	}
	guest := func(serial string) notice {
		n := told(serial)
		n.email, n.name = "konuk@example.test", "Ada Konuk"
		return n
	}

	issue(mine, "UYE-0", &ada, "ada@example.test")
	revoke("UYE-0", leader)
	o.told("off")

	store.NotifyRevocations(true)
	revoke("UYE-0", leader)
	o.told("revoked before")
	issue(mine, "UYE-1", &ada, "ada@example.test")
	revoke("UYE-1", leader)
	o.told("a member's", member("UYE-1"))

	issue(mine, "UYE-2", &ada, "ada@example.test")
	revoke("UYE-2", ada)
	o.told("their own")

	// Issued anew: the revoked one is not told of, the last one is.
	issue(mine, "UYE-3", &ada, "ada@example.test")
	revoke("UYE-3", leader)
	issue(mine, "UYE-4", &ada, "ada@example.test")
	o.told("issued anew")
	revoke("UYE-4", leader)
	o.told("the new one", member("UYE-4"))

	issue(visitor, "MISAFIR-1", nil, "konuk@example.test")
	revoke("MISAFIR-1", leader)
	o.told("a guest's", guest("MISAFIR-1"))
	issue(visitor, "MISAFIR-2", &ada, "konuk@example.test")
	revoke("MISAFIR-2", leader)
	o.told("a guest's, linked", guest("MISAFIR-2"))
	issue(visitor, "MISAFIR-3", nil, "")
	revoke("MISAFIR-3", leader)
	o.told("a guest without an address")

	issue(mine, "UYE-5", &ada, "ada@example.test")
	revoke("UYE-5", leader)
	if _, err := user.NewPostgresStore(o.pool).RequestDeletion(t.Context(), ada, nil); err != nil {
		t.Fatal(err)
	}
	o.told("the person is being erased")
}
