package problemreport

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

func reportImageStore(t *testing.T) (*PostgresStore, uuid.UUID, uuid.UUID) {
	t.Helper()
	pool := testpostgres.Start(t)
	if err := migrate.Apply(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	owner, other := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{owner, other} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,email,first_name,last_name) VALUES ($1,$2,'A','B')`,
			id, id.String()+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	return NewPostgresStore(pool), owner, other
}

func pendingScreenshot(t *testing.T, s *PostgresStore, owner uuid.UUID, mime string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO media (
 id,file_type,file_url,file_size,uploaded_by,kind,purpose,visibility,serving_policy_applied,
 width,height,encryption_algorithm,wrapped_data_key,key_version,status,scan_result,expires_at)
 VALUES ($1,$2,$3,1024,$4,'IMAGE','problem_report_image','private',true,
 2560,1280,'aes-256-gcm-chunked-v1','vault:v1:AAAA',1,'pending','clean',now()+interval '24 hours')`,
		id, mime, "private/images/"+uuid.NewString(), owner)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func requireInvalidImages(t *testing.T, err error) {
	t.Helper()
	var bad *InvalidError
	if !errors.As(err, &bad) || !slices.Equal(bad.Fields, []string{"mediaIds"}) || err.Error() != "problem_report_invalid" {
		t.Fatalf("expected only the public image validation error, got %T", err)
	}
}

func TestPostgresProblemReportImages(t *testing.T) {
	ctx := t.Context()
	s, person, other := reportImageStore(t)
	team := uuid.New()
	plain := Input{App: "skyapp", Kind: "bug", Description: "Ekran boş kaldı."}
	key := bytes.Repeat([]byte{1}, 32)
	legacy, err := s.Create(ctx, person, team, plain, key)
	if err != nil {
		t.Fatal(err)
	}
	plain.MediaIDs = []uuid.UUID{}
	if r, err := s.Create(ctx, person, team, plain, key); err != nil || r.ID != legacy.ID || len(r.MediaIDs) != 0 {
		t.Fatalf("empty list must replay a report without uploads: %v", err)
	}

	in := plain
	in.MediaIDs = []uuid.UUID{
		pendingScreenshot(t, s, person, "image/png"),
		pendingScreenshot(t, s, person, "image/jpeg"),
		pendingScreenshot(t, s, person, "image/png"),
	}
	// Deliberately different from media row lock order.
	slices.SortFunc(in.MediaIDs, func(a, b uuid.UUID) int { return bytes.Compare(b[:], a[:]) })
	want := slices.Clone(in.MediaIDs)
	if _, err := s.Create(ctx, person, team, in, key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("images added on replay: %v", err)
	}
	key = bytes.Repeat([]byte{2}, 32)
	r, err := s.Create(ctx, person, team, in, key)
	if err != nil || !slices.Equal(r.MediaIDs, want) {
		t.Fatalf("ordered create: %v", err)
	}
	var linked int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM problem_report_images i
 JOIN media m ON m.id=i.media_id JOIN media_attachments a ON a.media_id=m.id
 WHERE i.report_id=$1 AND a.owner_id=$1::uuid::text AND a.owner_service='core'
 AND a.owner_type='problem_report' AND a.role='problem_report_image'
 AND m.status='attached' AND m.expires_at IS NULL AND i.media_id=($2::uuid[])[i.position+1]`, r.ID, want).Scan(&linked); err != nil || linked != 3 {
		t.Fatalf("persisted links: %d, %v", linked, err)
	}
	ref := reportRef{app: in.App, team: team, reporter: person}
	// Team updates lock just reportCols, even on reports with images.
	locked, err := scanReport(s.pool.QueryRow(ctx, `SELECT `+reportCols+` FROM problem_reports r
 WHERE r.id=$1 AND r.app=$2 AND r.team_group_id=$3 AND r.reporter_id=$4 AND `+visibleReport+`
 FOR UPDATE OF r`, r.ID, ref.app, ref.team, ref.reporter))
	if err != nil || locked.ID != r.ID || !locked.UpdatedAt.Equal(r.UpdatedAt) || len(locked.MediaIDs) != 0 {
		t.Fatalf("base report projection for team update: %v", err)
	}
	if ids, err := s.reportImages(ctx, r.ID, ref); err != nil || !slices.Equal(ids, want) {
		t.Fatalf("authorized images: %v", err)
	}
	for _, stale := range []reportRef{
		{app: "old", team: team, reporter: person},
		{app: in.App, team: uuid.New(), reporter: person},
		{app: in.App, team: team, reporter: other},
	} {
		if ids, err := s.reportImages(ctx, r.ID, stale); !errors.Is(err, ErrNotFound) || len(ids) != 0 {
			t.Fatal("images visible under a stale authorization scope")
		}
	}
	if mine, err := s.Mine(ctx, other); err != nil || len(mine) != 0 {
		t.Fatal("another person's reports visible")
	}
	// The personal list is the same query as without screenshots.
	if mine, err := s.Mine(ctx, person); err != nil || len(mine) != 2 || mine[0].ID != r.ID || len(mine[0].MediaIDs) != 0 {
		t.Fatalf("screenshot ids in mine: %v", err)
	}
	_, err = s.Create(ctx, person, team, in, nil)
	requireInvalidImages(t, err)

	for range dailyLimit - 2 {
		if _, err := s.Create(ctx, person, team, plain, nil); err != nil {
			t.Fatal(err)
		}
	}
	reordered := in
	reordered.MediaIDs = slices.Clone(want)
	slices.Reverse(reordered.MediaIDs)
	if _, err := s.Create(ctx, person, team, reordered, key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("reorder at quota: %v", err)
	}
	if _, err := s.Create(ctx, person, team, plain, key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("images omitted at quota: %v", err)
	}
	// No read may expose a screenshot whose object is unavailable. This
	// must not allow reusing the key for a different set of uploads.
	if _, err := s.pool.Exec(ctx, `UPDATE media SET deleted_at=now() WHERE id=$1`, want[0]); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.reportImages(ctx, r.ID, ref); err != nil || !slices.Equal(ids, want[1:]) {
		t.Fatalf("archived image visible: %v", err)
	}
	if retry, err := s.Create(ctx, person, uuid.New(), in, key); err != nil || retry.ID != r.ID {
		t.Fatalf("exact replay at quota: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE users SET account_state='deletion_pending', deletion_requested_at=now() WHERE id=$1`, person); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, person, team, in, key); !errors.Is(err, ErrForbidden) {
		t.Fatalf("inactive replay: %v", err)
	}
	if ids, err := s.reportImages(ctx, r.ID, ref); !errors.Is(err, ErrNotFound) || len(ids) != 0 {
		t.Fatal("images visible after erasure request")
	}
	if mine, err := s.Mine(ctx, person); err != nil || len(mine) != 0 {
		t.Fatal("own images visible after erasure request")
	}
}

