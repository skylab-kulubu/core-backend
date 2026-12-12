package main

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/coreevents"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/memberstate"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/skykit-go/events"
)

// coreEventParts is the publishing side of core's Integration events
// (docs/core-events.md), with EVENTS_PUBLISH_ENABLED=true: the publisher (a
// confirm channel on core's publishing connection), the outbox's relay and
// the record of people's relations whose changes are the events.
type coreEventParts struct {
	publisher *events.Publisher
	relay     *coreevents.Relay
	recorder  *memberstate.Recorder
}

// newCoreEvents builds the publishing side when config turns it on; nil
// when off. It publishes on publishing, core's one publishing connection,
// which the consumer's delayed retries share. On, it needs Keycloak: the recorder reads the people it
// publishes about (identity.ClubMembers), and without Keycloak it would read
// everyone as gone; core does not start.
func newCoreEvents(config eventsSettings, publishing *events.PublishConnection, pool *pgxpool.Pool, members *identity.ClubMembers, logf func(string, ...any)) *coreEventParts {
	if !config.Publish {
		return nil
	}
	if !members.Enabled() {
		obslog.Fatalf("%s=true needs Keycloak (KEYCLOAK_URL): core reads the people it publishes about", eventsPublishEnv)
	}
	publisher := events.NewPublisher(publishing, coreevents.Exchange, eventsAppID)
	relay := coreevents.NewRelay(pool, publisher, coreevents.RelayOptions{Logf: logf})
	recorder := memberstate.NewRecorder(pool, members, memberstate.Options{Relay: relay, Logf: logf})
	return &coreEventParts{publisher: publisher, relay: relay, recorder: recorder}
}

// memberMarks is what core's own membership writes tell the record
// (memberstate.Recorder).
type memberMarks interface {
	MarkBefore(ctx context.Context, sub uuid.UUID) error
	MarkAfter(ctx context.Context, sub uuid.UUID) error
	WakeReconcile()
}

// memberWatch sits under the Team audit record (identityDirectory) and
// marks the person of every membership write of core's (the member routes,
// a handover, an expired term's removal): durably before the write, read at
// once after it. A mark that cannot be written before stops the write, as
// an audit row that cannot be opened does (teamaudit.ErrUnavailable, 503):
// the change would otherwise go unpublished. A Group
// moved or deleted through core moves its members' relations without a
// write of theirs: it brings the hourly pass forward.
type memberWatch struct {
	identity.Directory
	marks memberMarks
	logf  func(string, ...any)
}

func (w *memberWatch) AddMember(ctx context.Context, groupID string, userID uuid.UUID) error {
	return w.write(ctx, userID, func() error { return w.Directory.AddMember(ctx, groupID, userID) })
}

func (w *memberWatch) RemoveMember(ctx context.Context, groupID string, userID uuid.UUID) error {
	return w.write(ctx, userID, func() error { return w.Directory.RemoveMember(ctx, groupID, userID) })
}

func (w *memberWatch) write(ctx context.Context, userID uuid.UUID, do func() error) error {
	if err := w.marks.MarkBefore(ctx, userID); err != nil {
		// As an audit row that cannot be opened: 503 audit_unavailable.
		return fmt.Errorf("%w: member events mark: %v", teamaudit.ErrUnavailable, err)
	}
	err := do()
	// Whatever the write answered (it may have happened before a timeout),
	// the person is read now; the mark before stays if this one fails.
	if markErr := w.marks.MarkAfter(context.WithoutCancel(ctx), userID); markErr != nil {
		w.logf(`{"event":"member_state_mark_failed","level":"warn","subject":%q,"error":%q}`, userID.String(), markErr.Error())
	}
	return err
}

func (w *memberWatch) MoveGroup(ctx context.Context, id, parentID string) (identity.Group, error) {
	moved, err := w.Directory.MoveGroup(ctx, id, parentID)
	if err == nil {
		w.marks.WakeReconcile()
	}
	return moved, err
}

func (w *memberWatch) DeleteGroup(ctx context.Context, groupID string) error {
	err := w.Directory.DeleteGroup(ctx, groupID)
	if err == nil {
		w.marks.WakeReconcile()
	}
	return err
}

// accountWatch sits under the accounts' writes (identity.UserAccounts) and
// marks the person whose account core turns off or on (the console's
// enable and disable, core.account.disabled and core.account.enabled) as
// memberWatch does a membership write: durably before, at once after.
// Keycloak's admin USER event marks them too; this one does not wait for
// it, and a lost one does not lose the change.
type accountWatch struct {
	identity.AccountDirectory
	watch *memberWatch
}

func (w *accountWatch) SetEnabled(ctx context.Context, id uuid.UUID, enabled bool) error {
	return w.watch.write(ctx, id, func() error { return w.AccountDirectory.SetEnabled(ctx, id, enabled) })
}

// accountDirectory is the accounts' directory: dir, with accountWatch over
// it while core's events are on (core not nil).
func accountDirectory(dir identity.AccountDirectory, core *coreEventParts, logf func(string, ...any)) identity.AccountDirectory {
	if core == nil {
		return dir
	}
	return &accountWatch{AccountDirectory: dir, watch: &memberWatch{marks: core.recorder, logf: logf}}
}
