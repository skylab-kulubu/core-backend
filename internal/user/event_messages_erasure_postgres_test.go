package user_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/eventmessage"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestAnonymizationDetachesEventMessages(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx := t.Context()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	users := user.NewPostgresStore(pool)
	actor, other, ev := uuid.New(), uuid.New(), uuid.New()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,email,first_name,last_name) VALUES
        ($1,'actor@example.org','First','Person'),($2,'other@example.org','Other','Person')`, actor, other)
	exec(`INSERT INTO events(id,name,location,owner_team) VALUES ($1,'Event','Hall','WEBLAB')`, ev)
	owner, guest, unrelated := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO tickets(id,event_id,ticket_type,owner_id,guest_email) VALUES
        ($1,$4,'REGISTERED',$5,''),($2,$4,'GUEST',NULL,'Guest@example.org'),($3,$4,'GUEST',NULL,'unrelated@example.org')`,
		owner, guest, unrelated, ev, actor)
	message, kept := uuid.New(), uuid.New()
	exec(`INSERT INTO event_messages(id,event_id,created_by,request_hash,title,body,audience,
        created_at,due_at,next_attempt_at,status,started_at,attempts,people)
        VALUES ($1,$3,$4,repeat('a',64),'Title','Body',ARRAY['active'],
            now()-interval '2 minutes',now()-interval '1 minute',now(),'sending',now(),1,1),
        ($2,$3,$5,repeat('b',64),'Other','Text',ARRAY['active'],
            now(),now()+interval '1 minute',now()+interval '1 minute','queued',NULL,0,0)`,
		message, kept, ev, actor, other)
	for _, id := range []uuid.UUID{owner, guest, unrelated} {
		exec(`INSERT INTO event_message_sends(message_id,ticket_id,pending_hash,pending_email_off,pending_attempt)
            VALUES ($1,$2,decode(repeat('ab',32),'hex'),true,1)`, message, id)
	}
	if _, err := users.RequestDeletion(ctx, actor, nil); err != nil {
		t.Fatal(err)
	}
	store := eventmessage.NewPostgresStore(pool)
	if err := store.WithEvent(teamaudit.WithActor(ctx, teamaudit.Actor{ID: actor}), ev, true, func(eventmessage.Tx) error {
		t.Fatal("deletion-pending actor could write")
		return nil
	}); !errors.Is(err, eventmessage.ErrForbidden) {
		t.Fatal("missing account guard")
	}
	for range 2 {
		if err := users.AnonymizeAccount(ctx, actor, time.Now().UTC(), []string{"guest@example.org"}); err != nil {
			t.Fatal(err)
		}
		var correct bool
		if err := pool.QueryRow(ctx, `SELECT
            EXISTS (SELECT 1 FROM event_messages WHERE id=$1 AND created_by IS NULL AND request_hash IS NULL
                AND status='sending' AND title='Title' AND body='Body' AND people=1)
            AND EXISTS (SELECT 1 FROM event_messages WHERE id=$2 AND created_by=$3 AND request_hash=repeat('b',64) AND status='queued')
            AND count(*)=3 AND count(pending_hash)=1 AND count(pending_email_off)=1 AND count(pending_attempt)=1
            AND bool_and((ticket_id=$4)=(pending_hash IS NOT NULL))
            FROM event_message_sends WHERE message_id=$1`, message, kept, other, unrelated).Scan(&correct); err != nil || !correct {
			t.Fatalf("erasure scope: %v", err)
		}
	}
	svc := eventmessage.Service{Store: store, Authz: authz.NewAuthorizer(authz.DefaultPolicy())}
	items, err := svc.List(ctx, authz.Principal{ID: other.String(), Groups: []string{"/UYELER/ARGE/WEBLAB/LIDERLER"}}, ev)
	if err != nil || len(items) != 2 || items[1].ID != message || items[1].Details == nil || items[1].CreatedBy.ID != nil || items[1].CreatedBy.Name != user.DeletedDisplayName {
		t.Fatalf("erased author projection: %v", err)
	}
}
