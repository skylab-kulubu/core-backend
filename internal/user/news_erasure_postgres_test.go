package user_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/migrate"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type newsErasure struct {
	t             *testing.T
	pool          *pgxpool.Pool
	users         *user.PostgresStore
	person, other uuid.UUID
}

func newNewsErasure(t *testing.T) newsErasure {
	t.Helper()
	pool := testpostgres.Start(t)
	ctx := context.Background()
	if err := migrate.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	w := newsErasure{t: t, pool: pool, users: user.NewPostgresStore(pool), person: uuid.New(), other: uuid.New()}
	for id, p := range map[uuid.UUID]user.Profile{
		w.person: {Email: "isil.oz@example.test", FirstName: "Işıl", LastName: "Öz"},
		w.other:  {Email: "other@example.test", FirstName: "Ali", LastName: "Veli"},
	} {
		if _, _, err := user.NewService(w.users).Ensure(ctx, id, p); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w newsErasure) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatalf("%v\n%s", err, sql)
	}
}

func (w newsErasure) text(sql string, args ...any) string {
	w.t.Helper()
	var v string
	if err := w.pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		w.t.Fatalf("%v\n%s", err, sql)
	}
	return v
}

// news is a News of by with its first draft, written by them, then by writers.
func (w newsErasure) news(source string, by uuid.UUID, writers ...uuid.UUID) (id, draft uuid.UUID) {
	w.t.Helper()
	id = uuid.New()
	w.exec(`INSERT INTO news (id, kind, source, created_by, created_at, updated_at) VALUES ($1, 'haber', $2, $3, now(), now())`, id, source, by)
	return id, w.draft(id, 1, by, writers...)
}

func (w newsErasure) draft(newsID uuid.UUID, number int, by uuid.UUID, writers ...uuid.UUID) uuid.UUID {
	w.t.Helper()
	id := uuid.New()
	w.exec(`INSERT INTO news_versions (id, news_id, number, title, change_note, created_by, created_at, updated_by, updated_at, others_wrote)
		VALUES ($1, $2, $3, 'Işıl Öz kazandı', 'yazım', $4, now(), $4, now(), false)`, id, newsID, number, by)
	for _, writer := range writers {
		w.exec(`UPDATE news_versions SET updated_by = $2 WHERE id = $1`, id, writer)
	}
	w.exec(`UPDATE news SET draft_version_id = $1 WHERE id = $2`, id, newsID)
	return id
}

// publish makes the draft the live version: sent by one, decided by another.
func (w newsErasure) publish(newsID, version, submitted, leader, decided uuid.UUID, note string) {
	w.t.Helper()
	w.exec(`UPDATE news SET draft_version_id = NULL WHERE id = $1`, newsID)
	w.exec(`UPDATE news_versions SET state = 'in_review', submitted_by = $2, submitted_at = now(), leader_reviewed_by = $3 WHERE id = $1`, version, submitted, leader)
	w.exec(`UPDATE news_versions SET state = 'approved', approval = 'approved', decided_by = $2, decided_at = now(), decision_note = $3 WHERE id = $1`,
		version, decided, note)
	w.exec(`WITH live AS (UPDATE news_versions SET state = 'live', published_at = now() WHERE id = $1)
		UPDATE news SET live_version_id = $1, published_slug = 'haber-' || $2::uuid::text, inscribed_state = 'live' WHERE id = $2`, version, newsID)
}

// comeBack returns the draft to its writer, by a Leader with a note.
func (w newsErasure) comeBack(newsID, version, submitted, leader uuid.UUID, note string) {
	w.t.Helper()
	w.exec(`UPDATE news SET draft_version_id = NULL WHERE id = $1`, newsID)
	w.exec(`UPDATE news_versions SET state = 'leader_review', submitted_by = $2, submitted_at = now() WHERE id = $1`, version, submitted)
	w.exec(`UPDATE news_versions SET state = 'returned', leader_reviewed_by = $2, decision_note = $3 WHERE id = $1`, version, leader, note)
}

