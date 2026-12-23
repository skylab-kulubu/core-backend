package media_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestProblemReportImageLifecycle(t *testing.T) {
	ctx := context.Background()
	db := newPrivateDatabase(t)
	p := erasedPerson{privateDatabase: db, users: user.NewPostgresStore(db.pool), person: db.uploader()}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Use the private fixture's encrypted PNG and mark the synthetic scan clean.
	screenshot := func() media.Media {
		t.Helper()
		image := db.upload(t, media.PurposeAnswerFile)
		exec(`UPDATE media SET purpose=$1, scan_result='clean' WHERE id=$2`, media.PurposeProblemReportImage, image.ID)
		return db.get(t, image.ID)
	}
	link := func(item media.Media) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec(`INSERT INTO problem_reports(id,reporter_id,app,team_group_id,kind,description)
 VALUES ($1,$2,'skyapp',gen_random_uuid(),'bug','Test report text')`, id, p.person)
		exec(`INSERT INTO problem_report_images(report_id,media_id,position) VALUES ($1,$2,0)`, id, item.ID)
		return id
	}
	sweep := func(at time.Time, want media.ExpiryReport) {
		t.Helper()
		report, err := media.PurgeExpired(ctx, db.store, p.buckets(), at, nil)
		if err != nil || report != want {
			t.Fatalf("expiry pass %+v, want %+v, error %v", report, want, err)
		}
	}

	abandoned, item := screenshot(), screenshot()
	id := link(item)
	if got := db.get(t, item.ID); got.Status != media.StatusAttached || got.ExpiresAt != nil {
		t.Fatal("link did not cancel expiry")
	}
	sweep(time.Now().Add(25*time.Hour), media.ExpiryReport{Purged: 1})
	if !p.gone(t, abandoned) || p.gone(t, item) {
		t.Fatal("unexpected pending expiry")
	}

	// Even a missing projection in media_attachments cannot make a live
	// report lose its object. Restore it before testing the normal cascade.
	exec(`DELETE FROM media_attachments WHERE media_id=$1`, item.ID)
	sweep(time.Now().Add(31*24*time.Hour), media.ExpiryReport{Kept: 1})
	exec(`INSERT INTO media_attachments(media_id,owner_service,owner_type,owner_id,role)
 VALUES ($1,'core','problem_report',$2,'problem_report_image')`, item.ID, id.String())
	exec(`DELETE FROM problem_reports WHERE id=$1`, id)
	sweep(time.Now().Add(time.Minute), media.ExpiryReport{Purged: 1})
	if !p.gone(t, item) {
		t.Fatal("report deletion kept the private object")
	}

	linked, pending := screenshot(), screenshot()
	link(linked)
	request, err := p.users.RequestDeletion(ctx, p.person, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.request = request
	p.anonymize(t)
	if !slices.Equal(p.recorded(t), sortedIDs(linked, pending)) {
		t.Fatal("missing screenshot erasure records")
	}
	if got := db.get(t, linked.ID); got.UploadedBy != uuid.Nil || got.Status != media.StatusDetached {
		t.Fatal("report link or uploader survived anonymization")
	}
	p.eraseProfileMedia(t, p.buckets())
	if !p.gone(t, linked) || !p.gone(t, pending) || len(p.recorded(t)) != 0 {
		t.Fatal("erasure kept a screenshot or deletion record")
	}
}
