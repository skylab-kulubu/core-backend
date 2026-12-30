package media_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// promptly bounds a write that must not wait for a purge.
const promptly = 5 * time.Second

// linkable is a current Media that mediaLinks[link] takes, with its object: a
// News cover is a News image, the others take a Media of no purpose.
func (d mediaDatabase) linkable(t *testing.T, link string) media.Media {
	t.Helper()
	if link != "news cover" {
		return d.withBlob(t, media.PurposeLegacy)
	}
	ctx := context.Background()
	id := uuid.New()
	key := "images/" + id.String() + ".png"
	if err := d.blobs.Put(ctx, key, pngDot(), media.BlobMetadata{ContentType: "image/png"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
		VALUES ($1, 'a.png', 'image/png', $2, 8, 'IMAGE', $3, 'pending')`, id, key, media.PurposeNewsImage); err != nil {
		t.Fatal(err)
	}
	return d.get(t, id)
}

// expiredUpload is a current Media the expiry cleanup purges now.
func (d mediaDatabase) expiredUpload(t *testing.T) media.Media {
	t.Helper()
	return d.expire(t, d.withBlob(t, media.PurposeLegacy))
}

func (d mediaDatabase) expire(t *testing.T, item media.Media) media.Media {
	t.Helper()
	if _, err := d.pool.Exec(context.Background(), `UPDATE media SET expires_at = now() - interval '1 minute' WHERE id = $1`, item.ID); err != nil {
		t.Fatal(err)
	}
	return item
}

// purgeExpiredOne purges item as the expiry cleanup does, with del as object
// storage's delete.
func (d mediaDatabase) purgeExpiredOne(ctx context.Context, item media.Media, del func(key string) error) (bool, error) {
	return d.store.PurgeExpiredBlobIfUnattached(ctx, item.ID, time.Now().UTC(), del)
}

func (d mediaDatabase) deleteBlob(key string) error {
	return d.blobs.Delete(context.Background(), key)
}

func (d mediaDatabase) hasBlob(key string) bool {
	_, ok := d.blobs.Get(key)
	return ok
}

// mediaLinks are ways a record starts using a Media: an Event's cover and
// gallery, a User's picture, a News version's cover, a certificate layout
// and another product's Media attachment.
var mediaLinks = map[string]func(ctx context.Context, d mediaDatabase, tx pgx.Tx, id uuid.UUID) error{
	"event cover": func(ctx context.Context, _ mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO events (id, name, location, owner_team, cover_image_id) VALUES ($1, 'Race', 'YTÜ', 'WEBLAB', $2)`, uuid.New(), id)
		return err
	},
	"event gallery": func(ctx context.Context, _ mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		eventID := uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO events (id, name, location, owner_team) VALUES ($1, 'Race', 'YTÜ', 'WEBLAB')`, eventID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO event_images (event_id, media_id) VALUES ($1, $2)`, eventID, id)
		return err
	},
	"profile picture": func(ctx context.Context, d mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		_, err := tx.Exec(ctx, `UPDATE users SET profile_picture_id = $2 WHERE id = $1`, d.uploader(), id)
		return err
	},
	"news cover": func(ctx context.Context, _ mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		newsID := uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO news (id, kind, created_at, updated_at) VALUES ($1, 'haber', now(), now())`, newsID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO news_versions (id, news_id, number, title, cover, created_at, updated_at)
			VALUES ($1, $2, 1, 'Başlık', jsonb_build_object('mediaId', $3::text, 'alt', 'a'), now(), now())`, uuid.New(), newsID, id)
		return err
	},
	"certificate layout": func(ctx context.Context, d mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO certificate_templates (id, name, owner_team, source_kind, draft_layout, created_by)
			VALUES ($1, 'Race', 'WEBLAB', 'upload', jsonb_build_object('backgroundMediaId', $2::text), $3)`, uuid.New(), id, d.uploader())
		return err
	},
	"another product": func(ctx context.Context, _ mediaDatabase, tx pgx.Tx, id uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO media_attachments (media_id, owner_service, owner_type, owner_id, role)
			VALUES ($1, 'cms', 'page', $2, 'image')`, id, uuid.New())
		return err
	},
}

// link commits one of mediaLinks, giving up after promptly.
func (d mediaDatabase) link(name string, id uuid.UUID) error {
	ctx, cancel := context.WithTimeout(context.Background(), promptly)
	defer cancel()
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error { return mediaLinks[name](ctx, d, tx, id) })
}

