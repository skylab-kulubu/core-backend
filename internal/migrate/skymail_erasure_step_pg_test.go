package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const skyMailStepVersion = "20261207130000"

// SkyMail's erasure step (ADR-0100): the step CHECK takes erase_skymail
// beside every other step; the down refuses once a checkpoint holds it (it
// is completion proof), and goes back to the list before it otherwise.
func TestSkyMailErasureStep(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !recorded(t, pool, skyMailStepVersion) {
		t.Fatal("not recorded")
	}
	if user.DeletionStepEraseSkyMail != "erase_skymail" {
		t.Fatalf("step %q", user.DeletionStepEraseSkyMail)
	}
	store := user.NewPostgresStore(pool)
	subject := uuid.New()
	if _, _, err := user.NewService(store).Ensure(ctx, subject, user.Profile{Email: "skymail-step@example.test"}); err != nil {
		t.Fatal(err)
	}
	request, err := store.RequestDeletion(ctx, subject, nil)
	if err != nil {
		t.Fatal(err)
	}
	down := readDown(t, skyMailStepVersion+"_account_erasure_skymail_step.down.sql")

	// No checkpoint yet: the down goes back, erase_skymail refused, and up
	// again.
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatalf("down without a checkpoint: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO account_deletion_steps (request_id, step) VALUES ($1, 'erase_skymail')`, request.ID); err == nil {
		t.Fatal("the CHECK before took erase_skymail")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+skyMailStepVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}

	for _, step := range []string{"erase_skymail", "erase_skynotify", "erase_cms", "erase_forms", "anonymize_core"} {
		if _, err := pool.Exec(ctx, `INSERT INTO account_deletion_steps (request_id, step) VALUES ($1, $2)`, request.ID, step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "completion proof") {
		t.Fatalf("down over a checkpoint: %v", err)
	}

	// The SkyNotify rename's row lost: its fingerprint holds once this
	// version is recorded, so the rename does not run again over SkyMail's
	// checkpoint.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+skyNotifyNamesVersion); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if !recorded(t, pool, skyNotifyNamesVersion) {
		t.Fatal("the rename's version not recorded again")
	}
	var skymail, skynotify int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE step = 'erase_skymail'), count(*) FILTER (WHERE step = 'erase_skynotify')
		FROM account_deletion_steps WHERE request_id = $1`, request.ID).Scan(&skymail, &skynotify); err != nil {
		t.Fatal(err)
	}
	if skymail != 1 || skynotify != 1 {
		t.Fatalf("erase_skymail %d, erase_skynotify %d after a second start; want 1 and 1", skymail, skynotify)
	}
}
