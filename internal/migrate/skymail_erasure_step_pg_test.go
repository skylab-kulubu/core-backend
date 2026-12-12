package migrate_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

const (
	skyMailStepVersion          = "20261212220000"
	skyMailValidationVersion    = "20261212220100"
	skyMailValidationVersionInt = int64(20261212220100)
)

// The CHECK allows SkyMail alongside the existing steps. Rollback must
// preserve the checkpoint once it is proof of completion.
func TestSkyMailErasureStep(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	// A separate transaction validates the rows, after the ALTER lock is released.
	if err := migrate.ApplyBefore(ctx, pool, skyMailValidationVersionInt); err != nil {
		t.Fatal(err)
	}
	checkValidation := func(want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint
			WHERE conrelid = 'account_deletion_steps'::regclass
			  AND conname = 'account_deletion_steps_step_check'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want || recorded(t, pool, skyMailValidationVersion) != want {
			t.Fatalf("step constraint validated = %v, want validation and record = %v", got, want)
		}
	}
	if !recorded(t, pool, skyMailStepVersion) || !recorded(t, pool, "20261207140000") {
		t.Fatal("missing SkyMail step or mail outbox migration")
	}
	checkValidation(false)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	checkValidation(true)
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
	if _, err := pool.Exec(ctx, readDown(t, skyMailValidationVersion+"_validate_account_erasure_skymail_step.down.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatalf("down without a checkpoint: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO account_deletion_steps (request_id, step) VALUES ($1, 'erase_skymail')`, request.ID); err == nil {
		t.Fatal("the CHECK before took erase_skymail")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (`+skyMailStepVersion+`,`+skyMailValidationVersion+`)`); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	checkValidation(true)

	for _, step := range []string{"erase_skymail", "erase_skynotify", "erase_cms", "erase_forms", "anonymize_core"} {
		if _, err := pool.Exec(ctx, `INSERT INTO account_deletion_steps (request_id, step) VALUES ($1, $2)`, request.ID, step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	if _, err := pool.Exec(ctx, down); err == nil || !strings.Contains(err.Error(), "completion proof") {
		t.Fatalf("down over a checkpoint: %v", err)
	}

	// The earlier branch installed the same validated CHECK under a single
	// version. The two new records must not replay that SQL.
	const priorVersion = "20261207130000"
	if _, err := pool.Exec(ctx, `
		INSERT INTO schema_migrations (version) VALUES (`+priorVersion+`);
		DELETE FROM schema_migrations WHERE version IN (`+skyMailStepVersion+`,`+skyMailValidationVersion+`)`); err != nil {
		t.Fatal(err)
	}
	checkRecorded := func(want ...int64) {
		t.Helper()
		report, err := migrate.ApplyReport(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Applied) != 0 || !slices.Equal(report.Recorded, want) {
			t.Fatalf("expected only the missing records %v, got %+v", want, report)
		}
		checkValidation(true)
	}
	checkRecorded(skyMailStepVersionInt, skyMailValidationVersionInt)
	if !recorded(t, pool, priorVersion) {
		t.Fatal("missing earlier SkyMail version")
	}
	// With all relevant records lost, the constraint still proves the
	// rename ran. Replaying it would overwrite SkyMail's checkpoint.
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version IN (
		`+priorVersion+`,`+skyNotifyNamesVersion+`,`+skyMailStepVersion+`,`+skyMailValidationVersion+`)`); err != nil {
		t.Fatal(err)
	}
	checkRecorded(skyNotifyNamesVersionInt, skyMailStepVersionInt, skyMailValidationVersionInt)
	checkRecorded()
	var skymail, skynotify int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE step = 'erase_skymail'), count(*) FILTER (WHERE step = 'erase_skynotify')
		FROM account_deletion_steps WHERE request_id = $1`, request.ID).Scan(&skymail, &skynotify); err != nil {
		t.Fatal(err)
	}
	if skymail != 1 || skynotify != 1 {
		t.Fatalf("erase_skymail %d, erase_skynotify %d after a second start; want 1 and 1", skymail, skynotify)
	}
}