func (d mediaDatabase) attachmentCount(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(context.Background(), `SELECT count(*) FROM media_attachments WHERE media_id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func refusedAsNotCurrent(err error) bool {
	var database *pgconn.PgError
	return errors.As(err, &database) && database.Code == "23503" && strings.Contains(database.Message, "is not current")
}

// While object storage deletes, however slowly, the purge holds no lock and
// no connection: Events, Users and other Media links are written at once,
// and so is the purged Media's own row (account erasure clears its
// uploader).
func TestPostgresPurgeHoldsUpNoWriteWhileStorageDeletes(t *testing.T) {
	db := newMediaDatabase(t)
	item := db.expiredUpload(t)
	others := map[string]media.Media{}
	for name := range mediaLinks {
		others[name] = db.linkable(t, name)
	}

	purged, err := db.purgeExpiredOne(context.Background(), item, func(key string) error {
		for name, other := range others {
			if err := db.link(name, other.ID); err != nil {
				t.Errorf("linking another Media (%s) during the deletion: %v", name, err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), promptly)
		defer cancel()
		if _, err := db.pool.Exec(ctx, `UPDATE media SET uploaded_by = NULL WHERE id = $1`, item.ID); err != nil {
			t.Errorf("clearing the uploader during the deletion: %v", err)
		}
		var open int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND xact_start IS NOT NULL AND state LIKE 'idle in transaction%'`).Scan(&open); err != nil || open != 0 {
			t.Errorf("%d transactions open during the deletion, err %v", open, err)
		}
		return db.deleteBlob(key)
	})
	if err != nil || !purged {
		t.Fatalf("purged %v, err %v", purged, err)
	}
	if !db.purged(t, item) {
		t.Fatal("not purged")
	}
	for name, other := range others {
		if db.purged(t, other) || db.attachmentCount(t, other.ID) == 0 {
			t.Errorf("the Media linked during the deletion (%s) was purged or has no Media attachment", name)
		}
	}
}

// A Media whose objects are being deleted cannot be put to use: the link is
// refused at once, and nothing is left pointing at the purged Media.
func TestPostgresPurgeRefusesEveryNewLinkWhileStorageDeletes(t *testing.T) {
	db := newMediaDatabase(t)
	for name := range mediaLinks {
		t.Run(name, func(t *testing.T) {
			item := db.expire(t, db.linkable(t, name))
			purged, err := db.purgeExpiredOne(context.Background(), item, func(key string) error {
				if err := db.link(name, item.ID); !refusedAsNotCurrent(err) {
					t.Errorf("linking the Media during its deletion: %v, want it refused as not current", err)
				}
				if err := db.store.Restore(context.Background(), item.ID); !errors.Is(err, media.ErrPurgeInProgress) {
					t.Errorf("restore during the deletion: %v", err)
				}
				return db.deleteBlob(key)
			})
			if err != nil || !purged {
				t.Fatalf("purged %v, err %v", purged, err)
			}
			if left := db.attachmentCount(t, item.ID); !db.purged(t, item) || left != 0 {
				t.Fatalf("%d Media attachments to the purged Media", left)
			}
		})
	}
}

// A link being written as the purge starts is waited for: once it commits
// the Media is kept, whole; if it is rolled back the Media is purged.
func TestPostgresPurgeWaitsForALinkBeingWritten(t *testing.T) {
	for name, write := range mediaLinks {
		for _, committed := range []bool{true, false} {
			end := map[bool]string{true: "committed", false: "rolled back"}[committed]
			t.Run(name+" "+end, func(t *testing.T) {
				db := newMediaDatabase(t)
				ctx := context.Background()
				item := db.expire(t, db.linkable(t, name))
				tx, err := db.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if err := write(ctx, db, tx, item.ID); err != nil {
					t.Fatal(err)
				}

				type result struct {
					purged bool
					err    error
				}
				done := make(chan result, 1)
				go func() {
					purged, err := db.purgeExpiredOne(ctx, item, db.deleteBlob)
					done <- result{purged, err}
				}()
				testpostgres.WaitForBlockedQuery(t, db.pool, "LOCK TABLE events")
				if !db.hasBlob(item.Key) {
					t.Fatal("the object was deleted while a link was being written")
				}
				if committed {
					err = tx.Commit(ctx)
				} else {
					err = tx.Rollback(ctx)
				}
				if err != nil {
					t.Fatal(err)
				}
				got := <-done
				if got.err != nil || got.purged == committed {
					t.Fatalf("purged %v, err %v", got.purged, got.err)
				}
				if db.purged(t, item) == committed {
					t.Fatalf("object kept %v", db.hasBlob(item.Key))
				}
				if after := db.get(t, item.ID); committed && (after.BlobPurgeStartedAt != nil || after.Status != media.StatusAttached) {
					t.Fatalf("the linked Media is %s, purge started %v", after.Status, after.BlobPurgeStartedAt)
				}
			})
		}
	}
}