func TestPostgresProblemReportImageValidation(t *testing.T) {
	ctx := t.Context()
	s, person, other := reportImageStore(t)
	team := uuid.New()
	first := pendingScreenshot(t, s, person, "image/png")
	reject := func(t *testing.T, ids ...uuid.UUID) {
		t.Helper()
		in := Input{App: "skyapp", Kind: "other", Description: "Görsel yüklenmedi.", MediaIDs: ids}
		_, err := s.Create(ctx, person, team, in, nil)
		requireInvalidImages(t, err)
	}
	reject(t, uuid.Nil)
	reject(t, first, first)
	reject(t, first, uuid.New(), uuid.New(), uuid.New())
	reject(t, first, uuid.New())
	reject(t, first, pendingScreenshot(t, s, other, "image/png"))
	reject(t, first, pendingScreenshot(t, s, person, "image/webp"))

	for name, change := range map[string]string{
		"scanning":   "status='scanning', scan_result=NULL",
		"unscanned":  "scan_result=NULL",
		"rejected":   "status='rejected', scan_result='infected'",
		"detached":   "status='detached'",
		"expired":    "expires_at=now()",
		"no expiry":  "expires_at=NULL",
		"deleted":    "deleted_at=now()",
		"purging":    "blob_purge_started_at=now()",
		"purged":     "blob_purged_at=now()",
		"purpose":    "purpose='legacy'",
		"kind":       "kind='FILE'",
		"public":     "visibility='public', encryption_algorithm=NULL, wrapped_data_key=NULL, key_version=NULL",
		"object":     "file_url='images/test'",
		"unwrapped":  "wrapped_data_key=''",
		"policy":     "serving_policy_applied=false",
		"oversize":   "file_size=10485761",
		"dimensions": "width=2561",
	} {
		t.Run(name, func(t *testing.T) {
			id := pendingScreenshot(t, s, person, "image/jpeg")
			if _, err := s.pool.Exec(ctx, "UPDATE media SET "+change+" WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			reject(t, first, id)
		})
	}

	// A failure after the report insert must also roll back the first
	// position. Simulate the database's last-line guard rejecting the next.
	if _, err := s.pool.Exec(ctx, `
 CREATE FUNCTION refuse_second_image() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   RAISE EXCEPTION 'invalid image' USING ERRCODE='23514', CONSTRAINT='problem_report_image_invalid';
 END $$;
 CREATE TRIGGER refuse_second BEFORE INSERT ON problem_report_images FOR EACH ROW
 WHEN (NEW.position=1) EXECUTE FUNCTION refuse_second_image()`); err != nil {
		t.Fatal(err)
	}
	reject(t, first, pendingScreenshot(t, s, person, "image/jpeg"))
	var clean bool
	if err := s.pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM problem_reports)
 AND NOT EXISTS (SELECT FROM problem_report_images)
 AND NOT EXISTS (SELECT FROM media_attachments WHERE media_id=$1)
 AND EXISTS (SELECT FROM media WHERE id=$1 AND status='pending' AND expires_at IS NOT NULL)`, first).Scan(&clean); err != nil || !clean {
		t.Fatalf("invalid request consumed a report slot or changed a valid image: %v", err)
	}
}

func TestPostgresProblemReportImageRace(t *testing.T) {
	ctx := t.Context()
	s, person, _ := reportImageStore(t)
	team := uuid.New()
	id := pendingScreenshot(t, s, person, "image/png")
	in := Input{App: "skyapp", Kind: "bug", Description: "Ekran boş kaldı.", MediaIDs: []uuid.UUID{id}}

	// Invalidate an upload while Create is waiting for its row. The request
	// started with a valid snapshot but must see the committed change.
	gate, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `UPDATE media SET expires_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Create(ctx, person, team, in, nil)
		done <- err
	}()
	testpostgres.WaitForBlockedQuery(t, s.pool, "ORDER BY m.id FOR UPDATE OF m")
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireInvalidImages(t, <-done)

	// Concurrent writes with the same key replay one report. Independent
	// writes for the same upload have one winner.
	for _, replay := range []bool{true, false} {
		in.MediaIDs = []uuid.UUID{pendingScreenshot(t, s, person, "image/jpeg")}
		var key []byte
		if replay {
			key = bytes.Repeat([]byte{3}, 32)
		}
		var wg sync.WaitGroup
		var results [2]Report
		var errs [2]error
		for i := range results {
			wg.Go(func() {
				results[i], errs[i] = s.Create(ctx, person, team, in, key)
			})
		}
		wg.Wait()
		if replay {
			if errs[0] != nil || errs[1] != nil || results[0].ID == uuid.Nil || results[0].ID != results[1].ID {
				t.Fatal("concurrent replay did not return the same report")
			}
		} else {
			if (errs[0] == nil) == (errs[1] == nil) {
				t.Fatal("concurrent independent writes must attach exactly once")
			}
			requireInvalidImages(t, errors.Join(errs[:]...))
		}
	}
	if mine, err := s.Mine(ctx, person); err != nil || len(mine) != 2 {
		t.Fatalf("unexpected report count after races: %v", err)
	}
}

