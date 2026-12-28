package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const (
	predictionsVersion = "20261228210000"
	predictionsDown    = predictionsVersion + "_competition_predictions.down.sql"
)

// Files of predictions and the answer keys (docs/competition-predictions.md): up
// runs again over itself; a row has what its state says, its file attached in
// its role and detached when it goes; an account being deleted is named in none.
// Down refuses while a prediction was sent, and drops the tables without (the
// role tables lose only its rows); up again.
func TestCompetitionPredictionsMigration(t *testing.T) {
	pool := postgresPool(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := seedCompetition(t, ctx, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// fits are whether each role takes its own purpose, one a file of before
	// them, and whether an older role still takes its own.
	fits := func() (own, legacy, other bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT media_purpose_fits_role('core', 'competition_answer_key', 'competition_answer_key')
				AND media_purpose_fits_role('core', 'competition_prediction', 'competition_prediction')
				AND NOT media_purpose_fits_role('core', 'competition_prediction', 'competition_answer_key'),
			media_purpose_fits_role('core', 'competition_answer_key', 'legacy') OR media_purpose_fits_role('core', 'competition_prediction', 'legacy'),
			media_purpose_fits_role('core', 'competition_submission', 'competition_submission')`,
			pgx.QueryExecModeSimpleProtocol).Scan(&own, &legacy, &other); err != nil {
			t.Fatal(err)
		}
		return own, legacy, other
	}
	again := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'
			AND table_name IN ('competition_metric_keys', 'competition_predictions')`).Scan(&got); err != nil || got != want {
			t.Fatalf("%d tables (%v), want %d", got, err, want)
		}
		must(`DELETE FROM schema_migrations WHERE version = ` + predictionsVersion)
		if err := migrate.Apply(ctx, pool); err != nil || !recorded(t, pool, predictionsVersion) {
			t.Fatalf("up again: %v", err)
		}
		if own, legacy, other := fits(); !own || legacy || !other {
			t.Fatalf("fits %v, legacy %v, competition_submission %v", own, legacy, other)
		}
	}
	again(2)

	file := func(purpose string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		must(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'tahmin.csv', 'text/csv', $2, 8, 'FILE', $3, 'pending')`, id, "files/"+id.String(), purpose)
		return id
	}
	attached := func(id uuid.UUID, role string, owner uuid.UUID) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments WHERE media_id = $1 AND owner_service = 'core'
			AND owner_type = $2 AND role = $2 AND owner_id = $3`, id, role, owner.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	key := `INSERT INTO competition_metric_keys (stage_id, competition_id, media_id, split_seed, metric, id_column, value_column, row_count)
		VALUES ($1, $2, $3, decode(repeat('ab', $4), 'hex'), $5, $6, 'label', $7)`
	prediction := `INSERT INTO competition_predictions (id, competition_id, stage_id, entrant_id, media_id, submitted_by, submitted_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())`
	answers, sent, id := file("competition_answer_key"), file("competition_prediction"), uuid.New()
	must(key, r.stage, r.competition, answers, 32, "rmse", "id", 10)
	must(prediction, id, r.competition, r.stage, r.entrant, sent, r.user)
	if a, b := attached(answers, "competition_answer_key", r.stage), attached(sent, "competition_prediction", id); a != 1 || b != 1 {
		t.Fatalf("%d attachments of the key, %d of the prediction", a, b)
	}
	other := uuid.New()
	must(`INSERT INTO competitions (id, event_id, name) VALUES ($1, $2, 'Başka')`, other, r.event)
	const fresh = `UPDATE competition_predictions SET `
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"competition_metric_keys_pkey", key, []any{r.stage, r.competition, file("competition_answer_key"), 32, "rmse", "id", 10}},
		{"competition_metric_keys_stage_fkey", key, []any{uuid.New(), other, file("competition_answer_key"), 32, "rmse", "id", 10}},
		{"competition_metric_keys_seed_check", `UPDATE competition_metric_keys SET split_seed = decode('ab', 'hex')`, nil},
		{"competition_metric_keys_metric_check", `UPDATE competition_metric_keys SET metric = 'auc'`, nil},
		{"competition_metric_keys_columns_check", `UPDATE competition_metric_keys SET id_column = ''`, nil},
		{"competition_metric_keys_rows_check", `UPDATE competition_metric_keys SET row_count = 1`, nil},
		{"competition_predictions_media_key", prediction, []any{uuid.New(), r.competition, r.stage, r.entrant, sent, nil}},
		{"competition_predictions_stage_fkey", prediction, []any{uuid.New(), other, r.stage, r.entrant, file("competition_prediction"), nil}},
		{"competition_predictions_file_check", fresh + `media_id = NULL`, nil},
		{"competition_predictions_state_check", fresh + `state = 'late'`, nil},
		{"competition_predictions_scores_check", fresh + `state = 'scored', public_score = 1`, nil},
		{"competition_predictions_scores_check", fresh + `public_score = 1, private_score = 1`, nil},
		{"competition_predictions_failure_check", fresh + `state = 'failed'`, nil},
		{"competition_predictions_failure_check", fresh + `state = 'scored', public_score = 1, private_score = 1, failure = 'value'`, nil},
	} {
		if _, name := pgCode(exec(c.sql, c.args...)); name != c.name {
			t.Errorf("violates %q, want %s", name, c.name)
		}
	}

	leaving := uuid.New()
	must(`INSERT INTO users (id, email) VALUES ($1, 'leaving@example.test')`, leaving)
	must(fresh+`submitted_by = $1`, leaving)
	must(`UPDATE users SET account_state = 'deletion_pending' WHERE id = $1`, leaving)
	if code, name := pgCode(exec(fresh+`submitted_by = $1`, leaving)); code != "23514" || name != "active_account_reference" {
		t.Errorf("an account being deleted: %s %s", code, name)
	}

	if err := exec(readDown(t, predictionsDown)); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("down with a prediction: %v", err)
	}
	// What the erasure and the retention sweep write.
	must(fresh + `submitted_by = NULL, media_id = NULL, state = 'failed', failure = 'removed'`)
	if n := attached(sent, "competition_prediction", id); n != 0 {
		t.Fatalf("%d attachments after the file went", n)
	}
	must(`DELETE FROM competition_predictions`)
	must(readDown(t, predictionsDown))
	must(readDown(t, predictionsDown))
	if n := attached(answers, "competition_answer_key", r.stage); n != 0 {
		t.Fatalf("%d attachments of a key that is gone", n)
	}
	if own, _, other := fits(); own || !other {
		t.Fatalf("after down: own %v, competition_submission %v", own, other)
	}
	again(0)
}