// A write that can link a Media and goes on too long makes the purge give up:
// writes queue behind its wait. It claims nothing, counts one failure, does
// not wait again for the next Media, and the next run purges both.
func TestPostgresPurgeGivesUpItsTurnWhenALinkTakesTooLong(t *testing.T) {
	for name, run := range map[string]struct {
		due  string
		pass func(db mediaDatabase) (purged, failed int, err error)
	}{
		"archived": {`UPDATE media SET deleted_at = now() - interval '31 days' WHERE id = $1`, func(db mediaDatabase) (int, int, error) {
			report, err := media.PurgeDeleted(context.Background(), db.store, db.blobs, time.Now().UTC(), media.DefaultBlobRecoveryWindow, 25)
			return report.Purged, report.Failed, err
		}},
		"expired": {`UPDATE media SET expires_at = now() - interval '1 minute' WHERE id = $1`, func(db mediaDatabase) (int, int, error) {
			var reported []error
			report, err := media.PurgeExpired(context.Background(), db.store, db.blobs, time.Now().UTC(), func(err error) { reported = append(reported, err) })
			return report.Purged, report.Failed, errors.Join(append(reported, err)...)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			db := newMediaDatabase(t)
			ctx := context.Background()
			items := []media.Media{db.withBlob(t, media.PurposeLegacy), db.withBlob(t, media.PurposeLegacy)}
			for _, item := range items {
				if _, err := db.pool.Exec(ctx, run.due, item.ID); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := mediaLinks["event cover"](ctx, db, tx, db.withBlob(t, media.PurposeLegacy).ID); err != nil {
				t.Fatal(err)
			}

			purged, failed, err := run.pass(db)
			if purged != 0 || failed != 1 || !errors.Is(err, media.ErrMediaReferencesBusy) {
				t.Fatalf("purged %d, failed %d, err %v", purged, failed, err)
			}
			for _, item := range items {
				if db.get(t, item.ID).BlobPurgeStartedAt != nil || !db.hasBlob(item.Key) {
					t.Fatalf("media %s was claimed or deleted", item.ID)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if purged, failed, err := run.pass(db); purged != 2 || failed != 0 || err != nil {
				t.Fatalf("the next run purged %d, failed %d, err %v", purged, failed, err)
			}
		})
	}
}

// A purge that stops at any point (the process dies, storage or the
// database fails) leaves the Media claimed: not linkable and not restorable,
// with its record saying its objects may still be there. A later pass
// finishes it, and only then is it recorded purged.
func TestPostgresPurgeCutShortIsFinishedByALaterPass(t *testing.T) {
	stopped := errors.New("stopped")
	for name, tc := range map[string]struct {
		// del is storage's delete in the pass that stops; stop ends the
		// pass's context, as a dying process ends its connections.
		del func(db mediaDatabase, item media.Media, stop func(), key string) error
		// left are the objects still there afterwards.
		original, size bool
	}{
		"before the deletion": {
			del:      func(mediaDatabase, media.Media, func(), string) error { return stopped },
			original: true, size: true,
		},
		"after some of its objects went": {
			del: func(db mediaDatabase, item media.Media, _ func(), key string) error {
				if key != item.Key {
					return stopped
				}
				return db.deleteBlob(key)
			},
			size: true,
		},
		"after the deletion, before the record": {
			del: func(db mediaDatabase, item media.Media, stop func(), key string) error {
				if err := db.deleteBlob(key); err != nil {
					return err
				}
				if !db.hasBlob(item.Key) && !db.hasBlob(item.Key+"/card.jpg") {
					stop()
				}
				return nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := newMediaDatabase(t)
			item := db.expiredUpload(t)
			size := item.Key + "/card.jpg"
			if err := db.blobs.Put(context.Background(), size, pngDot(), media.BlobMetadata{ContentType: "image/png"}); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			purged, err := db.purgeExpiredOne(ctx, item, func(key string) error { return tc.del(db, item, stop, key) })
			if err == nil || purged {
				t.Fatalf("the pass cut short: purged %v, err %v", purged, err)
			}
			if db.hasBlob(item.Key) != tc.original || db.hasBlob(size) != tc.size {
				t.Fatalf("left original %v, size %v", db.hasBlob(item.Key), db.hasBlob(size))
			}
			got := db.get(t, item.ID)
			if got.BlobPurgeStartedAt == nil || got.BlobPurgedAt != nil {
				t.Fatalf("purge started %v, purged %v, want only started", got.BlobPurgeStartedAt, got.BlobPurgedAt)
			}
			if err := db.link("event cover", item.ID); !refusedAsNotCurrent(err) {
				t.Fatalf("linking a Media that may be half deleted: %v", err)
			}
			if err := db.store.Restore(context.Background(), item.ID); !errors.Is(err, media.ErrPurgeInProgress) {
				t.Fatalf("restoring it: %v", err)
			}

			report, err := media.PurgeExpired(context.Background(), db.store, db.blobs, time.Now().UTC(), nil)
			if err != nil || report.Purged != 1 || report.Failed != 0 {
				t.Fatalf("the later pass %+v, err %v", report, err)
			}
			if !db.purged(t, item) || db.hasBlob(size) {
				t.Fatal("the later pass left an object")
			}
		})
	}
}

// Two core replicas may purge one Media at once: both delete the same
// objects, one records it, and neither undoes the other, whichever ends
// first or fails.
func TestPostgresTwoPurgesOfOneMediaAtOnceRecordItOnce(t *testing.T) {
	db := newMediaDatabase(t)
	ctx := context.Background()
	item := db.expiredUpload(t)
	first, err := db.purgeExpiredOne(ctx, item, func(key string) error {
		if key != item.Key {
			return db.deleteBlob(key)
		}
		if failed, err := db.purgeExpiredOne(ctx, item, func(string) error { return errors.New("r2 unavailable") }); err == nil || failed {
			t.Errorf("the failing purge: %v, err %v", failed, err)
		}
		if second, err := db.purgeExpiredOne(ctx, item, db.deleteBlob); err != nil || !second {
			t.Errorf("the second purge: %v, err %v", second, err)
		}
		return db.deleteBlob(key)
	})
	if err != nil || first {
		t.Fatalf("the first purge: %v, err %v, want the second's record left as it is", first, err)
	}
	if !db.purged(t, item) {
		t.Fatal("not purged")
	}
}

// cutShortBuckets deletes an object, then fails: the process stopped before
// it could record the deletion.
type cutShortBuckets struct{ media.Buckets }

func (b cutShortBuckets) Delete(ctx context.Context, key string) error {
	if err := b.Buckets.Delete(ctx, key); err != nil {
		return err
	}
	return errors.New("stopped after the deletion")
}

// An Answer file account erasure began to delete may be gone from storage
// while a response still holds it. The archive purge, which would not purge
// a Media in use, leaves it claimed: letting the claim go would let a Media
// with no file be restored. The erasure finishes it.
func TestPostgresArchivePurgeKeepsTheClaimOfAnErasureCutShort(t *testing.T) {
	p := newErasedPerson(t)
	ctx := context.Background()
	p.anonymize(t)
	eraser := media.NewImmediateBlobEraser(p.store, cutShortBuckets{p.buckets()})
	if err := eraser.EnsureErased(ctx, p.answer.ID, time.Now().UTC()); err == nil {
		t.Fatal("the erasure cut short reported success")
	}
	if _, err := p.pool.Exec(ctx, `UPDATE media SET deleted_at = now() - interval '31 days' WHERE id = $1`, p.answer.ID); err != nil {
		t.Fatal(err)
	}

	report, err := media.PurgeDeleted(ctx, p.store, p.buckets(), time.Now().UTC(), media.DefaultBlobRecoveryWindow, 25)
	if err != nil || report.Purged != 0 || report.Referenced != 1 {
		t.Fatalf("archive purge %+v, err %v", report, err)
	}
	if err := p.store.Restore(ctx, p.answer.ID); !errors.Is(err, media.ErrPurgeInProgress) {
		t.Fatalf("restoring an Answer file whose object is gone: %v", err)
	}
	p.eraseProfileMedia(t, p.buckets())
	if !p.gone(t, p.answer) {
		t.Fatal("the erasure did not finish")
	}
}

// purgedDuringRewrite is storage whose metadata rewrite, a copy of the object
// onto itself, overlaps a purge: the object is read before the purge deletes
// it and written after.
type purgedDuringRewrite struct {
	media.Buckets
	public *media.MemoryBlob
	purge  func()
}

func (b purgedDuringRewrite) SetMetadata(ctx context.Context, key string, meta media.BlobMetadata) error {
	data, ok := b.public.Get(key)
	if !ok {
		return media.ErrNotFound
	}
	b.purge()
	return b.public.Put(ctx, key, data, meta)
}

// Account erasure strips the name of club content while the archive purge
// takes the same Media: the rewrite puts back an object the purge deleted
// and recorded, and the erasure deletes it again.
func TestPostgresAccountErasureLeavesNoObjectOfAMediaPurgedDuringItsRewrite(t *testing.T) {
	p := newErasedPerson(t)
	ctx := context.Background()
	p.anonymize(t)
	if _, err := p.pool.Exec(ctx, `UPDATE media SET deleted_at = now() - interval '31 days' WHERE id = $1`, p.poster.ID); err != nil {
		t.Fatal(err)
	}
	purges := 0
	p.eraseProfileMedia(t, purgedDuringRewrite{Buckets: p.buckets(), public: p.blobs, purge: func() {
		purges++
		report, err := media.PurgeDeleted(ctx, p.store, p.buckets(), time.Now().UTC(), media.DefaultBlobRecoveryWindow, 25)
		if err != nil || report.Purged != 1 {
			t.Errorf("the archive purge %+v, err %v", report, err)
		}
	}})
	if purges != 1 {
		t.Fatalf("%d rewrites, want the poster's alone", purges)
	}
	if !p.gone(t, p.poster) {
		t.Fatal("the rewrite left an object of a purged Media")
	}
}

// failingKeysBlob fails to delete some objects.
type failingKeysBlob struct {
	*media.MemoryBlob
	keys map[string]bool
}

func (b failingKeysBlob) Delete(ctx context.Context, key string) error {
	if b.keys[key] {
		return errors.New("r2 unavailable")
	}
	return b.MemoryBlob.Delete(ctx, key)
}

// Archived Media whose objects cannot be deleted hold up none of the others,
// not even when they would fill every batch, and are tried again later.
func TestPostgresArchivePurgeWalksPastMediaItCannotPurge(t *testing.T) {
	db := newMediaDatabase(t)
	ctx := context.Background()
	now := time.Now().UTC()
	archived := func(days int) media.Media {
		item := db.withBlob(t, media.PurposeLegacy)
		if _, err := db.pool.Exec(ctx, `UPDATE media SET deleted_at = $2 WHERE id = $1`, item.ID, now.AddDate(0, 0, -days)); err != nil {
			t.Fatal(err)
		}
		return item
	}
	// The two that fail are the oldest: a batch of two starts with them.
	stuck := []media.Media{archived(50), archived(49)}
	others := []media.Media{archived(40), archived(39), archived(38)}
	failing := failingKeysBlob{MemoryBlob: db.blobs, keys: map[string]bool{stuck[0].Key: true, stuck[1].Key: true}}

	report, err := media.PurgeDeleted(ctx, db.store, failing, now, media.DefaultBlobRecoveryWindow, 2)
	if report.Failed != 2 || report.Purged != 0 {
		t.Fatalf("first run %+v, err %v", report, err)
	}
	for _, item := range stuck {
		if err == nil || !strings.Contains(err.Error(), item.ID.String()) {
			t.Fatalf("error %v does not name media %s", err, item.ID)
		}
	}
	for run := 1; run <= 2; run++ {
		_, _ = media.PurgeDeleted(ctx, db.store, failing, now.Add(time.Duration(run)*time.Hour), media.DefaultBlobRecoveryWindow, 2)
	}
	for _, item := range others {
		if !db.purged(t, item) {
			t.Fatalf("media %s kept behind the ones that failed", item.ID)
		}
	}

	// Storage is back: the next run finishes both.
	report, err = media.PurgeDeleted(ctx, db.store, db.blobs, now.Add(4*time.Hour), media.DefaultBlobRecoveryWindow, 2)
	if err != nil || report.Purged != 2 || report.Failed != 0 {
		t.Fatalf("retry %+v, err %v", report, err)
	}
}