// Naming another person's upload is refused at once: Create neither waits
// for that row's lock nor takes it.
func TestPostgresProblemReportImageLocksOnlyOwnUploads(t *testing.T) {
	ctx := t.Context()
	s, person, other := reportImageStore(t)
	team := uuid.New()
	mine, theirs := pendingScreenshot(t, s, person, "image/png"), pendingScreenshot(t, s, other, "image/png")
	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT 1 FROM media WHERE id=$1 FOR UPDATE`, theirs); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]uuid.UUID{{theirs}, {mine, theirs}} {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		started := time.Now()
		_, err := s.Create(bounded, person, team, Input{App: "skyapp", Kind: "bug", Description: "Ekran boş kaldı.", MediaIDs: ids}, nil)
		cancel()
		requireInvalidImages(t, err)
		if time.Since(started) > 3*time.Second {
			t.Fatal("waited on another person's upload")
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresProblemReportImageApp(t *testing.T) {
	ctx := t.Context()
	s, person, _ := reportImageStore(t)
	team := uuid.New()
	key := bytes.Repeat([]byte{4}, 32)
	in := Input{App: "another", Kind: "bug", Description: "Ekran boş kaldı."}
	plain, err := s.Create(ctx, person, team, in, key)
	if err != nil {
		t.Fatal(err)
	}
	in.MediaIDs = []uuid.UUID{}
	if r, err := s.Create(ctx, person, team, in, key); err != nil || r.ID != plain.ID {
		t.Fatalf("text-only replay for another app: %v", err)
	}
	in.MediaIDs = []uuid.UUID{pendingScreenshot(t, s, person, "image/png")}
	if _, err := s.Create(ctx, person, team, in, key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("a changed request must conflict before checking the upload: %v", err)
	}
	key = bytes.Repeat([]byte{5}, 32)
	_, err = s.Create(ctx, person, team, in, key)
	requireInvalidImages(t, err)
	// The failed attempt must leave both the upload and the key available.
	in.App = "skyapp"
	r, err := s.Create(ctx, person, team, in, key)
	if err != nil || !slices.Equal(r.MediaIDs, in.MediaIDs) {
		t.Fatalf("upload not available to the original app: %v", err)
	}
	in.App = "another"
	if _, err := s.Create(ctx, person, team, in, key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("app changed on replay: %v", err)
	}
	// Even a misplaced database row must not grant access through the
	// other app, including a replay with an otherwise matching request.
	if _, err := s.pool.Exec(ctx, `UPDATE problem_reports SET app=$2 WHERE id=$1`, r.ID, in.App); err != nil {
		t.Fatal(err)
	}
	ref := reportRef{app: in.App, team: team, reporter: person}
	if ids, err := s.reportImages(ctx, r.ID, ref); err != nil || len(ids) != 0 {
		t.Fatal("another app could read a misplaced screenshot")
	}
	_, err = s.Create(ctx, person, team, in, key)
	requireInvalidImages(t, err)
}
