package migrate_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
)

const problemReportImagesVersion = "20261219170000"
const problemReportImagesDown = problemReportImagesVersion + "_problem_report_images.down.sql"

func undoProblemReportImages(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, readDown(t, problemReportImagesDown)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version = `+problemReportImagesVersion); err != nil {
		t.Fatal(err)
	}
}

func TestProblemReportImagesMigration(t *testing.T) {
	ctx := context.Background()
	pool := postgresPool(t)
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(applied int) {
		t.Helper()
		exec(`DELETE FROM schema_migrations WHERE version = ` + problemReportImagesVersion)
		result, err := migrate.ApplyReport(ctx, pool)
		if err != nil || len(result.Applied) != applied || !recorded(t, pool, problemReportImagesVersion) {
			t.Fatalf("wanted %d applied, got %v, error %v", applied, result, err)
		}
	}
	check(0)
	// A valid trigger name with a swapped owner and media column must fail the fingerprint.
	exec(`CREATE OR REPLACE TRIGGER problem_report_images_attachments_insert
 AFTER INSERT ON problem_report_images REFERENCING NEW TABLE AS new_owners
 FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('problem_report','problem_report_image','media_id','report_id')`)
	check(1)
	check(0)

	// A valid trigger can still call a damaged function. Keep its name,
	// signature and the rest of the guard intact for each repair.
	for _, damage := range []struct{ function, from, to string }{
		{"require_problem_report_image", "AND m.expires_at > clock_timestamp()", ""},
		{"require_problem_report_image", "OR EXISTS (SELECT 1 FROM media_attachments WHERE media_id = NEW.media_id)", ""},
		{"require_problem_report_image", "BEGIN", "BEGIN RETURN NEW;"},
		{"expire_problem_report_images", "BEGIN", "BEGIN RETURN NULL;"},
	} {
		var definition string
		if err := pool.QueryRow(ctx, `SELECT pg_get_functiondef(to_regprocedure($1))`, "public."+damage.function+"()").Scan(&definition); err != nil {
			t.Fatal(err)
		}
		broken := strings.Replace(definition, damage.from, damage.to, 1)
		if broken == definition {
			t.Fatalf("did not change %s", damage.function)
		}
		exec(broken)
		check(1)
		check(0)
	}

	person, r1, r2 := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'images@example.test','A','B')`, person)
	exec(`INSERT INTO problem_reports(id,reporter_id,app,team_group_id,kind,description)
 SELECT id,$1,'skyapp',gen_random_uuid(),'bug','A valid example' FROM unnest($2::uuid[]) id`, person, []uuid.UUID{r1, r2})
	image := func(purpose string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO media(id,uploaded_by,file_url,kind,file_type,purpose,visibility,encryption_algorithm,wrapped_data_key,key_version,status,scan_result,expires_at)
 VALUES ($1,$2,'private/test','IMAGE','image/png',$3,'private','test','test',1,'pending','clean',now()+interval '24 hours')`, id, person, purpose)
		return id
	}
	a, b, c, d := image("problem_report_image"), image("problem_report_image"), image("problem_report_image"), image("problem_report_image")
	const add = `INSERT INTO problem_report_images(report_id,media_id,position) VALUES ($1,$2,$3)`
	other := uuid.New()
	exec(`INSERT INTO users(id,email,first_name,last_name) VALUES ($1,'other@example.test','C','D')`, other)
	foreign, scanning, stale := image("problem_report_image"), image("problem_report_image"), image("problem_report_image")
	exec(`UPDATE media SET uploaded_by=$1 WHERE id=$2`, other, foreign)
	exec(`UPDATE media SET status='scanning',scan_result=NULL WHERE id=$1`, scanning)
	exec(`UPDATE media SET expires_at=now() WHERE id=$1`, stale)
	for _, invalid := range []uuid.UUID{uuid.New(), image("team_submission"), image("legacy"), foreign, scanning, stale} {
		if _, err := pool.Exec(ctx, add, r1, invalid, 0); err == nil {
			t.Fatal("ineligible media accepted")
		}
	}
	exec(add+`, ($1,$4,1), ($1,$5,2)`, r1, a, 0, b, c)
	for _, bad := range [][]any{{r1, d, -1}, {r1, d, 3}, {r1, d, 0}, {r2, a, 0}, {uuid.New(), d, 0}} {
		if _, err := pool.Exec(ctx, add, bad...); err == nil {
			t.Fatal("invalid image link accepted")
		}
	}
	if _, err := pool.Exec(ctx, readDown(t, problemReportImagesDown)); err == nil {
		t.Fatal("down removed linked images")
	}
	// An independent attachment, if present, must keep the image even
	// when its report is deleted.
	held := image("problem_report_image")
	exec(add, r2, held, 0)
	exec(`INSERT INTO media_attachments(media_id,owner_service,owner_type,owner_id,role)
		VALUES ($1,'core','problem_report',$2,'problem_report_image')`, held, uuid.NewString())
	exec(`DELETE FROM problem_reports WHERE id=$1`, r2)
	var kept bool
	if err := pool.QueryRow(ctx, `SELECT status='attached' AND expires_at IS NULL FROM media WHERE id=$1`, held).Scan(&kept); err != nil || !kept {
		t.Fatalf("a remaining attachment lost its file: %v", err)
	}
	exec(`DELETE FROM media_attachments WHERE media_id=$1`, held)
	exec(`UPDATE problem_report_images SET media_id=$1 WHERE media_id=$2`, d, a)
	var links int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM media_attachments
 WHERE owner_service='core' AND owner_type='problem_report' AND role='problem_report_image'
 AND owner_id=$1 AND media_id=ANY($2::uuid[])`, r1.String(), []uuid.UUID{b, c, d}).Scan(&links); err != nil || links != 3 {
		t.Fatalf("links %d, error %v", links, err)
	}
	exec(`DELETE FROM problem_reports WHERE id=$1`, r1)
	var expired int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM media m WHERE status='detached' AND expires_at<=statement_timestamp()
 AND NOT EXISTS(SELECT 1 FROM media_attachments ma WHERE ma.media_id=m.id)
 AND id=ANY($1::uuid[])`, []uuid.UUID{a, b, c, d}).Scan(&expired); err != nil || expired != 4 {
		t.Fatalf("expired %d, error %v", expired, err)
	}
	undoProblemReportImages(t, pool)
	var preserved bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.problem_report_images') IS NULL
 AND NOT EXISTS(SELECT 1 FROM media_role_purposes() WHERE role='problem_report_image')
 AND NOT EXISTS(SELECT 1 FROM media_roles_without_legacy() WHERE role='problem_report_image')
 AND media_purpose_fits_role('core','team_submission','team_submission')
 AND NOT media_purpose_fits_role('core','team_submission','legacy')`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("down changed existing roles or kept screenshot role: %v", err)
	}
	check(1)
}
