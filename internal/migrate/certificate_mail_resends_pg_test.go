package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const certificateMailResendsVersion = "20261226330000"

// Up, down and up again: a certificate has a request key once, kept as its
// digest alone, and its rows go with it.
func TestCertificateMailResendsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	if err := exec(readDown(t, certificateMailResendsVersion+"_certificate_mail_resends.down.sql")); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM schema_migrations WHERE version = ` + certificateMailResendsVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, certificateMailResendsVersion) {
		t.Fatalf("up again: %v", err)
	}

	eventID := uuid.New()
	if err := exec(`INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'ARTLAB', 'YTÜ', 'ARTLAB')`, eventID); err != nil {
		t.Fatal(err)
	}
	certificates := []uuid.UUID{uuid.New(), uuid.New()}
	for i, id := range certificates {
		ticketID, serial := uuid.New(), "SERIAL"+string(rune('1'+i))
		if err := exec(`INSERT INTO tickets (id, event_id, ticket_type, guest_first_name, guest_last_name, guest_email) VALUES ($1, $2, 'GUEST', 'Ada', 'Lovelace', $3)`, ticketID, eventID, serial+"@example.com"); err != nil {
			t.Fatal(err)
		}
		if err := exec(`INSERT INTO certificates (id, event_id, ticket_id, serial, recipient_name, recipient_email, event_name, owner_team, verify_url)
			VALUES ($1, $2, $3, $4, 'Ada Lovelace', 'ada@example.com', 'ARTLAB', 'ARTLAB', 'https://skyl.app/c/' || $4::text)`, id, eventID, ticketID, serial); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(certificate uuid.UUID, hash *string) error {
		return exec(`INSERT INTO certificate_mail_resends (certificate_id, queued, request_hash) VALUES ($1, true, $2)`, certificate, hash)
	}
	key, plain := strings.Repeat("a", 64), "3f0e8e0a"
	for name, err := range map[string]error{
		"a key": insert(certificates[0], &key), "another certificate's": insert(certificates[1], &key),
		"no key": insert(certificates[0], nil), "no key again": insert(certificates[0], nil),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := insert(certificates[0], &key); err == nil {
		t.Error("one key twice accepted")
	}
	if err := insert(certificates[0], &plain); err == nil {
		t.Error("a plain key accepted")
	}
	if err := exec(`DELETE FROM certificates WHERE id = $1`, certificates[0]); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM certificate_mail_resends`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("%d rows left, %v", left, err)
	}
}