func (w newsErasure) erase() map[string]int64 {
	w.t.Helper()
	ctx := context.Background()
	if _, err := w.users.RequestDeletion(ctx, w.person, nil); err != nil {
		w.t.Fatal(err)
	}
	counts, err := w.users.AnonymizeAccountCounted(ctx, w.person, time.Now().UTC(), nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return counts
}

func newsCounts(counts map[string]int64) map[string]int64 {
	out := maps.Clone(counts)
	delete(out, user.FormRespondentsErasedCount)
	delete(out, user.ClubMembershipsErasedCount)
	return out
}

// The drafts only the person wrote go, and a News that was nothing else with
// them. A draft somebody else wrote on, first or last, one nobody knows of, an
// import's, and everything ever sent stay.
func TestAnonymizationDeletesThePersonsNewsDrafts(t *testing.T) {
	w := newNewsErasure(t)
	alone, _ := w.news("panel", w.person)
	trashed, _ := w.news("panel", w.person)
	w.exec(`UPDATE news SET trashed_at = now(), trashed_by = $2 WHERE id = $1`, trashed, w.person)
	shared, _ := w.news("panel", w.person, w.other)
	touched, _ := w.news("panel", w.person, w.other, w.person)
	unknown, before := w.news("panel", w.person)
	w.exec(`UPDATE news_versions SET others_wrote = NULL WHERE id = $1`, before)
	imported, _ := w.news("import", w.person)
	others, _ := w.news("panel", w.other)
	live, first := w.news("panel", w.person)
	w.publish(live, first, w.person, w.other, w.other, "tamam")
	second := w.draft(live, 2, w.person)
	returned, sent := w.news("panel", w.person)
	w.comeBack(returned, sent, w.person, w.other, "kısalt")
	w.draft(returned, 2, w.person)
	image := uuid.New()
	w.exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, uploaded_by)
		VALUES ($1, 'a.jpg', 'image/jpeg', 'images/a.jpg', 8, 'IMAGE', 'news_image', 'pending', $2)`, image, w.other)
	w.exec(`UPDATE news_versions SET cover = jsonb_build_object('mediaId', $2::text, 'alt', 'Kapak') WHERE id = $1`, second, image)

	counts := newsCounts(w.erase())
	names := map[uuid.UUID]string{alone: "alone", trashed: "trashed", shared: "shared", touched: "touched", unknown: "unknown", imported: "imported", others: "others", live: "live", returned: "returned"}
	got := map[string]string{}
	for id, name := range names {
		got[name] = w.text(`SELECT COALESCE((SELECT n.revision || ':' || COALESCE((SELECT string_agg(v.number || v.state, ',' ORDER BY v.number)
			FROM news_versions v WHERE v.news_id = n.id), '') FROM news n WHERE n.id = $1), 'gone')`, id)
	}
	want := map[string]string{"alone": "gone", "trashed": "gone", "shared": "1:1draft", "touched": "1:1draft", "unknown": "1:1draft", "imported": "1:1draft", "others": "1:1draft",
		"live": "2:1live", "returned": "2:1returned"}
	if !maps.Equal(got, want) {
		t.Fatalf("News %v\nwant %v", got, want)
	}
	if s := w.text(`SELECT status || ' ' || round(extract(epoch FROM expires_at - now()) / 86400) FROM media WHERE id = $1`, image); s != "detached 7" {
		t.Fatalf("the deleted draft's Media: %s", s)
	}
	if n := w.text(`SELECT count(*)::text FROM news n JOIN news_versions v ON v.news_id = n.id
		WHERE $1 IN (n.created_by, v.created_by, v.updated_by, v.submitted_by)`, w.person); n != "0" {
		t.Fatalf("%s rows still name the person", n)
	}
	// Six News and the version left in each.
	if want := map[string]int64{user.NewsDraftsErasedCount: 4, user.NewsRecordsErasedCount: 2, user.NewsRowsAnonymizedCount: 12,
		user.NewsEventsAnonymizedCount: 0, user.NewsNoticesErasedCount: 0, user.NewsNotesClearedCount: 0}; !maps.Equal(counts, want) {
		t.Fatalf("proof %v, want %v", counts, want)
	}
}

// What is published stays as it is, but for who made it: every column that
// named the person is empty, with the notes they wrote and the ones that name
// them; the notices to them go. Another's rows are left alone.
func TestAnonymizationForgetsThePersonInNews(t *testing.T) {
	w := newNewsErasure(t)
	theirs, version := w.news("panel", w.person)
	w.publish(theirs, version, w.person, w.person, w.person, "onay notum")
	w.exec(`UPDATE news SET unpublished_at = now(), unpublished_by = $2, archived_at = now(), archived_by = $2 WHERE id = $1`, theirs, w.person)
	returned, sent := w.news("panel", w.other)
	w.comeBack(returned, sent, w.other, w.person, "kısalt")
	named, about := w.news("panel", w.other)
	w.publish(named, about, w.other, w.other, w.other, "IŞIL ÖZ ile konuştum")
	plain, untouched := w.news("panel", w.other)
	w.publish(plain, untouched, w.other, w.other, w.other, "tamam")
	for _, row := range []struct {
		news, version, by uuid.UUID
		note              string
	}{{theirs, version, w.person, "uygunsuz"}, {plain, untouched, w.other, "başlık"}} {
		image := uuid.New()
		w.exec(`INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status)
			VALUES ($1, 'a.jpg', 'image/jpeg', $2, 8, 'IMAGE', 'news_image', 'pending')`, image, "images/"+image.String())
		w.exec(`INSERT INTO news_media_removals (news_id, media_id, removed_by, reason, removed_at) VALUES ($1, $2, $3, $4, now())`, row.news, image, row.by, row.note)
		w.exec(`INSERT INTO news_surface_requests (news_id, version_id, surface, state, asked_at, decided_by, decided_at, note)
			VALUES ($1, $2, 'artlab', 'accepted', now(), $3, now(), $4)`, row.news, row.version, row.by, row.note)
		w.exec(`INSERT INTO news_surface_pins (surface, news_id, pinned_until, pinned_by, pinned_at) VALUES ('artlab', $1, now() + interval '1 day', $2, now())`,
			row.news, row.by)
		w.exec(`INSERT INTO news_notices (id, kind, news_id, audience, person_id, created_at, due_at) VALUES (gen_random_uuid(), 'decided', $1, 'person', $2, now(), now())`,
			row.news, row.by)
		for _, kind := range []string{"approved", "reapplied"} {
			w.exec(`INSERT INTO news_events (id, news_id, version_number, kind, occurred_at, actor_id, actor_basis, note)
				VALUES (gen_random_uuid(), $1, 1, $2, now(), $3, 'approver', $4)`, row.news, kind, row.by, row.note)
		}
	}
	w.exec(`INSERT INTO news_events (id, news_id, kind, occurred_at, actor_id, note) VALUES (gen_random_uuid(), $1, 'returned', now(), $2, 'isil.oz@example.test yazsın')`,
		returned, w.other)

	// content is what the versions show, without who and the notes.
	content := func() string {
		return w.text(`SELECT string_agg((to_jsonb(v) - ARRAY['created_by', 'updated_by', 'submitted_by', 'leader_reviewed_by', 'decided_by', 'decision_note'])::text,
			E'\n' ORDER BY v.id) FROM news_versions v`)
	}
	before := content()
	counts := newsCounts(w.erase())
	if after := content(); after != before {
		t.Fatalf("the versions changed:\n%s\n---\n%s", before, after)
	}
	everything := w.text(`SELECT concat_ws(E'\n', (SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news r),
		(SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_versions r), (SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_media_removals r),
		(SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_surface_requests r), (SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_surface_pins r),
		(SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_notices r), (SELECT string_agg(to_jsonb(r)::text, E'\n') FROM news_events r))`)
	if n := w.text(`SELECT (length($1::text) - length(replace($1::text, $2::text, '')))::text`, everything, w.person.String()); n != "0" {
		t.Fatalf("the person is still named:\n%s", everything)
	}
	for sql, want := range map[string]string{
		`SELECT string_agg(COALESCE(v.decision_note, '-'), ',' ORDER BY v.decision_note) FROM news_versions v`:                "tamam,-,-,-",
		`SELECT string_agg(COALESCE(reason, '-'), ',' ORDER BY reason) FROM news_media_removals`:                              "başlık,-",
		`SELECT string_agg(state || ' ' || COALESCE(note, '-'), ',' ORDER BY note) FROM news_surface_requests`:                "accepted başlık,accepted -",
		`SELECT count(*) || ' ' || count(pinned_by) FROM news_surface_pins`:                                                   "2 1",
		`SELECT count(*) || ' ' || count(person_id) FROM news_notices`:                                                        "1 1",
		`SELECT count(*) || ' ' || count(actor_id) || ' ' || count(note) FROM news_events`:                                    "5 3 2",
		`SELECT count(*) || ' ' || count(*) FILTER (WHERE inscribed_state = 'live' AND published_slug IS NOT NULL) FROM news`: "4 3",
	} {
		if got := w.text(sql); got != want {
			t.Errorf("%s\n%s, want %s", sql, got, want)
		}
	}
	// The record, two versions, a removal, an answer and a pin; the notes that
	// name them are a decision's and an audit row's.
	if want := map[string]int64{user.NewsDraftsErasedCount: 0, user.NewsRecordsErasedCount: 0, user.NewsRowsAnonymizedCount: 6,
		user.NewsEventsAnonymizedCount: 2, user.NewsNoticesErasedCount: 1, user.NewsNotesClearedCount: 2}; !maps.Equal(counts, want) {
		t.Fatalf("proof %v, want %v", counts, want)
	}
}

// A publication under way holds its News and then reads who sent it: the
// erasure waits for the News before it holds the person, so neither stops the
// other.
func TestAnonymizationWaitsForANewsUnderWay(t *testing.T) {
	w := newNewsErasure(t)
	ctx := context.Background()
	id, version := w.news("panel", w.person)
	w.publish(id, version, w.person, w.other, w.other, "tamam")
	if _, err := w.users.RequestDeletion(ctx, w.person, nil); err != nil {
		t.Fatal(err)
	}
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE news SET inscribed_synced_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	erased := make(chan error, 1)
	go func() {
		_, err := w.users.AnonymizeAccountCounted(ctx, w.person, time.Now().UTC(), nil)
		erased <- err
	}()
	for deadline := time.Now().Add(20 * time.Second); w.text(`SELECT count(*)::text FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock'`) == "0"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the erasure never waited for the News")
		}
	}
	var state string
	if err := tx.QueryRow(ctx, `SELECT account_state FROM users WHERE id = $1 FOR SHARE`, w.person).Scan(&state); err != nil || state != "deletion_pending" {
		t.Fatalf("the publication reads who sent it: %q %v", state, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-erased; err != nil {
		t.Fatalf("the erasure: %v", err)
	}
	if s := w.text(`SELECT account_state || ' ' || (SELECT count(submitted_by) FROM news_versions) FROM users WHERE id = $1`, w.person); s != "anonymized 0" {
		t.Fatalf("after both: %s", s)
	}
}
