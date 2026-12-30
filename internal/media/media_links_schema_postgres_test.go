package media_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// notMediaLinks are the columns that name a Media without using it: a purge
// need not wait for them, and they may name one that is purged.
var notMediaLinks = map[string]string{
	"account_deletion_media.media_id":            "an account erasure's list of uploads to purge",
	"account_deletion_requests.profile_media_id": "the profile picture an account erasure is to purge",
	"event_ticket_images.cover_media_id":         "the cover a crop was drawn on; the Event's own cover is the link",
	"media_legacy_answer_moves.media_id":         "the record of a file's move to the private bucket",
	"media_read_links.media_id":                  "the access log of private Media",
	"media_scan_rejections.media_id":             "the record of a Media the malware scan refused",
	"news_media_removals.media_id":               "the record of a Media taken off a News",
}

// unguardedMediaColumns are the columns that can name a Media (a foreign key
// to media, or a UUID named …media_id) and that a write can set to one being
// purged. A column is guarded, on INSERT and on UPDATE alike, by a trigger
// that refuses a Media that is not current, or by one that writes the
// column's Media attachment: media_attachments has that guard itself.
func unguardedMediaColumns(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT c.relname || '.' || a.attname
		FROM pg_class c
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND a.atttypid = 'uuid'::regtype
		  AND (a.attname LIKE '%media\_id' OR EXISTS (
			SELECT 1 FROM pg_constraint k
			WHERE k.conrelid = c.oid AND k.contype = 'f' AND k.confrelid = 'public.media'::regclass AND a.attnum = ANY (k.conkey)))
		  AND EXISTS (
			-- pg_trigger.tgtype's bits of INSERT and UPDATE.
			SELECT 1 FROM (VALUES (4), (16)) AS written (bit)
			WHERE NOT EXISTS (
				SELECT 1 FROM pg_trigger t
				JOIN pg_proc p ON p.oid = t.tgfoid
				WHERE t.tgrelid = c.oid AND t.tgenabled IN ('O', 'A') AND (t.tgtype::int & written.bit) <> 0
				  AND ((p.prosrc LIKE '%is not current%' AND a.attnum = ANY (t.tgattr))
					OR (p.prosrc LIKE '%INSERT INTO media_attachments%' AND t.tgattr::text = ''
						AND (a.attname::text = ANY (string_to_array(encode(t.tgargs, 'escape'), '\000'))
							OR (t.tgnargs = 0 AND p.prosrc ~ ('\m' || a.attname || '\M')))))))
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return columns
}

// While a purge deletes a Media's objects no lock is held, so the database
// itself must refuse a new link to it, from every table that can hold one. A
// new column that names a Media needs a trigger (sync_core_media_attachments,
// docs/media-lifecycle.md), or a line in notMediaLinks that says why not. A
// Media named inside a JSON column cannot be told from the schema.
func TestPostgresEveryMediaLinkRefusesAClaimedMedia(t *testing.T) {
	pool := testpostgres.StartMigrated(t)
	ctx := context.Background()
	unguarded := unguardedMediaColumns(t, pool)
	for _, column := range unguarded {
		if _, known := notMediaLinks[column]; !known {
			t.Errorf("%s can link a Media that is being purged: no trigger refuses it", column)
		}
	}
	for column := range notMediaLinks {
		if !slices.Contains(unguarded, column) {
			t.Errorf("%s is guarded or gone: take it out of notMediaLinks", column)
		}
	}

	// The check itself: a table without a trigger is found, one guarded on
	// INSERT alone is too, and with both triggers it is not.
	const added = "new_links.picture_id"
	for _, step := range []struct {
		statement string
		found     bool
	}{
		{`CREATE TABLE new_links (id UUID PRIMARY KEY, picture_id UUID REFERENCES media (id))`, true},
		{`CREATE TRIGGER new_links_insert AFTER INSERT ON new_links REFERENCING NEW TABLE AS new_owners
			FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('event', 'event_cover', 'id', 'picture_id')`, true},
		{`CREATE TRIGGER new_links_update AFTER UPDATE ON new_links REFERENCING OLD TABLE AS old_owners NEW TABLE AS new_owners
			FOR EACH STATEMENT EXECUTE FUNCTION sync_core_media_attachments('event', 'event_cover', 'id', 'picture_id')`, false},
	} {
		if _, err := pool.Exec(ctx, step.statement); err != nil {
			t.Fatal(err)
		}
		if found := slices.Contains(unguardedMediaColumns(t, pool), added); found != step.found {
			t.Errorf("after %q: found %v, want %v", step.statement, found, step.found)
		}
	}
}
